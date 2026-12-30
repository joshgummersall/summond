package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/joshgummersall/summond/internal/job"
	"github.com/joshgummersall/summond/internal/state"
)

// kickRunner runs onKick when a job is kickstarted, in place of launchd.
type kickRunner struct {
	*fakeRunner
	onKick func(job.Spec)
}

func (k kickRunner) Kickstart(spec job.Spec) error {
	k.onKick(spec)
	return nil
}

// newOutputApp returns an app with one hourly job per script in jobs, and its
// output buffers, emptied after the apply.
func newOutputApp(t *testing.T, jobs map[string]string) (app *App, stdout, stderr *bytes.Buffer) {
	t.Helper()
	app = newTestApp(t)
	stdout, stderr = &bytes.Buffer{}, &bytes.Buffer{}
	app.stdout, app.stderr = stdout, stderr
	var lines []string
	for name, script := range jobs {
		lines = append(lines, "[jobs."+name+"]", "shell_command = '''"+script+"'''", `schedule = "daily"`, "hour = 0", "minute = 0", `env = { TOKEN = "s3cret" }`)
	}
	if err := app.run([]string{"apply", writeTestConfig(t, lines...)}); err != nil {
		t.Fatalf("apply error = %v", err)
	}
	stdout.Reset()
	stderr.Reset()
	return app, stdout, stderr
}

func mustLoad(t *testing.T, app *App, name string) job.Spec {
	t.Helper()
	spec, err := app.loadManagedSpec(name)
	if err != nil {
		t.Fatal(err)
	}
	return spec
}

func wantExit(t *testing.T, err error, code int) {
	t.Helper()
	var exit ExitError
	if !errors.As(err, &exit) || exit.Code != code {
		t.Fatalf("error = %#v, want exit code %d", err, code)
	}
}

