package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"

	"github.com/joshgummersall/summond/internal/job"
	"github.com/spf13/cobra"
)

func (a *App) newLogsCommand() *cobra.Command {
	var lineCount int
	var follow bool
	var run int
	cmd := &cobra.Command{
		Use:   "logs <name>",
		Short: "Print job logs",
		Long: `Print logs from the last execution of a managed job.

By default, only output from the most recent execution is shown. Use -n to show
the last N lines of the full log file instead. Use -f to stream new output as it
is appended, similar to 'tail -f'. Press Ctrl-C to stop following. Use --run N to show
the output of an earlier finished run: 1 is the latest, 2 the one before it, in the order
of recent_runs in 'summond state <name>', which keeps the last 10. Output of overlapping
runs is mixed.

The job's stdout goes to stdout and its stderr to stderr. If there is no output to show,
logs says why on stderr.

Before each run, summond rotates a log larger than 5 MiB: it copies the log to
<log>.1 and truncates it. --run cannot show output from before a rotation.`,
		Example: `  summond logs my-job
  summond logs my-job -n 100
  summond logs my-job --run 2
  summond logs my-job -f`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			name := args[0]
			lastRun := !cmd.Flags().Changed("lines")

			a.logger.Debug("logs start", "name", name, "follow", follow, "lines", lineCount, "lastRun", lastRun)
			if lineCount < 0 {
				return errors.New("logs requires -n >= 0")
			}
			byRun := cmd.Flags().Changed("run")
			if byRun && (follow || !lastRun) {
				return errors.New("logs --run cannot be combined with -f or -n")
			}
			spec, err := a.loadManagedSpec(name)
			if err != nil {
				return err
			}
			if byRun {
				return a.printRunLogs(spec, run)
			}
			type logTarget struct {
				logTailTarget
				offset int64
			}
			var targets []logTarget
			if spec.StdoutPath != "" {
				targets = append(targets, logTarget{logTailTarget: logTailTarget{path: spec.StdoutPath, output: a.stdout, name: "stdout"}, offset: spec.LastStdoutOffset})
			}
			if spec.StderrPath != "" {
				targets = append(targets, logTarget{logTailTarget: logTailTarget{path: spec.StderrPath, output: a.stderr, name: "stderr"}, offset: spec.LastStderrOffset})
			}
			if len(targets) == 0 {
				return errors.New("no log path configured")
			}
			if !follow {
				if lastRun && logSize(spec.StdoutPath) <= spec.LastStdoutOffset && logSize(spec.StderrPath) <= spec.LastStderrOffset {
					fmt.Fprintf(a.stderr, "summond: %s\n", describeNoOutput(spec))
					return nil
				}
				for _, target := range targets {
					if lastRun {
						if err := a.runTailFromOffset(target.logTailTarget, target.offset); err != nil {
							return err
						}
					} else {
						if err := a.runTail(target.logTailTarget, lineCount, false); err != nil {
							return err
						}
					}
				}
				return nil
			}

			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			errCh := make(chan error, len(targets))
			for _, target := range targets {
				target := target
				go func() {
					if lastRun {
						errCh <- a.runTailFromOffsetContext(ctx, target.logTailTarget, target.offset, true)
					} else {
						errCh <- a.runTailContext(ctx, target.logTailTarget, lineCount, true)
					}
				}()
			}
			var firstErr error
			for range targets {
				if err := <-errCh; err != nil && firstErr == nil && !errors.Is(err, context.Canceled) {
					firstErr = err
					cancel()
				}
			}
			return firstErr

		},
	}
	cmd.Flags().IntVarP(&lineCount, "lines", "n", 40, "number of lines to print (disables last-run mode)")
	cmd.Flags().IntVar(&run, "run", 0, "show the Nth latest finished run (1 = latest)")
	cmd.Flags().BoolVarP(&follow, "follow", "f", false, "stream appended output (like tail -f); press Ctrl-C to stop")
	return cmd
}

