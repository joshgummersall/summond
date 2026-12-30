package cli

import (
	"encoding/json"
	"fmt"
	"text/tabwriter"

	"github.com/spf13/cobra"
)

func (a *App) newListCommand() *cobra.Command {
	var jsonOutput bool
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List managed jobs",
		Long: `List all managed jobs with their target, schedule, and last run status.

Output columns:
  NAME      job name, or the job's key (group.name) if another job has the same name
  TARGET    agent or daemon
  SCHEDULE  schedule kind and parameters, or trigger type
  STATUS    the last run: never, running, ok <timestamp>, exit <code> <timestamp>,
            failed <timestamp>, or interrupted (the run died and recorded no end);
            "not loaded" means launchd will not run the job: run 'summond apply'
            with its config file

Use --json to output a JSON array of job objects instead of the table. Each has the
fields that 'summond state' prints, including:
  key       selects the job in every command, even if its name is not unique
  loaded    whether launchd has the job loaded; null if launchctl cannot say
  status    never, running, interrupted, ok, or failed
The values in environment are hidden; 'summond state' and 'summond plist' show them.`,
		Example: `  summond list
  summond list --json
  summond list --json | jq -r '.[] | select(.loaded == false or .status == "failed") | .key'`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			a.logger.Debug("list start")
			specs, err := a.listManagedJobs()
			if err != nil {
				return err
			}

			views := make([]jobView, 0, len(specs))
			sameName := map[string]int{}
			for _, spec := range specs {
				views = append(views, a.viewJob(spec))
				sameName[spec.Name]++
			}

			if jsonOutput {
				for i := range views {
					views[i].Environment = hideEnvValues(views[i].Environment)
				}
				data, err := json.MarshalIndent(views, "", "  ")
				if err != nil {
					return fmt.Errorf("marshal jobs: %w", err)
				}
				_, err = fmt.Fprintln(a.stdout, string(data))
				return err
			}

			if len(specs) == 0 {
				_, err = fmt.Fprintln(a.stdout, "no managed jobs")
				return err
			}
			writer := tabwriter.NewWriter(a.stdout, 0, 0, 2, ' ', 0)
			if _, err := fmt.Fprintln(writer, "NAME\tTARGET\tSCHEDULE\tSTATUS"); err != nil {
				return err
			}
			unknown := false
			for _, view := range views {
				name := view.Name
				if sameName[name] > 1 {
					name = view.Key
				}
				unknown = unknown || view.Loaded == nil
				_, err := fmt.Fprintf(writer, "%s\t%s\t%s\t%s\n", name, view.Target, describeTriggerOrSchedule(view.Spec), describeStatus(view))
				if err != nil {
					return err
				}
			}
			if err := writer.Flush(); err != nil {
				return err
			}
			if unknown {
				fmt.Fprintln(a.stderr, "summond: launchctl could not say whether every job is loaded; run summond list -v for the reason")
			}
			return nil

		},
	}
	cmd.Flags().BoolVar(&jsonOutput, "json", false, "output jobs as a JSON array")
	return cmd
}
