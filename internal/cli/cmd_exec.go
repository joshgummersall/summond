package cli

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/joshgummersall/summond/internal/job"
	"github.com/joshgummersall/summond/internal/state"
	"github.com/joshgummersall/summond/internal/xpcevent"
	"github.com/spf13/cobra"
)

func (a *App) environmentFilePath(spec job.Spec) string {
	if spec.EnvironmentFilePath != "" {
		return spec.EnvironmentFilePath
	}
	return a.store.EnvFilePath()
}

// loadSharedEnv reads the shared env file at path. A missing file (or an empty
// path) yields no variables. A file that cannot be read or parsed, or that has
// a key env set would reject, is an error, so the job does not run with a
// partial environment.
func loadSharedEnv(path string) (map[string]string, error) {
	if path == "" {
		return nil, nil
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read env file %s: %w", path, err)
	}
	env, err := readEnvJSON(data)
	if err != nil {
		return nil, fmt.Errorf("parse env file %s: %w", path, err)
	}
	keys := make([]string, 0, len(env))
	for k := range env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if !isValidEnvKey(k) {
			return nil, fmt.Errorf("env file %s: invalid key %q: must match [A-Za-z_][A-Za-z0-9_]*", path, k)
		}
	}
	return env, nil
}

func mergeEnvironment(base []string, overrides map[string]string) []string {
	if len(overrides) == 0 {
		return base
	}
	values := map[string]string{}
	for _, item := range base {
		parts := strings.SplitN(item, "=", 2)
		if len(parts) != 2 {
			continue
		}
		values[parts[0]] = parts[1]
	}
	for key, value := range overrides {
		values[key] = value
	}
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	result := make([]string, 0, len(keys))
	for _, key := range keys {
		result = append(result, key+"="+values[key])
	}
	return result
}

func (a *App) newExecCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "exec <name>",
		Short: "Run a managed job immediately",
		Long: `Run a managed job immediately in the foreground and record its execution result.

The job runs with the same command, working directory, and environment as it would on
its normal schedule. stdout and stderr are written to the terminal and appended to the
job's log files, so 'summond logs' shows manual runs too. The execution is
recorded in the job's state (last run time, exit code, run count).

exec does not go through launchd, so it works even if launchd does not have the job
loaded. To test the job the way launchd runs it, use 'summond restart --wait <name>'.

Exits with the job's exit code. If the job is already running and does not allow
overlapping runs, exec does not run it and exits with code 75. An unknown job name or
another summond error exits with code 1.`,
		Example: `  summond exec my-job`,
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			name := args[0]
			a.logger.Debug("exec start", "name", name)
			spec, err := a.loadManagedSpec(name)
			if err != nil {
				return err
			}
			// A job launched by launchd for an IOKit event must consume the
			// event, or launchd relaunches it every ThrottleInterval forever.
			// Skip for manual runs (parent is a shell, not launchd).
			if spec.Trigger == job.TriggerUSBAttach && a.startedByLaunchd() {
				delivered := xpcevent.ConsumeIOKitMatching(3 * time.Second)
				a.logger.Debug("consumed iokit matching event", "delivered", delivered)
			}
			if !spec.Concurrency {
				unlock, acquired, err := a.store.TryLockExecution(spec.ManagedKey())
				if err != nil {
					return err
				}
				if !acquired {
					fmt.Fprintf(a.stderr, "summond: %s is already running, skipping this run (concurrency=false)\n", spec.Name)
					// For launchd a skipped overlap is normal, not a failure.
					if a.startedByLaunchd() {
						return nil
					}
					return ExitError{Code: exitSkipped}
				}
				defer unlock()
			}

			exitCode, runErr, err := a.runAndRecord(spec)
			if err != nil {
				return err
			}
			if runErr != nil {
				return ExitError{Code: exitCode, Message: runErr.Error()}
			}
			return nil
		},
	}
}

// exitSkipped is exec's exit code for a run it skipped because the job was
// already running (EX_TEMPFAIL).
const exitSkipped = 75

