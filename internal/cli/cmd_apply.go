package cli

import (
	"bytes"
	"errors"
	"fmt"
	"os"

	"github.com/joshgummersall/summond/internal/config"
	"github.com/joshgummersall/summond/internal/job"
	"github.com/spf13/cobra"
)

func (a *App) newApplyCommand() *cobra.Command {
	var prune bool
	var dryRun bool
	cmd := &cobra.Command{
		Use:   "apply [file]",
		Short: "Apply jobs from a TOML file",
		Long: `Apply jobs from a TOML config file, creating or updating launchd jobs as needed.

If [file] is omitted, reads ./summond.toml.

A job that is loaded and whose definition did not change is left alone, so a running
job keeps running. Adding or changing a job loads its new definition, which stops the
job if it is running. To restart an unchanged job, such as a login job that must pick
up a new 'summond env' value, use 'summond restart <name>'.

If a job runs apply and its own definition changed, the reload stops that run and can
leave the job unloaded. Run apply again from outside the job to finish.

The top-level 'target' key sets the target of every job in the file: "agent" (the
default) or "daemon". Apply agent configs with 'summond apply' and daemon configs with
'sudo summond apply'; a config for the other scope is an error.

Jobs are identified by their name within a group. The group is the 'group' key at the
top of the config file, or a hash of the config file path. So moving a config that has
no 'group' key makes new jobs and leaves the old ones installed. Apply only manages jobs
in the config's own group; jobs in other groups are never pruned.

If the config file removes a job that summond previously managed (within the same group),
apply will prompt to prune it. Use --prune to remove orphaned jobs without prompting.
Without a terminal or an answer on stdin, apply prunes nothing and exits with code 1.

Apply and --dry-run print one line per job:
  create     the job is new
  update     its definition changed; it is reloaded, which stops a running job
  load       its definition is unchanged but launchd does not have it loaded
  unchanged  nothing to do; a running job keeps running

Exits with code 1 if any job fails to apply, even if other jobs succeeded.

Config file format, with every key:

` + config.Example,
		Example: `  summond apply
  summond apply path/to/jobs.toml
  summond apply --prune
  summond apply --dry-run`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			filePath := "summond.toml"
			if len(args) == 1 {
				filePath = args[0]
			}

			a.logger.Debug("apply start")
			file, err := config.Load(filePath)
			if err != nil {
				return err
			}
			if file.Target != a.scopeTarget() {
				return scopeMismatchError(file.Target, "apply "+filePath)
			}
			if a.scopeTarget() == job.TargetDaemon {
				warnUnsafeDaemonPath(a.stderr, a.store.EnvFilePath())
				warnUnsafeDaemonJobs(a.stderr, file.Specs)
			}
			specs := file.Specs
			warnMissingCommands(a.stderr, specs)
			a.logger.Debug("loaded config", "path", filePath, "jobs", len(specs))
			if err := a.checkCollisionsWithManagedJobs(specs); err != nil {
				return err
			}
			orphanedSpecs, err := a.orphanedManagedJobs(file.Group, specs)
			if err != nil {
				return err
			}
			if dryRun {
				return a.printApplyPlan(specs, orphanedSpecs, prune)
			}
			runtimePath, err := a.prepareScope()
			if err != nil {
				return err
			}
			applied, unchanged := 0, 0
			var failures []string
			for _, spec := range specs {
				spec.EnvironmentFilePath = a.store.EnvFilePath()
				spec.RuntimeBinaryPath = runtimePath
				_, action, err := a.applySpec(spec)
				if err != nil {
					failures = append(failures, fmt.Sprintf("%s: %v", spec.Name, err))
					continue
				}
				if _, err := fmt.Fprintf(a.stdout, "- %s: %s\n", action, spec.Name); err != nil {
					return err
				}
				applied++
				if action == actionUnchanged {
					unchanged++
				}
			}
			if _, err := fmt.Fprintf(a.stdout, "applied %d job(s)\n", applied); err != nil {
				return err
			}
			if unchanged > 0 {
				if _, err := fmt.Fprintf(a.stdout, "%d unchanged, not reloaded (to restart one: summond restart <name>)\n", unchanged); err != nil {
					return err
				}
			}
			if len(failures) > 0 {
				if _, err := fmt.Fprintf(a.stdout, "failed %d job(s):\n", len(failures)); err != nil {
					return err
				}
				for _, failure := range failures {
					if _, err := fmt.Fprintf(a.stdout, "- %s\n", failure); err != nil {
						return err
					}
				}
				return ExitError{Code: 1}
			}
			if len(orphanedSpecs) > 0 {
				pruned, err := a.pruneManagedSpecs(orphanedSpecs, prune)
				if err != nil {
					return err
				}
				if pruned > 0 {
					if _, err := fmt.Fprintf(a.stdout, "pruned %d job(s)\n", pruned); err != nil {
						return err
					}
				}
			}
			a.logger.Info("apply completed", "jobs", applied)
			return nil

		},
	}
	cmd.Flags().BoolVar(&prune, "prune", false, "remove orphaned managed jobs (within the same group) without prompting")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "show what apply would do without changing job state")
	return cmd
}

