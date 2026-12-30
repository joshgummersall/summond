package cli

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/joshgummersall/summond/internal/job"
	"github.com/joshgummersall/summond/internal/state"
	"github.com/spf13/cobra"
)

func (a *App) newRestartCommand() *cobra.Command {
	var wait bool
	var timeout time.Duration
	cmd := &cobra.Command{
		Use:   "restart <name>",
		Short: "Restart a job through launchd",
		Long: `Restart a job through launchd with "launchctl kickstart -k".

If the job is running, launchd stops it and starts a new instance; otherwise
launchd starts it. The interrupted run is recorded as killed. Use this for
login and boot jobs, which launchd starts only once at load time: 'summond apply'
does not restart a job whose definition did not change, so restart the job yourself
after 'summond env set' or a summond upgrade.

restart returns once launchd has accepted the request. It does not say whether the job
then succeeds. With --wait, it waits for the new run to finish and exits with the job's
exit code, or with code 124 if the run does not finish before --timeout. The job keeps
running after a timeout. Do not use --wait for a job that is meant to keep running.`,
		Example: `  summond restart my-login-job
  summond restart --wait my-job
  summond restart --wait --timeout 1h my-slow-job`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			name := args[0]
			if cmd.Flags().Changed("timeout") && !wait {
				return errors.New("--timeout requires --wait")
			}
			spec, err := a.loadManagedSpec(name)
			if err != nil {
				return err
			}

			printText, printErr := a.runner.Print(spec)
			if printErr != nil {
				if isMissingServiceError(printErr) {
					return fmt.Errorf("%s is not loaded in launchd; run summond apply", spec.Name)
				}
				return fmt.Errorf("launchctl print: %w", printErr)
			}

			if spec.LastStartedAt != nil && spec.LastFinishedAt == nil && strings.Contains(printText, "state = running") {
				now := time.Now()
				record := job.ExecutionRecord{StartedAt: *spec.LastStartedAt, FinishedAt: &now, Error: state.KilledError}
				if err := a.store.RecordExecutionFinish(spec.ManagedKey(), record); err != nil {
					return fmt.Errorf("record interrupted run: %w", err)
				}
			}

			requestedAt := time.Now()
			if err := a.runner.Kickstart(spec); err != nil {
				return fmt.Errorf("restart job: %w", err)
			}
			fmt.Fprintf(a.stdout, "restarted %s\n", spec.Name)
			if !wait {
				return nil
			}
			return a.waitForRun(spec, requestedAt, timeout)
		},
	}
	cmd.Flags().BoolVar(&wait, "wait", false, "wait for the new run to finish and exit with the job's exit code")
	cmd.Flags().DurationVar(&timeout, "timeout", 10*time.Minute, "how long --wait waits, such as 30s or 1h")
	return cmd
}

// exitTimeout is restart --wait's exit code when the run does not finish in
// time, as in timeout(1).
const exitTimeout = 124

// runPollInterval is how often waitForRun reads the job's state.
const runPollInterval = 200 * time.Millisecond

// waitForRun waits for a run of spec that started at or after since to finish, and
// returns its failure as an ExitError with the job's exit code.
func (a *App) waitForRun(spec job.Spec, since time.Time, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for {
		current, err := a.store.Load(spec.ManagedKey())
		if err != nil {
			return err
		}
		// Runs are newest first; the oldest one after since is the restart.
		for i := len(current.RecentRuns) - 1; i >= 0; i-- {
			run := current.RecentRuns[i]
			if run.StartedAt.Before(since) {
				continue
			}
			if run.ExitCode != nil && *run.ExitCode == 0 && run.Error == "" {
				fmt.Fprintf(a.stdout, "%s succeeded\n", spec.Name)
				return nil
			}
			code := 1
			if run.ExitCode != nil && *run.ExitCode != 0 {
				code = *run.ExitCode
			}
			return ExitError{Code: code, Message: fmt.Sprintf("%s failed: %s; run summond logs %s", spec.Name, run.Error, spec.ManagedKey())}
		}
		if time.Now().After(deadline) {
			what := "did not start"
			if current.LastStartedAt != nil && !current.LastStartedAt.Before(since) {
				what = "is still running"
			}
			return ExitError{Code: exitTimeout, Message: fmt.Sprintf("%s %s after %s", spec.Name, what, timeout)}
		}
		time.Sleep(runPollInterval)
	}
}