// logSize returns the size of the log at path, or 0 if it does not exist.
func logSize(path string) int64 {
	info, err := os.Stat(path)
	if err != nil {
		return 0
	}
	return info.Size()
}

// logRangeSince returns the range from start to the current end of the log at
// path, or nil if the log shrank, which means an overlapping run rotated it.
func logRangeSince(path string, start int64) *job.LogRange {
	end := logSize(path)
	if end < start {
		return nil
	}
	return &job.LogRange{Start: start, End: end}
}

// runAndRecord runs spec with retries and records the run in the store. runErr is
// the job's own failure; err is a failure to record state.
//
// Termination signals are trapped while the job runs, so a stop from launchd
// (restart, kill, logout) still records the run as finished instead of leaving
// it "running" forever. Signals are forwarded to the job and stop retries.
func (a *App) runAndRecord(spec job.Spec) (exitCode int, runErr error, err error) {
	store := a.store
	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP)
	defer signal.Stop(sigs)

	changedPaths, newFingerprints := watchChanges(spec, store)
	for _, path := range []string{spec.StdoutPath, spec.StderrPath} {
		rotated, err := rotateLog(path, logRotateMaxBytes, store.Paths().FileMode())
		if err != nil {
			a.logger.Debug("rotate job log", "path", path, "error", err)
		}
		if rotated {
			if err := store.ForgetLogRanges(spec.ManagedKey(), path); err != nil {
				return 0, nil, err
			}
		}
	}
	stdoutStart, stderrStart := logSize(spec.StdoutPath), logSize(spec.StderrPath)
	startedAt := time.Now()
	if err := store.RecordExecutionStart(spec.ManagedKey(), startedAt); err != nil {
		return 0, nil, err
	}

	maxAttempts := 1 + spec.RetryAttempts
	delay := time.Duration(spec.RetryDelaySeconds) * time.Second
	var received os.Signal
	attempts := 0
	for attempt := 0; attempt < maxAttempts; attempt++ {
		if attempt > 0 {
			select {
			case received = <-sigs:
			case <-time.After(delay):
			}
			if received != nil {
				break
			}
			delay *= 2
			if spec.RetryMaxDelaySeconds > 0 {
				if cap := time.Duration(spec.RetryMaxDelaySeconds) * time.Second; delay > cap {
					delay = cap
				}
			}
		}
		attempts++
		exitCode, received, runErr = a.executeSpec(spec, changedPaths, attempt, sigs)
		if runErr == nil || received != nil {
			break
		}
		var exitErr *exec.ExitError
		if !errors.As(runErr, &exitErr) {
			break
		}
	}

	finishedAt := time.Now()
	record := job.ExecutionRecord{
		StartedAt:   startedAt,
		FinishedAt:  &finishedAt,
		ExitCode:    &exitCode,
		Attempts:    attempts,
		StdoutRange: logRangeSince(spec.StdoutPath, stdoutStart),
		StderrRange: logRangeSince(spec.StderrPath, stderrStart),
	}
	if runErr != nil {
		record.Error = runErr.Error()
	}
	if err := store.RecordExecutionFinish(spec.ManagedKey(), record); err != nil {
		return exitCode, runErr, err
	}
	if runErr == nil && len(newFingerprints) > 0 {
		_ = store.UpdateWatchFingerprints(spec.ManagedKey(), newFingerprints)
	}
	return exitCode, runErr, nil
}

