package cli

import (
	"encoding/json"
	"fmt"

	"github.com/spf13/cobra"
)

func (a *App) newStateCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "state <name>",
		Short: "Print the job state JSON",
		Long: `Print the managed job's state as JSON.

It has the job spec, schedule, runtime paths, and execution history (last run time, exit
code, recent runs), plus:
  key       selects the job in every command, even if its name is not unique
  loaded    whether launchd has the job loaded; null if launchctl cannot say
  status    never, running, interrupted, ok, or failed

recent_runs lists the last 10 finished runs, newest first. attempts counts the first try
and its retries. 'summond logs <name> --run N' shows the output of the Nth entry.

The output includes the values of the job's own env, which can be secrets. 'summond list
--json' hides them.`,
		Example: `  summond state my-job
  summond state my-job | jq '.last_exit_code'`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			name := args[0]
			a.logger.Debug("state start", "name", name)
			spec, err := a.loadManagedSpec(name)
			if err != nil {
				return err
			}
			data, err := json.MarshalIndent(a.viewJob(spec), "", "  ")
			if err != nil {
				return fmt.Errorf("marshal job: %w", err)
			}
			_, err = fmt.Fprintln(a.stdout, string(data))
			return err

		},
	}
}