func TestListShowsUnloadedJob(t *testing.T) {
	app, stdout, _ := newOutputApp(t, map[string]string{"lost": "true"})
	missing := func() {
		app.runner = &fakeRunner{printErr: map[string]error{"lost": errors.New("Could not find service")}}
		stdout.Reset()
	}
	missing()
	if err := app.run([]string{"list"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(stdout.String(), "not loaded") {
		t.Errorf("list = %q", stdout)
	}
	if err := app.run([]string{"exec", "lost"}); err != nil {
		t.Fatal(err)
	}
	missing()
	if err := app.run([]string{"list"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(stdout.String(), "not loaded (last run: ok ") {
		t.Errorf("list = %q", stdout)
	}
	missing()
	if err := app.run([]string{"state", "lost"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(stdout.String(), `"loaded": false`) {
		t.Errorf("state = %q", stdout)
	}
}

func TestListReportsUnknownLoadState(t *testing.T) {
	app, stdout, stderr := newOutputApp(t, map[string]string{"a": "true"})
	app.runner = &fakeRunner{printErr: map[string]error{"a": errors.New("permission denied")}}
	if err := app.run([]string{"list"}); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(stdout.String(), "not loaded") || !strings.Contains(stderr.String(), "could not say") {
		t.Errorf("stdout = %q, stderr = %q", stdout, stderr)
	}
}

func TestListJSON(t *testing.T) {
	app, stdout, _ := newOutputApp(t, map[string]string{"midnight": "true"})
	if err := app.run([]string{"list", "--json"}); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(stdout.String(), "s3cret") {
		t.Fatalf("list --json shows an env value: %s", stdout)
	}
	var jobs []map[string]any
	if err := json.Unmarshal(stdout.Bytes(), &jobs); err != nil {
		t.Fatal(err)
	}
	got := jobs[0]
	schedule := got["schedule"].(map[string]any)
	if schedule["kind"] != "daily" || schedule["hour"] != 0.0 || schedule["minute"] != 0.0 {
		t.Errorf("schedule = %v", schedule)
	}
	if got["failure_count"] != 0.0 || got["loaded"] != true || got["status"] != "never" {
		t.Errorf("job = %v", got)
	}
	if got["key"] != mustLoad(t, app, "midnight").ManagedKey() {
		t.Errorf("key = %v", got["key"])
	}
	if env := got["environment"].(map[string]any); env["TOKEN"] != hiddenValue {
		t.Errorf("environment = %v", env)
	}
}

func TestListJSONWithoutJobsIsEmptyArray(t *testing.T) {
	app := newTestApp(t)
	var stdout bytes.Buffer
	app.stdout = &stdout
	if err := app.run([]string{"list", "--json"}); err != nil {
		t.Fatal(err)
	}
	if stdout.String() != "[]\n" {
		t.Fatalf("stdout = %q", stdout.String())
	}
}

func TestListShowsKeyForSameNamedJobs(t *testing.T) {
	app, stdout, _ := newOutputApp(t, map[string]string{"dup": "true", "single": "true"})
	key := mustLoad(t, app, "dup").ManagedKey()
	if err := app.run([]string{"add", "dup", "--schedule", "daily", "--", "/bin/echo"}); err != nil {
		t.Fatal(err)
	}
	stdout.Reset()
	if err := app.run([]string{"list"}); err != nil {
		t.Fatal(err)
	}
	if got := stdout.String(); !strings.Contains(got, "\n"+key+" ") || !strings.Contains(got, "\ndup ") || !strings.Contains(got, "\nsingle ") {
		t.Fatalf("list = %q", got)
	}
}

func TestInterruptedRunIsNotShownAsRunning(t *testing.T) {
	app, _, _ := newOutputApp(t, map[string]string{"a": "true"})
	key := mustLoad(t, app, "a").ManagedKey()
	unlock, acquired, err := app.store.TryLockExecution(key)
	if err != nil || !acquired {
		t.Fatalf("TryLockExecution() = %v, %v", acquired, err)
	}
	if err := app.store.RecordExecutionStart(key, time.Now()); err != nil {
		t.Fatal(err)
	}
	if got := app.viewJob(mustLoad(t, app, "a")).Status; got != statusRunning {
		t.Errorf("status with the lock held = %s", got)
	}
	if err := app.run([]string{"kill", "a"}); err == nil || !strings.Contains(err.Error(), "outside launchd") {
		t.Errorf("kill error = %v", err)
	}
	if got := mustLoad(t, app, "a"); got.RunCount != 0 {
		t.Errorf("kill recorded a run that is still going: %+v", got.RecentRuns)
	}
	unlock()
	if got := app.viewJob(mustLoad(t, app, "a")).Status; got != statusInterrupted {
		t.Errorf("status with the lock free = %s", got)
	}
	app.runner = &fakeRunner{printText: map[string]string{"a": "state = running"}}
	if got := app.viewJob(mustLoad(t, app, "a")).Status; got != statusRunning {
		t.Errorf("status while launchd runs it = %s", got)
	}
}

func TestKillReportsDelayedRun(t *testing.T) {
	app, stdout, _ := newOutputApp(t, map[string]string{"a": "true"})
	key := mustLoad(t, app, "a").ManagedKey()
	runner := &fakeRunner{printText: map[string]string{"a": "\tstate = spawn scheduled\n"}}
	app.runner = runner
	kill := func(when string) {
		t.Helper()
		stdout.Reset()
		if err := app.run([]string{"kill", "a"}); err == nil || !strings.Contains(err.Error(), "launchd will start it") {
			t.Errorf("%s: kill error = %v", when, err)
		}
		if got := stdout.String(); got != "" {
			t.Errorf("%s: stdout = %q", when, got)
		}
	}
	kill("never ran")
	if err := app.run([]string{"exec", "a"}); err != nil {
		t.Fatal(err)
	}
	kill("last run finished")
	if err := app.store.RecordExecutionStart(key, time.Now()); err != nil {
		t.Fatal(err)
	}
	kill("last run interrupted")
	if got := mustLoad(t, app, "a"); got.RunCount != 1 || got.LastFinishedAt != nil {
		t.Errorf("kill changed the recorded state: %+v", got)
	}
}

func TestExecSkipExitCode(t *testing.T) {
	app, _, _ := newOutputApp(t, map[string]string{"a": "true"})
	unlock, acquired, err := app.store.TryLockExecution(mustLoad(t, app, "a").ManagedKey())
	if err != nil || !acquired {
		t.Fatalf("TryLockExecution() = %v, %v", acquired, err)
	}
	defer unlock()
	app.getppid = func() int { return 100 }
	wantExit(t, app.run([]string{"exec", "a"}), exitSkipped)
	app.getppid = func() int { return 1 }
	if err := app.run([]string{"exec", "a"}); err != nil {
		t.Fatalf("launchd exec error = %v", err)
	}
}

func TestLogsRunShowsEarlierRun(t *testing.T) {
	app, stdout, stderr := newOutputApp(t, map[string]string{"a": `echo "out $TRY"; echo "err $TRY" >&2; exit $TRY`})
	for _, try := range []string{"3", "0"} {
		if err := app.run([]string{"env", "set", "TRY=" + try}); err != nil {
			t.Fatal(err)
		}
		_ = app.run([]string{"exec", "a"})
	}
	for run, want := range map[string]string{"1": "0", "2": "3"} {
		stdout.Reset()
		stderr.Reset()
		if err := app.run([]string{"logs", "a", "--run", run}); err != nil {
			t.Fatal(err)
		}
		if stdout.String() != "out "+want+"\n" || stderr.String() != "err "+want+"\n" {
			t.Errorf("run %s: stdout = %q, stderr = %q", run, stdout, stderr)
		}
	}
	for _, args := range [][]string{{"--run", "3"}, {"--run", "0"}, {"--run", "1", "-n", "5"}, {"--run", "1", "-f"}} {
		if err := app.run(append([]string{"logs", "a"}, args...)); err == nil {
			t.Errorf("logs %v error = nil", args)
		}
	}
}

func TestLogsRunReportsRotatedOutput(t *testing.T) {
	setLogRotateMax(t, 4)
	app, stdout, stderr := newOutputApp(t, map[string]string{"a": "echo long output"})
	for range 2 {
		if err := app.run([]string{"exec", "a"}); err != nil {
			t.Fatal(err)
		}
	}
	stdout.Reset()
	wantExit(t, app.run([]string{"logs", "a", "--run", "2"}), 1)
	if stdout.Len() != 0 || !strings.Contains(stderr.String(), "stdout.log.1") {
		t.Errorf("stdout = %q, stderr = %q", stdout, stderr)
	}
	if err := app.run([]string{"logs", "a", "--run", "1"}); err != nil || stdout.String() != "long output\n" {
		t.Errorf("run 1: %v, stdout = %q", err, stdout)
	}
}

func TestLogsSaysWhyThereIsNoOutput(t *testing.T) {
	app, _, stderr := newOutputApp(t, map[string]string{"a": "true"})
	if err := app.run([]string{"logs", "a"}); err != nil || !strings.Contains(stderr.String(), "has not run yet") {
		t.Errorf("never run: %v, stderr = %q", err, stderr)
	}
	if err := app.run([]string{"exec", "a"}); err != nil {
		t.Fatal(err)
	}
	stderr.Reset()
	if err := app.run([]string{"logs", "a"}); err != nil || !strings.Contains(stderr.String(), "wrote no output") {
		t.Errorf("silent run: %v, stderr = %q", err, stderr)
	}
}

func TestRestartWait(t *testing.T) {
	record := func(app *App, spec job.Spec, code int, message string) {
		now := time.Now()
		if err := app.store.RecordExecutionFinish(spec.ManagedKey(), job.ExecutionRecord{StartedAt: now, FinishedAt: &now, ExitCode: &code, Error: message}); err != nil {
			t.Error(err)
		}
	}
	tests := []struct {
		name string
		kick func(*App, job.Spec)
		code int
	}{
		{"success", func(app *App, s job.Spec) { record(app, s, 0, "") }, 0},
		{"failure", func(app *App, s job.Spec) { record(app, s, 7, "exit status 7") }, 7},
		{"never starts", func(*App, job.Spec) {}, exitTimeout},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			app, _, _ := newOutputApp(t, map[string]string{"a": "exit 5"})
			_ = app.run([]string{"exec", "a"}) // an older failure must not count
			app.runner = kickRunner{&fakeRunner{}, func(s job.Spec) { tt.kick(app, s) }}
			err := app.run([]string{"restart", "a", "--wait", "--timeout", "50ms"})
			if tt.code == 0 {
				if err != nil {
					t.Fatalf("error = %v", err)
				}
				return
			}
			wantExit(t, err, tt.code)
		})
	}
	app, _, _ := newOutputApp(t, map[string]string{"a": "true"})
	if err := app.run([]string{"restart", "a", "--timeout", "1s"}); err == nil {
		t.Error("--timeout without --wait: error = nil")
	}
}

func TestUnknownJobError(t *testing.T) {
	for _, app := range []*App{newTestApp(t), newDaemonTestApp(t)} {
		for _, command := range []string{"logs", "state", "exec", "restart", "kill", "remove", "plist", "cd"} {
			err := app.run([]string{command, "nope"})
			if err == nil || !strings.Contains(err.Error(), `job named "nope"`) || !strings.Contains(err.Error(), "summond list") {
				t.Errorf("%s error = %v", command, err)
			}
			if !errors.Is(err, os.ErrNotExist) {
				t.Errorf("%s error does not wrap ErrNotExist", command)
			}
		}
	}
}

func TestEnvListKeysHidesValues(t *testing.T) {
	app := newTestApp(t)
	var stdout bytes.Buffer
	app.stdout = &stdout
	if err := app.run([]string{"env", "set", "TOKEN=s3cret"}); err != nil {
		t.Fatal(err)
	}
	stdout.Reset()
	if err := app.run([]string{"env", "list", "--keys"}); err != nil || stdout.String() != "PATH\nTOKEN\n" {
		t.Fatalf("error = %v, stdout = %q", err, stdout.String())
	}
}

func TestMissingCommandWarning(t *testing.T) {
	app, _, stderr := newOutputApp(t, nil)
	if err := app.run([]string{"add", "a", "--schedule", "daily", "--dry-run", "--", "/no/such/bin"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(stderr.String(), "/no/such/bin does not exist") {
		t.Errorf("stderr = %q", stderr)
	}
	stderr.Reset()
	if err := app.run([]string{"add", "a", "--schedule", "daily", "--dry-run", "--", "/bin/echo"}); err != nil || stderr.Len() != 0 {
		t.Errorf("error = %v, stderr = %q", err, stderr)
	}
}

func TestVersionFlagMatchesCommand(t *testing.T) {
	var outputs []string
	for _, arg := range []string{"version", "--version"} {
		app := newTestApp(t)
		var stdout bytes.Buffer
		app.stdout = &stdout
		if err := app.run([]string{arg}); err != nil {
			t.Fatal(err)
		}
		outputs = append(outputs, stdout.String())
	}
	if outputs[0] != outputs[1] {
		t.Fatalf("version = %q, --version = %q", outputs[0], outputs[1])
	}
}

func TestExecRecordsAttempts(t *testing.T) {
	app := newTestApp(t)
	config := writeTestConfig(t, "[jobs.a]", `shell_command = "exit 3"`, `schedule = "daily"`, "retry = { attempts = 1 }")
	if err := app.run([]string{"apply", config}); err != nil {
		t.Fatal(err)
	}
	wantExit(t, app.run([]string{"exec", "a"}), 3)
	if run := mustLoad(t, app, "a").RecentRuns[0]; run.Attempts != 2 || run.Error == state.KilledError {
		t.Fatalf("run = %+v", run)
	}
}