// jobCommand builds the bash command for one attempt of the job. The scope's
// default PATH, the shared env file on top of it, the job's own env on top of
// that, and the SUMMOND_* variables on top of all go into the process
// environment, never into the arguments, so no value shows in ps.
func (a *App) jobCommand(spec job.Spec, changedPaths []string, attempt int) (*exec.Cmd, error) {
	shared, err := loadSharedEnv(a.environmentFilePath(spec))
	if err != nil {
		return nil, err
	}
	var cmd *exec.Cmd
	if spec.ShellCommand != "" {
		cmd = exec.Command("/bin/bash", "-c", shellPreamble+spec.ShellCommand)
	} else {
		args := []string{"-c", shellPreamble + `exec "$@"`, "bash", spec.Command}
		args = append(args, spec.Args...)
		cmd = exec.Command("/bin/bash", args...)
	}
	cmd.Dir = spec.WorkingDir
	// The scope's default PATH comes first, so the job has an explicit PATH
	// even when no env source sets one, and bash never uses its built-in.
	cmd.Env = mergeEnvironment(nil, map[string]string{"PATH": a.defaultPath()})
	cmd.Env = mergeEnvironment(cmd.Env, shared)
	cmd.Env = mergeEnvironment(cmd.Env, spec.Environment)
	cmd.Env = mergeEnvironment(cmd.Env, map[string]string{
		"SUMMOND_JOB_NAME":      spec.Name,
		"SUMMOND_JOB_LABEL":     spec.Label,
		"SUMMOND_STATE_DIR":     a.store.JobDirForSpec(spec),
		"SUMMOND_CHANGED_PATHS": strings.Join(changedPaths, ":"),
		"SUMMOND_ATTEMPT":       fmt.Sprintf("%d", attempt),
	})
	return cmd, nil
}

// executeSpec runs one attempt of the job. Signals that arrive on sigs while
// the job runs are forwarded to it; the last one is returned as received so
// the caller can stop retrying.
func (a *App) executeSpec(spec job.Spec, changedPaths []string, attempt int, sigs <-chan os.Signal) (exitCode int, received os.Signal, err error) {
	cmd, err := a.jobCommand(spec, changedPaths, attempt)
	if err != nil {
		return 1, nil, err
	}
	stdout, closeStdout := a.teeToLog(a.stdout, spec.StdoutPath)
	defer closeStdout()
	stderr, closeStderr := a.teeToLog(a.stderr, spec.StderrPath)
	defer closeStderr()
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	cmd.Stdin = a.stdin
	if err := cmd.Start(); err != nil {
		return 1, nil, err
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	forwarded := false
	var orphanCheck <-chan time.Time
	for {
		select {
		case sig := <-sigs:
			received = sig
			if forwardSignal(cmd.Process, sig, !forwarded) {
				ticker := time.NewTicker(orphanCheckInterval)
				defer ticker.Stop()
				orphanCheck = ticker.C
			}
			forwarded = true
		case <-orphanCheck:
			// A child that bash is forking when the group is signaled can miss
			// the signal. It outlives bash and holds the output pipes open, so
			// Wait blocks until it exits. Signal the group once more, but only
			// after bash is gone: a job still shutting down is left alone.
			if errors.Is(cmd.Process.Signal(syscall.Signal(0)), os.ErrProcessDone) {
				_ = syscall.Kill(-os.Getpid(), syscall.SIGTERM)
				orphanCheck = nil
			}
		case err := <-done:
			return exitCodeOf(err), received, err
		}
	}
}

// orphanCheckInterval is how often executeSpec checks, after it signals the
// process group, whether the job's direct child has exited.
const orphanCheckInterval = 100 * time.Millisecond

// forwardSignal passes sig on to the job, and reports whether it signaled the
// whole process group.
//
// bash defers a trapped SIGTERM until its foreground child exits, so signaling only bash would leave a long command
// (such as brew) running until launchd escalates to SIGKILL and the run is never
// recorded. When summond leads its process group, as it does under launchd, the
// first SIGTERM goes to the whole group so every process in the job sees it.
// Our own copy of that signal comes back on sigs, so this happens once; later
// signals go to the direct child only. SIGINT and SIGHUP from a terminal
// already reach the whole foreground group, so they are not re-sent to it.
func forwardSignal(p *os.Process, sig os.Signal, first bool) bool {
	if first && sig == syscall.SIGTERM && syscall.Getpgrp() == os.Getpid() {
		_ = syscall.Kill(-os.Getpid(), syscall.SIGTERM)
		return true
	}
	_ = p.Signal(sig)
	return false
}

// exitCodeOf maps a cmd.Wait error to a shell-style exit code: 0 on success,
// 128+N when the process died from signal N, 1 for non-exit errors.
func exitCodeOf(err error) int {
	if err == nil {
		return 0
	}
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) {
		return 1
	}
	if ws, ok := exitErr.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
		return 128 + int(ws.Signal())
	}
	return exitErr.ExitCode()
}

