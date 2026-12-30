package cli

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/joshgummersall/summond/internal/job"
	"github.com/joshgummersall/summond/internal/state"
	"github.com/spf13/cobra"
)

func (a *App) newKillCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "kill <name>",
		Short: "Stop a running job and reconcile its state",
		Long: `Stop a running job and reconcile its recorded state.

If the job process is still alive (managed by launchd), it is sent SIGTERM and
its state is marked as killed. If the job is recorded as running but the process
is already gone, the state is reconciled: if launchd reports a clean exit code
the run is recorded as successful; otherwise it is marked as failed.

kill stops only runs that launchd started. If a manual 'summond exec' is running the job,
kill changes nothing and exits with code 1; stop that process instead.

launchd can delay a new run for about 10 seconds after a restart. During the delay there
is no process to stop, so kill changes nothing and exits with code 1. Run kill again once
the job starts.`,
		Example: `  summond kill my-job`,
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			name := args[0]
			spec, err := a.loadManagedSpec(name)
			if err != nil {
				return err
			}

			printText, printErr := a.runner.Print(spec)
			// launchctl cannot cancel a delayed run, and reloading the job would
			// start it if it is a login or boot job.
			if printErr == nil && strings.Contains(printText, "state = spawn scheduled") {
				return fmt.Errorf("%s is not running yet, but launchd will start it within about 10 seconds; run summond kill %s again once it starts", spec.Name, spec.ManagedKey())
			}

			if spec.LastStartedAt == nil || spec.LastFinishedAt != nil {
				fmt.Fprintf(a.stdout, "%s is not running\n", spec.Name)
				return nil
			}

			now := time.Now()
			startedAt := *spec.LastStartedAt
			record := job.ExecutionRecord{StartedAt: startedAt, FinishedAt: &now}

			processRunning := printErr == nil && strings.Contains(printText, "state = running")

			if processRunning {
				if err := a.runner.Stop(spec); err != nil && !isMissingServiceError(err) {
					return fmt.Errorf("stop job: %w", err)
				}
				record.Error = state.KilledError
				fmt.Fprintf(a.stdout, "killed %s\n", spec.Name)
			} else {
				if held, err := a.runLockHeld(spec); err != nil {
					return err
				} else if held {
					return fmt.Errorf("%s is running outside launchd, from a manual summond exec; stop that process instead", spec.Name)
				}
				exitCode := parsePrintExitCode(printText)
				record.ExitCode = exitCode
				if exitCode != nil && *exitCode == 0 {
					fmt.Fprintf(a.stdout, "reconciled %s (exit 0)\n", spec.Name)
				} else if exitCode != nil {
					fmt.Fprintf(a.stdout, "reconciled %s (exit %d)\n", spec.Name, *exitCode)
				} else {
					fmt.Fprintf(a.stdout, "reconciled %s\n", spec.Name)
				}
			}

			if err := a.store.RecordExecutionFinish(spec.ManagedKey(), record); err != nil {
				return fmt.Errorf("reconcile state: %w", err)
			}
			return nil
		},
	}
}

// runLockHeld reports whether a process that runs spec holds its execution
// lock. Jobs that allow overlapping runs do not take the lock.
func (a *App) runLockHeld(spec job.Spec) (bool, error) {
	if spec.Concurrency {
		return false, nil
	}
	unlock, acquired, err := a.store.TryLockExecution(spec.ManagedKey())
	if err != nil {
		return false, err
	}
	if acquired {
		unlock()
	}
	return !acquired, nil
}

// parsePrintExitCode extracts "last exit code = N" from launchctl print output.
func parsePrintExitCode(text string) *int {
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "last exit code = ") {
			val := strings.TrimPrefix(line, "last exit code = ")
			if n, err := strconv.Atoi(strings.TrimSpace(val)); err == nil {
				return &n
			}
		}
	}
	return nil
}
