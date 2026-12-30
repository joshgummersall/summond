package cli

import (
	"strings"

	"github.com/joshgummersall/summond/internal/job"
)

// jobStatus is a job's last-run status in JSON output.
type jobStatus string

const (
	statusNever       jobStatus = "never"
	statusRunning     jobStatus = "running"
	statusInterrupted jobStatus = "interrupted"
	statusOK          jobStatus = "ok"
	statusFailed      jobStatus = "failed"
)

// jobView is a job as list --json and state print it: the stored state plus
// what launchd says about the job now.
type jobView struct {
	Key string `json:"key"`
	job.Spec
	// Schedule hides Spec.Schedule, which drops zero values such as hour 0.
	Schedule scheduleView `json:"schedule"`
	// Loaded is nil when launchctl could not say.
	Loaded *bool     `json:"loaded"`
	Status jobStatus `json:"status"`
}

type scheduleView struct {
	job.Schedule
	Hour   *int `json:"hour,omitempty"`
	Minute *int `json:"minute,omitempty"`
}

func newScheduleView(s job.Schedule) scheduleView {
	view := scheduleView{Schedule: s}
	calendar := s.Kind == job.ScheduleCalendar
	if s.HourSet || calendar {
		view.Hour = &s.Hour
	}
	if s.MinuteSet || calendar {
		view.Minute = &s.Minute
	}
	return view
}

// viewJob asks launchd about spec and returns its view.
func (a *App) viewJob(spec job.Spec) jobView {
	view := jobView{Key: spec.ManagedKey(), Spec: spec, Schedule: newScheduleView(spec.Schedule)}
	text, err := a.runner.Print(spec)
	if err == nil || isMissingServiceError(err) {
		loaded := err == nil
		view.Loaded = &loaded
	} else {
		a.logger.Info("cannot read launchd load state", "name", spec.Name, "error", err)
	}
	view.Status = a.jobStatus(spec, err == nil && strings.Contains(text, "state = running"))
	return view
}

// jobStatus returns spec's last-run status. A run that is recorded as started
// but not finished is interrupted when launchd does not run it and no process
// holds its execution lock: the process died before it could record the end.
func (a *App) jobStatus(spec job.Spec, launchdRunning bool) jobStatus {
	switch {
	case spec.LastStartedAt == nil:
		return statusNever
	case spec.LastFinishedAt == nil:
		// Jobs that allow overlapping runs take no lock, so for them there
		// is no evidence that a run died.
		if launchdRunning || spec.Concurrency {
			return statusRunning
		}
		if held, err := a.runLockHeld(spec); err != nil || held {
			return statusRunning
		}
		return statusInterrupted
	case spec.LastExitCode != nil && *spec.LastExitCode == 0 && spec.LastError == "":
		return statusOK
	default:
		return statusFailed
	}
}

// describeStatus is the STATUS column of list.
func describeStatus(view jobView) string {
	last := describeLastRunStatus(view.Spec)
	if view.Status == statusInterrupted {
		last = "interrupted, started " + formatTimestamp(*view.LastStartedAt)
	}
	if view.Loaded == nil || *view.Loaded {
		return last
	}
	if view.Status == statusNever {
		return "not loaded"
	}
	return "not loaded (last run: " + last + ")"
}

// hiddenValue replaces env values in list --json.
const hiddenValue = "(hidden)"

func hideEnvValues(env map[string]string) map[string]string {
	hidden := make(map[string]string, len(env))
	for key := range env {
		hidden[key] = hiddenValue
	}
	return hidden
}