// describeNoOutput says why the last run of spec has no output to show.
func describeNoOutput(spec job.Spec) string {
	switch {
	case spec.LastStartedAt == nil:
		return spec.Name + " has not run yet"
	case spec.LastFinishedAt == nil:
		return spec.Name + " has written no output in its current run"
	case spec.LastError != "":
		return fmt.Sprintf("the last run of %s wrote no output and failed: %s", spec.Name, spec.LastError)
	default:
		return fmt.Sprintf("the last run of %s wrote no output", spec.Name)
	}
}

// printRunLogs prints the output of the nth latest finished run, counted
// from 1.
func (a *App) printRunLogs(spec job.Spec, n int) error {
	if n < 1 || n > len(spec.RecentRuns) {
		return fmt.Errorf("logs --run %d: %s has %d recorded run(s)", n, spec.Name, len(spec.RecentRuns))
	}
	run := spec.RecentRuns[n-1]
	printed, missing := false, false
	for _, stream := range []struct {
		path   string
		output io.Writer
		span   *job.LogRange
	}{
		{spec.StdoutPath, a.stdout, run.StdoutRange},
		{spec.StderrPath, a.stderr, run.StderrRange},
	} {
		if stream.span == nil {
			missing = true
			fmt.Fprintf(a.stderr, "summond: this run's output is not in %s; it was rotated to %s.1 or not recorded\n", stream.path, stream.path)
			continue
		}
		if stream.span.End == stream.span.Start {
			continue
		}
		printed = true
		if err := copyLogRange(stream.output, stream.path, *stream.span); err != nil {
			return err
		}
	}
	if missing {
		return ExitError{Code: 1}
	}
	if !printed {
		fmt.Fprintf(a.stderr, "summond: this run of %s wrote no output\n", spec.Name)
	}
	return nil
}

func copyLogRange(w io.Writer, path string, span job.LogRange) error {
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	_, err = io.Copy(w, io.NewSectionReader(file, span.Start, span.End-span.Start))
	return err
}

func logsTailArgs(lineCount int, follow bool, path string) []string {
	args := []string{"-n", fmt.Sprintf("%d", lineCount)}
	if follow {
		args = append(args, "-f")
	}
	return append(args, path)
}

type logTailTarget struct {
	path   string
	output io.Writer
	name   string
}

// tailPath is tail's fixed location on macOS. summond runs it by absolute
// path because, under sudo, PATH can come from the invoking user.
const tailPath = "/usr/bin/tail"

func tailCommand(ctx context.Context, args ...string) *exec.Cmd {
	return exec.CommandContext(ctx, tailPath, args...)
}

func (a *App) runTail(target logTailTarget, lineCount int, follow bool) error {
	return a.runTailContext(context.Background(), target, lineCount, follow)
}

func (a *App) runTailContext(ctx context.Context, target logTailTarget, lineCount int, follow bool) error {
	tailArgs := logsTailArgs(lineCount, follow, target.path)
	a.logger.Debug("reading log", "path", target.path, "stream", target.name, "follow", follow, "lines", lineCount)
	cmd := tailCommand(ctx, tailArgs...)
	cmd.Stdout = target.output
	cmd.Stderr = a.stderr
	return cmd.Run()
}

func (a *App) runTailFromOffset(target logTailTarget, offset int64) error {
	return a.runTailFromOffsetContext(context.Background(), target, offset, false)
}

func (a *App) runTailFromOffsetContext(ctx context.Context, target logTailTarget, offset int64, follow bool) error {
	// tail -c +N prints from byte N (1-based), so offset+1 skips the first `offset` bytes.
	args := []string{"-c", fmt.Sprintf("+%d", offset+1)}
	if follow {
		args = append(args, "-f")
	}
	args = append(args, target.path)
	a.logger.Debug("reading log from offset", "path", target.path, "stream", target.name, "offset", offset, "follow", follow)
	cmd := tailCommand(ctx, args...)
	cmd.Stdout = target.output
	cmd.Stderr = a.stderr
	return cmd.Run()
}