func (a *App) pruneManagedSpecs(pruneSpecs []job.Spec, autoApprove bool) (int, error) {
	if len(pruneSpecs) == 0 {
		return 0, nil
	}
	if _, err := fmt.Fprintln(a.stdout, "jobs to prune:"); err != nil {
		return 0, err
	}
	for _, spec := range pruneSpecs {
		if _, err := fmt.Fprintf(a.stdout, "- %s\n", spec.Name); err != nil {
			return 0, err
		}
	}

	if !autoApprove {
		approved, err := a.confirm("apply will remove these Summond-managed jobs. Continue? [y/N]: ")
		if errors.Is(err, errNoAnswer) {
			return 0, fmt.Errorf("jobs not pruned: %w; rerun with --prune to remove them", err)
		}
		if err != nil {
			return 0, err
		}
		if !approved {
			_, err = fmt.Fprintln(a.stdout, "prune cancelled")
			return 0, err
		}
	}

	for _, spec := range pruneSpecs {
		if err := a.removeManagedSpec(spec); err != nil {
			return 0, err
		}
	}
	return len(pruneSpecs), nil
}

// checkCollisionsWithManagedJobs checks desired against itself and against
// every managed job in the store, in all groups. It runs before any write, so
// a config with a collision changes nothing.
func (a *App) checkCollisionsWithManagedJobs(desired []job.Spec) error {
	existing, err := a.listManagedJobs()
	if err != nil {
		return err
	}
	return checkJobCollisions(desired, existing)
}

// orphanedManagedJobs returns the managed jobs in group that desiredSpecs does
// not have. The group comes from the config file, not from desiredSpecs, so a
// config with no jobs left still finds its orphans.
func (a *App) orphanedManagedJobs(group string, desiredSpecs []job.Spec) ([]job.Spec, error) {
	desired := make(map[string]struct{}, len(desiredSpecs))
	for _, spec := range desiredSpecs {
		desired[spec.ManagedKey()] = struct{}{}
	}
	existingSpecs, err := a.listManagedJobs()
	if err != nil {
		return nil, err
	}
	var orphaned []job.Spec
	for _, spec := range existingSpecs {
		if spec.Group != group {
			continue
		}
		if _, ok := desired[spec.ManagedKey()]; !ok {
			orphaned = append(orphaned, spec)
		}
	}
	return orphaned, nil
}

// applyAction says what apply does to one job.
type applyAction string

const (
	actionCreate    applyAction = "create"
	actionUpdate    applyAction = "update"
	actionLoad      applyAction = "load"
	actionUnchanged applyAction = "unchanged"
)

// planApply decides what applying spec does, without changing anything. spec
// must have the env file and runtime binary paths that apply installs with.
func (a *App) planApply(spec job.Spec, hadPrevious, previousLoaded bool) applyAction {
	if !hadPrevious {
		return actionCreate
	}
	prepared, unchanged := a.plistUnchanged(spec)
	switch {
	case !unchanged:
		return actionUpdate
	case !previousLoaded:
		return actionLoad
	case a.verifyLoadedJob(prepared) != nil:
		return actionUpdate
	default:
		return actionUnchanged
	}
}

// applySpec installs spec and loads it into launchd. A loaded job whose
// definition did not change is not reloaded: a reload stops a running job, and
// that job may be the one that runs this apply.
func (a *App) applySpec(spec job.Spec) (installed job.Spec, action applyAction, err error) {
	a.logger.Debug("reconciling job", "name", spec.Name, "target", spec.Target, "trigger", spec.Trigger, "schedule", spec.Schedule.Kind)
	previous, hadPrevious, previousLoaded, err := a.captureApplyState(spec.ManagedKey())
	if err != nil {
		return job.Spec{}, "", err
	}
	action = a.planApply(spec, hadPrevious, previousLoaded)
	installed, err = a.store.Install(spec)
	if err != nil {
		return job.Spec{}, "", err
	}
	if action == actionUnchanged {
		a.logger.Debug("job unchanged, not reloading", "name", installed.Name)
		return installed, action, nil
	}
	if loaded, err := a.isLoaded(installed); err != nil {
		a.logger.Debug("load-state check failed", "name", installed.Name, "error", err)
		return installed, action, a.rollbackApplyFailure(installed, previous, hadPrevious, previousLoaded, false, fmt.Errorf("load-state check failed: %w", err))
	} else if loaded {
		a.logger.Debug("job already loaded, bootout before bootstrap", "name", installed.Name)
		if err := a.runner.Bootout(installed); err != nil {
			a.logger.Debug("bootout before bootstrap failed", "name", installed.Name, "error", err)
			return installed, action, a.rollbackApplyFailure(installed, previous, hadPrevious, previousLoaded, false, fmt.Errorf("bootout before bootstrap failed: %w", err))
		}
	}
	if err := a.runner.Bootstrap(installed); err != nil {
		a.logger.Debug("bootstrap failed", "name", installed.Name, "error", err)
		return installed, action, a.rollbackApplyFailure(installed, previous, hadPrevious, previousLoaded, false, fmt.Errorf("bootstrap failed: %w", err))
	}
	if err := a.verifyLoadedJob(installed); err != nil {
		a.logger.Debug("loaded job verification failed", "name", installed.Name, "error", err)
		return installed, action, a.rollbackApplyFailure(installed, previous, hadPrevious, previousLoaded, true, fmt.Errorf("loaded job verification failed: %w", err))
	}
	return installed, action, nil
}