// logRotateMaxBytes is the size above which rotateLog rotates a job log.
var logRotateMaxBytes int64 = 5 << 20

// rotateLog copies the log at path to path+".1", replacing any older copy, and
// truncates path to zero when it is larger than max. It copies and truncates
// instead of renaming so that a file launchd already opened (O_APPEND, via the
// plist) keeps writing to path, and teeToLog still sees it as the same file.
// Both files end up with no permission bits that mode does not allow, so a
// daemon log stays owner-only after rotation. rotated reports whether it did.
func rotateLog(path string, max int64, mode os.FileMode) (rotated bool, err error) {
	if path == "" {
		return false, nil
	}
	if err := state.Tighten(path, mode); err != nil {
		return false, err
	}
	info, err := os.Stat(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	if info.Size() <= max {
		return false, nil
	}
	src, err := os.Open(path)
	if err != nil {
		return false, err
	}
	defer src.Close()
	tmp, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".1.tmp-*")
	if err != nil {
		return false, err
	}
	tmpPath := tmp.Name()
	_, copyErr := io.Copy(tmp, src)
	closeErr := tmp.Close()
	if err := errors.Join(copyErr, closeErr, os.Chmod(tmpPath, info.Mode().Perm())); err != nil {
		_ = os.Remove(tmpPath)
		return false, err
	}
	if err := os.Rename(tmpPath, path+".1"); err != nil {
		_ = os.Remove(tmpPath)
		return false, err
	}
	if err := os.Truncate(path, 0); err != nil {
		return false, err
	}
	return true, nil
}

// teeToLog also writes w's output to the job log at path, so manual runs land
// in the same log files as launchd runs. It returns w unchanged when w already
// is the log file (launchd redirected stdout/stderr there via the plist).
func (a *App) teeToLog(w io.Writer, path string) (io.Writer, func()) {
	noop := func() {}
	if path == "" {
		return w, noop
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, a.store.Paths().FileMode())
	if err != nil {
		a.logger.Debug("open job log", "path", path, "error", err)
		return w, noop
	}
	if wf, ok := w.(*os.File); ok {
		wInfo, wErr := wf.Stat()
		fInfo, fErr := f.Stat()
		if wErr == nil && fErr == nil && os.SameFile(wInfo, fInfo) {
			f.Close()
			return w, noop
		}
	}
	return io.MultiWriter(w, f), func() { f.Close() }
}

func pathFingerprint(path string) string {
	info, err := os.Stat(path)
	if err != nil {
		return ""
	}
	return fmt.Sprintf("%d:%d", info.ModTime().UnixNano(), info.Size())
}

func watchChanges(spec job.Spec, store *state.Store) (changedPaths []string, newFingerprints map[string]string) {
	if len(spec.WatchPaths) == 0 {
		return nil, nil
	}
	newFingerprints = make(map[string]string, len(spec.WatchPaths))
	for _, p := range spec.WatchPaths {
		newFingerprints[p] = pathFingerprint(p)
	}
	existing, err := store.Load(spec.ManagedKey())
	if err != nil || existing.WatchFingerprints == nil {
		return append([]string(nil), spec.WatchPaths...), newFingerprints
	}
	for _, p := range spec.WatchPaths {
		if newFingerprints[p] != existing.WatchFingerprints[p] {
			changedPaths = append(changedPaths, p)
		}
	}
	return changedPaths, newFingerprints
}