// plistUnchanged reports whether installing spec would write the plist that is
// already on disk, and returns spec as install would write it. The plist holds the spec checksum, so this also covers
// fields that launchd does not see, such as the command.
func (a *App) plistUnchanged(spec job.Spec) (job.Spec, bool) {
	prepared, content, err := a.store.PrepareInstall(spec)
	if err != nil {
		return spec, false
	}
	current, err := os.ReadFile(prepared.PlistPath)
	return prepared, err == nil && bytes.Equal(current, content)
}

func (a *App) captureApplyState(key string) (job.Spec, bool, bool, error) {
	previous, err := a.store.Load(key)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return job.Spec{}, false, false, nil
		}
		return job.Spec{}, false, false, err
	}
	loaded, err := a.isLoaded(previous)
	if err != nil {
		return job.Spec{}, false, false, fmt.Errorf("load-state check failed before update: %w", err)
	}
	return previous, true, loaded, nil
}

func (a *App) rollbackApplyFailure(installed job.Spec, previous job.Spec, hadPrevious bool, previousLoaded bool, unloadInstalled bool, applyErr error) error {
	if rollbackErr := a.rollbackApplyState(installed, previous, hadPrevious, previousLoaded, unloadInstalled); rollbackErr != nil {
		return fmt.Errorf("%v (rollback failed: %w)", applyErr, rollbackErr)
	}
	return applyErr
}

func (a *App) rollbackApplyState(installed job.Spec, previous job.Spec, hadPrevious bool, previousLoaded bool, unloadInstalled bool) error {
	if unloadInstalled {
		if err := a.runner.Bootout(installed); err != nil && !isMissingServiceError(err) {
			return fmt.Errorf("bootout failed job: %w", err)
		}
	}
	if hadPrevious {
		restored, err := a.store.Install(previous)
		if err != nil {
			return fmt.Errorf("restore previous managed state: %w", err)
		}
		if previousLoaded {
			if err := a.runner.Bootstrap(restored); err != nil {
				return fmt.Errorf("restore previous launchd job: %w", err)
			}
		}
		return nil
	}
	if _, err := a.store.Remove(installed.ManagedKey()); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove failed managed state: %w", err)
	}
	return nil
}

func (a *App) printApplyPlan(specs []job.Spec, orphanedSpecs []job.Spec, prune bool) error {
	if _, err := fmt.Fprintln(a.stdout, "apply will:"); err != nil {
		return err
	}
	changes := 0
	for _, spec := range specs {
		action, err := a.describeApplyAction(spec)
		if err != nil {
			return err
		}
		if _, err := fmt.Fprintf(a.stdout, "- %s %s job: %s (%s)\n", action, spec.Target, spec.Name, describeTriggerOrSchedule(spec)); err != nil {
			return err
		}
		changes++
	}
	for _, spec := range orphanedSpecs {
		action := "prompt to prune"
		if prune {
			action = "prune"
		}
		if _, err := fmt.Fprintf(a.stdout, "- %s managed job: %s (%s)\n", action, spec.Name, spec.Target); err != nil {
			return err
		}
		changes++
	}
	if changes == 0 {
		if _, err := fmt.Fprintln(a.stdout, "- no job changes"); err != nil {
			return err
		}
	}
	_, err := fmt.Fprintln(a.stdout, "dry run: no changes made")
	return err
}

func (a *App) describeApplyAction(spec job.Spec) (applyAction, error) {
	spec.EnvironmentFilePath = a.store.EnvFilePath()
	spec.RuntimeBinaryPath = a.store.RuntimeBinaryPath()
	_, hadPrevious, previousLoaded, err := a.captureApplyState(spec.ManagedKey())
	if err != nil {
		return "", err
	}
	return a.planApply(spec, hadPrevious, previousLoaded), nil
}
