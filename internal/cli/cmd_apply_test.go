package cli

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/joshgummersall/summond/internal/config"
	"github.com/joshgummersall/summond/internal/job"
)

func TestApplySetsUpStateOnFirstUse(t *testing.T) {
	for _, tc := range []struct {
		name     string
		euid     int
		header   string
		wantPath string
	}{
		{"agent", 501, "", "/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin"},
		{"daemon", 0, `target = "daemon"`, "/usr/bin:/bin:/usr/sbin:/sbin"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			app := newRawTestApp(t)
			app.geteuid = func() int { return tc.euid }
			var stdout bytes.Buffer
			app.stdout = &stdout
			home := app.store.Paths().Home
			if _, err := os.Stat(home); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("state home exists before apply: %v", err)
			}

			configPath := filepath.Join(testHome(t), "summond.toml")
			data := tc.header + "\n[jobs.cleanup]\ncommand = \"/bin/echo\"\nschedule = \"daily\"\nhour = 3\nminute = 45\n"
			if err := os.WriteFile(configPath, []byte(data), 0o644); err != nil {
				t.Fatalf("WriteFile() error = %v", err)
			}

			if err := app.run([]string{"apply", "--dry-run", configPath}); err != nil {
				t.Fatalf("apply --dry-run error = %v", err)
			}
			if _, err := os.Stat(home); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("dry run created state home: %v", err)
			}

			if err := app.run([]string{"apply", configPath}); err != nil {
				t.Fatalf("apply error = %v", err)
			}
			assertDefaultEnvFile(t, app.store.EnvFilePath(), tc.wantPath)
			if _, err := os.Stat(app.store.RuntimeBinaryPath()); err != nil {
				t.Fatalf("runtime binary: %v", err)
			}
			if _, err := app.loadManagedSpec("cleanup"); err != nil {
				t.Fatalf("Load() error = %v", err)
			}
		})
	}
}

// assertDefaultEnvFile checks that path holds a default env file that seeds
// PATH for launchd jobs with wantPath, with mode 0600.
func assertDefaultEnvFile(t *testing.T, path, wantPath string) {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("env file: %v", err)
	}
	if mode := info.Mode().Perm(); mode != 0o600 {
		t.Fatalf("env file mode = %o, want 600", mode)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile() error = %v", err)
	}
	if want := "{\n  \"PATH\": \"" + wantPath + "\"\n}\n"; string(data) != want {
		t.Fatalf("env file = %q, want %q", data, want)
	}
}

func TestApplyConfig(t *testing.T) {
	app := newTestApp(t)
	var stdout bytes.Buffer
	app.stdout = &stdout
	runner := app.runner.(*fakeRunner)

	configPath := filepath.Join(testHome(t), "summond.toml")
	data := strings.Join([]string{
		"[jobs.cleanup]",
		`command = "/bin/echo"`,
		`args = ["clean"]`,
		`schedule = "daily"`,
		"hour = 3",
		"minute = 45",
		"",
		"[jobs.cleanup.env]",
		`MODE = "nightly"`,
	}, "\n")
	if err := os.WriteFile(configPath, []byte(data), 0o644); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}

	if err := app.run([]string{"apply", configPath}); err != nil {
		t.Fatalf("apply error = %v", err)
	}
	if len(runner.bootedOut) != 1 || runner.bootedOut[0] != "cleanup" {
		t.Fatalf("bootedOut = %#v", runner.bootedOut)
	}
	if len(runner.bootstrapped) != 1 || runner.bootstrapped[0] != "cleanup" {
		t.Fatalf("bootstrapped = %#v", runner.bootstrapped)
	}
	spec, err := app.loadManagedSpec("cleanup")
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if got, want := spec.EnvironmentFilePath, app.store.EnvFilePath(); got != want {
		t.Fatalf("EnvironmentFilePath = %q, want %q", got, want)
	}
	if got := stdout.String(); got != "- create: cleanup\napplied 1 job(s)\n" {
		t.Fatalf("stdout = %q", got)
	}
}

func TestApplyDryRunPrintsPlanWithoutApplying(t *testing.T) {
	app := newTestApp(t)
	var stdout bytes.Buffer
	app.stdout = &stdout
	runner := app.runner.(*fakeRunner)

	configPath := filepath.Join(testHome(t), "summond.toml")
	data := strings.Join([]string{
		"[jobs.cleanup]",
		`command = "/bin/echo"`,
		`schedule = "daily"`,
		"hour = 3",
		"minute = 45",
	}, "\n")
	if err := os.WriteFile(configPath, []byte(data), 0o644); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}

	if err := app.run([]string{"apply", "--dry-run", configPath}); err != nil {
		t.Fatalf("apply dry-run error = %v", err)
	}
	got := stdout.String()
	if !strings.Contains(got, "apply will:\n") ||
		!strings.Contains(got, "- create agent job: cleanup (daily at 03:45)\n") ||
		!strings.Contains(got, "dry run: no changes made\n") {
		t.Fatalf("stdout = %q", got)
	}
	if len(runner.bootstrapped) != 0 || len(runner.bootedOut) != 0 {
		t.Fatalf("runner changed state: bootstrapped=%#v bootedOut=%#v", runner.bootstrapped, runner.bootedOut)
	}
	if _, err := app.loadManagedSpec("cleanup"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("Load(cleanup) error = %v, want not exist", err)
	}
}

func TestApplyDefaultsToSummondTomlInWorkingDirectory(t *testing.T) {
	app := newTestApp(t)
	var stdout bytes.Buffer
	app.stdout = &stdout
	runner := app.runner.(*fakeRunner)
	wd := testHome(t)
	prevWD, err := os.Getwd()
	if err != nil {
		t.Fatalf("Getwd() error = %v", err)
	}
	if err := os.Chdir(wd); err != nil {
		t.Fatalf("Chdir() error = %v", err)
	}
	defer func() {
		_ = os.Chdir(prevWD)
	}()

	data := strings.Join([]string{
		"[jobs.cleanup]",
		`command = "/bin/echo"`,
		`args = ["clean"]`,
		`schedule = "daily"`,
		"hour = 3",
		"minute = 45",
	}, "\n")
	if err := os.WriteFile("summond.toml", []byte(data), 0o644); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}

	if err := app.run([]string{"apply"}); err != nil {
		t.Fatalf("apply error = %v", err)
	}
	if len(runner.bootstrapped) != 1 || runner.bootstrapped[0] != "cleanup" {
		t.Fatalf("bootstrapped = %#v", runner.bootstrapped)
	}
	if got := stdout.String(); got != "- create: cleanup\napplied 1 job(s)\n" {
		t.Fatalf("stdout = %q", got)
	}
}

func TestApplyFailsWhenBootstrapFails(t *testing.T) {
	app := newTestApp(t)
	var stdout bytes.Buffer
	app.stdout = &stdout
	runner := app.runner.(*fakeRunner)
	runner.bootstrapErr = map[string]error{"cleanup": errors.New("launchctl bootstrap failed")}

	configPath := filepath.Join(testHome(t), "summond.toml")
	data := strings.Join([]string{
		"[jobs.cleanup]",
		`command = "/bin/echo"`,
		`args = ["clean"]`,
		`schedule = "daily"`,
		"hour = 3",
		"minute = 45",
	}, "\n")
	if err := os.WriteFile(configPath, []byte(data), 0o644); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}

	err := app.run([]string{"apply", configPath})
	var exitErr ExitError
	if !errors.As(err, &exitErr) || exitErr.Code != 1 {
		t.Fatalf("apply error = %v", err)
	}
	if len(runner.bootedOut) < 1 || runner.bootedOut[0] != "cleanup" {
		t.Fatalf("bootedOut = %#v", runner.bootedOut)
	}
	if len(runner.bootstrapped) != 1 || runner.bootstrapped[0] != "cleanup" {
		t.Fatalf("bootstrapped = %#v", runner.bootstrapped)
	}
	if got := stdout.String(); got != "applied 0 job(s)\nfailed 1 job(s):\n- cleanup: bootstrap failed: launchctl bootstrap failed\n" {
		t.Fatalf("stdout = %q", got)
	}
	if _, err := app.loadManagedSpec("cleanup"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("Load(cleanup) error = %v, want not exist", err)
	}
}

func TestApplyRollbackRestoresPreviousSpecOnFailure(t *testing.T) {
	app := newTestApp(t)
	var stdout bytes.Buffer
	app.stdout = &stdout
	runner := app.runner.(*fakeRunner)

	configPath := filepath.Join(testHome(t), "summond.toml")
	initialData := strings.Join([]string{
		`group = "tests"`,
		"",
		"[jobs.cleanup]",
		`command = "/bin/echo"`,
		`args = ["old"]`,
		`schedule = "daily"`,
		"hour = 3",
		"minute = 45",
	}, "\n")
	if err := os.WriteFile(configPath, []byte(initialData), 0o644); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}
	if err := app.run([]string{"apply", configPath}); err != nil {
		t.Fatalf("initial apply error = %v", err)
	}

	stdout.Reset()
	runner.bootstrapped = nil
	runner.bootedOut = nil
	runner.bootstrapErr = map[string]error{"cleanup": errors.New("launchctl bootstrap failed")}

	updatedData := strings.Join([]string{
		`group = "tests"`,
		"",
		"[jobs.cleanup]",
		`command = "/bin/echo"`,
		`args = ["new"]`,
		`schedule = "daily"`,
		"hour = 3",
		"minute = 45",
	}, "\n")
	if err := os.WriteFile(configPath, []byte(updatedData), 0o644); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}

	err := app.run([]string{"apply", configPath})
	var exitErr ExitError
	if !errors.As(err, &exitErr) || exitErr.Code != 1 {
		t.Fatalf("apply error = %v", err)
	}
	spec, loadErr := app.loadManagedSpec("cleanup")
	if loadErr != nil {
		t.Fatalf("Load(cleanup) error = %v", loadErr)
	}
	if got, want := spec.Args, []string{"old"}; len(got) != len(want) || got[0] != want[0] {
		t.Fatalf("Args = %#v, want %#v", got, want)
	}
}

func TestApplyRollbackRemovesNewSpecOnFailure(t *testing.T) {
	app := newTestApp(t)
	var stdout bytes.Buffer
	app.stdout = &stdout
	runner := app.runner.(*fakeRunner)
	runner.bootstrapErr = map[string]error{"cleanup": errors.New("launchctl bootstrap failed")}

	configPath := filepath.Join(testHome(t), "summond.toml")
	data := strings.Join([]string{
		"[jobs.cleanup]",
		`command = "/bin/echo"`,
		`args = ["clean"]`,
		`schedule = "daily"`,
		"hour = 3",
		"minute = 45",
	}, "\n")
	if err := os.WriteFile(configPath, []byte(data), 0o644); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}

	err := app.run([]string{"apply", configPath})
	var exitErr ExitError
	if !errors.As(err, &exitErr) || exitErr.Code != 1 {
		t.Fatalf("apply error = %v", err)
	}
	if _, loadErr := app.loadManagedSpec("cleanup"); !errors.Is(loadErr, os.ErrNotExist) {
		t.Fatalf("Load(cleanup) error = %v, want not exist", loadErr)
	}
}

func TestApplySkipsBootoutWhenServiceIsMissing(t *testing.T) {
	app := newTestApp(t)
	var stdout bytes.Buffer
	app.stdout = &stdout
	runner := app.runner.(*fakeRunner)
	runner.printErr = map[string]error{"cleanup": errors.New("Could not find service \"com.joshgummersall.summond.cleanup\" in domain")}

	configPath := filepath.Join(testHome(t), "summond.toml")
	data := strings.Join([]string{
		"[jobs.cleanup]",
		`command = "/bin/echo"`,
		`args = ["clean"]`,
		`schedule = "daily"`,
		"hour = 3",
		"minute = 45",
	}, "\n")
	if err := os.WriteFile(configPath, []byte(data), 0o644); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}

	if err := app.run([]string{"apply", configPath}); err != nil {
		t.Fatalf("apply error = %v", err)
	}
	if len(runner.bootedOut) != 0 {
		t.Fatalf("bootedOut = %#v", runner.bootedOut)
	}
	if len(runner.bootstrapped) != 1 || runner.bootstrapped[0] != "cleanup" {
		t.Fatalf("bootstrapped = %#v", runner.bootstrapped)
	}
	if got := stdout.String(); strings.Contains(got, "bootout before bootstrap failed") || strings.Contains(got, "load-state check failed") {
		t.Fatalf("stdout = %q", got)
	}
}

func TestApplyFailsWhenBootoutFails(t *testing.T) {
	app := newTestApp(t)
	var stdout bytes.Buffer
	app.stdout = &stdout
	runner := app.runner.(*fakeRunner)
	runner.bootoutErr = map[string]error{"cleanup": errors.New("launchctl bootout failed")}

	configPath := filepath.Join(testHome(t), "summond.toml")
	data := strings.Join([]string{
		"[jobs.cleanup]",
		`command = "/bin/echo"`,
		`args = ["clean"]`,
		`schedule = "daily"`,
		"hour = 3",
		"minute = 45",
	}, "\n")
	if err := os.WriteFile(configPath, []byte(data), 0o644); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}

	err := app.run([]string{"apply", configPath})
	var exitErr ExitError
	if !errors.As(err, &exitErr) || exitErr.Code != 1 {
		t.Fatalf("apply error = %v", err)
	}
	if len(runner.bootedOut) < 1 || runner.bootedOut[0] != "cleanup" {
		t.Fatalf("bootedOut = %#v", runner.bootedOut)
	}
	if got := stdout.String(); got != "applied 0 job(s)\nfailed 1 job(s):\n- cleanup: bootout before bootstrap failed: launchctl bootout failed\n" {
		t.Fatalf("stdout = %q", got)
	}
	if _, err := app.loadManagedSpec("cleanup"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("Load(cleanup) error = %v, want not exist", err)
	}
}

func TestApplyFailsWhenVerificationFails(t *testing.T) {
	app := newTestApp(t)
	var stdout bytes.Buffer
	app.stdout = &stdout
	runner := app.runner.(*fakeRunner)
	runner.printText = map[string]string{"cleanup": "com.joshgummersall.summond.cleanup\n/bin/echo\n"}

	configPath := filepath.Join(testHome(t), "summond.toml")
	data := strings.Join([]string{
		"[jobs.cleanup]",
		`command = "/bin/echo"`,
		`args = ["clean"]`,
		`schedule = "daily"`,
		"hour = 3",
		"minute = 45",
	}, "\n")
	if err := os.WriteFile(configPath, []byte(data), 0o644); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}

	err := app.run([]string{"apply", configPath})
	var exitErr ExitError
	if !errors.As(err, &exitErr) || exitErr.Code != 1 {
		t.Fatalf("apply error = %v", err)
	}
	got := stdout.String()
	if !strings.Contains(got, "applied 0 job(s)\nfailed 1 job(s):\n- cleanup: loaded job verification failed: missing ") {
		t.Fatalf("stdout = %q", got)
	}
}

func TestApplyUsesChecksumForVerificationWhenAvailable(t *testing.T) {
	app := newTestApp(t)
	var stdout bytes.Buffer
	app.stdout = &stdout
	runner := app.runner.(*fakeRunner)

	configPath := filepath.Join(testHome(t), "summond.toml")
	data := strings.Join([]string{
		"[jobs.cleanup]",
		`command = "/bin/echo"`,
		`args = ["clean"]`,
		`schedule = "daily"`,
		"hour = 3",
		"minute = 45",
	}, "\n")
	if err := os.WriteFile(configPath, []byte(data), 0o644); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}

	specs, err := config.LoadFile(configPath)
	if err != nil {
		t.Fatalf("LoadFile() error = %v", err)
	}
	spec := specs[0]
	spec.EnvironmentFilePath = app.store.EnvFilePath()
	spec.RuntimeBinaryPath = app.store.RuntimeBinaryPath()
	installed, err := app.store.Install(spec)
	if err != nil {
		t.Fatalf("Install() error = %v", err)
	}
	runner.printText = map[string]string{"cleanup": "loaded checksum " + installed.Checksum}
	stdout.Reset()

	if err := app.run([]string{"apply", configPath}); err != nil {
		t.Fatalf("apply error = %v", err)
	}
	if got := stdout.String(); got != "- unchanged: cleanup\napplied 1 job(s)\n1 unchanged, not reloaded (to restart one: summond restart <name>)\n" {
		t.Fatalf("stdout = %q", got)
	}
}

func TestApplyPromptsAboutOrphanedManagedJobs(t *testing.T) {
	app, got := applyWithOrphanedJob(t, "n\n")
	if !strings.Contains(got, "applied 1 job(s)\n") || !strings.Contains(got, "jobs to prune:\n- sync\n") || !strings.Contains(got, "apply will remove these Summond-managed jobs. Continue? [y/N]: ") || !strings.Contains(got, "prune cancelled\n") {
		t.Fatalf("stdout = %q", got)
	}
	if _, err := app.loadManagedSpec("sync"); err != nil {
		t.Fatalf("expected sync metadata to remain, err = %v", err)
	}
}

func TestApplyPrunePromptDefaultsToNo(t *testing.T) {
	tests := []struct {
		name   string
		stdin  string
		pruned bool
	}{
		{name: "empty answer", stdin: "\n", pruned: false},
		{name: "no", stdin: "n\n", pruned: false},
		{name: "y", stdin: "y\n", pruned: true},
		{name: "yes", stdin: "yes\n", pruned: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			app, got := applyWithOrphanedJob(t, tt.stdin)
			_, loadErr := app.loadManagedSpec("sync")
			if tt.pruned {
				if !strings.Contains(got, "pruned 1 job(s)\n") || strings.Contains(got, "prune cancelled") {
					t.Fatalf("stdout = %q", got)
				}
				if loadErr == nil {
					t.Fatal("expected sync metadata to be removed")
				}
				return
			}
			if !strings.Contains(got, "prune cancelled\n") || strings.Contains(got, "pruned") {
				t.Fatalf("stdout = %q", got)
			}
			if loadErr != nil {
				t.Fatalf("expected sync metadata to remain, err = %v", loadErr)
			}
		})
	}
}

// applyWithOrphanedJob applies a config with two jobs, then applies a config
// that drops one of them, answering the prune prompt with stdin. It returns the
// app and the stdout of the second apply.
func applyWithOrphanedJob(t *testing.T, stdin string) (*App, string) {
	t.Helper()
	app := newTestApp(t)
	var stdout bytes.Buffer
	app.stdout = &stdout
	app.stdin = strings.NewReader(stdin)

	initialConfigPath := filepath.Join(testHome(t), "before.toml")
	initialData := strings.Join([]string{
		`group = "tests"`,
		"",
		"[jobs.cleanup]",
		`command = "/bin/echo"`,
		`schedule = "daily"`,
		"hour = 3",
		"minute = 45",
		"",
		"[jobs.sync]",
		`command = "/bin/echo"`,
		`schedule = "hourly"`,
		"minute = 15",
	}, "\n")
	if err := os.WriteFile(initialConfigPath, []byte(initialData), 0o644); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}
	if err := app.run([]string{"apply", initialConfigPath}); err != nil {
		t.Fatalf("apply error = %v", err)
	}

	stdout.Reset()

	updatedConfigPath := filepath.Join(testHome(t), "after.toml")
	updatedData := strings.Join([]string{
		`group = "tests"`,
		"",
		"[jobs.cleanup]",
		`command = "/bin/echo"`,
		`schedule = "daily"`,
		"hour = 3",
		"minute = 45",
	}, "\n")
	if err := os.WriteFile(updatedConfigPath, []byte(updatedData), 0o644); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}

	if err := app.run([]string{"apply", updatedConfigPath}); err != nil {
		t.Fatalf("apply error = %v", err)
	}
	return app, stdout.String()
}

func TestApplyPrunesManagedJobsMissingFromConfigWithFlag(t *testing.T) {
	app := newTestApp(t)
	var stdout bytes.Buffer
	app.stdout = &stdout
	runner := app.runner.(*fakeRunner)

	firstConfigPath := filepath.Join(testHome(t), "before.toml")
	firstData := strings.Join([]string{
		`group = "tests"`,
		"",
		"[jobs.cleanup]",
		`command = "/bin/echo"`,
		`schedule = "daily"`,
		"hour = 3",
		"minute = 45",
		"",
		"[jobs.sync]",
		`command = "/bin/echo"`,
		`schedule = "hourly"`,
		"minute = 15",
	}, "\n")
	if err := os.WriteFile(firstConfigPath, []byte(firstData), 0o644); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}
	if err := app.run([]string{"apply", firstConfigPath}); err != nil {
		t.Fatalf("apply error = %v", err)
	}

	stdout.Reset()
	runner.bootedOut = nil

	pruneConfigPath := filepath.Join(testHome(t), "after.toml")
	pruneData := strings.Join([]string{
		`group = "tests"`,
		"",
		"[jobs.cleanup]",
		`command = "/bin/echo"`,
		`schedule = "daily"`,
		"hour = 3",
		"minute = 45",
	}, "\n")
	if err := os.WriteFile(pruneConfigPath, []byte(pruneData), 0o644); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}

	if err := app.run([]string{"apply", "--prune", pruneConfigPath}); err != nil {
		t.Fatalf("apply error = %v", err)
	}
	if got := stdout.String(); got != "- update: cleanup\napplied 1 job(s)\njobs to prune:\n- sync\npruned 1 job(s)\n" {
		t.Fatalf("stdout = %q", got)
	}
	if !containsString(runner.bootedOut, "sync") {
		t.Fatalf("bootedOut = %#v", runner.bootedOut)
	}
	if _, err := app.loadManagedSpec("sync"); err == nil {
		t.Fatalf("expected sync metadata to be removed")
	}
	if _, err := app.loadManagedSpec("cleanup"); err != nil {
		t.Fatalf("expected cleanup metadata to remain, err = %v", err)
	}
}

func TestApplyDryRunWithPruneDoesNotRemoveOrphanedJobs(t *testing.T) {
	app := newTestApp(t)
	var stdout bytes.Buffer
	app.stdout = &stdout
	runner := app.runner.(*fakeRunner)

	firstConfigPath := filepath.Join(testHome(t), "before.toml")
	firstData := strings.Join([]string{
		`group = "tests"`,
		"",
		"[jobs.cleanup]",
		`command = "/bin/echo"`,
		`schedule = "daily"`,
		"hour = 3",
		"minute = 45",
		"",
		"[jobs.sync]",
		`command = "/bin/echo"`,
		`schedule = "hourly"`,
		"minute = 15",
	}, "\n")
	if err := os.WriteFile(firstConfigPath, []byte(firstData), 0o644); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}
	if err := app.run([]string{"apply", firstConfigPath}); err != nil {
		t.Fatalf("apply error = %v", err)
	}

	stdout.Reset()
	runner.bootedOut = nil
	runner.bootstrapped = nil

	pruneConfigPath := filepath.Join(testHome(t), "after.toml")
	pruneData := strings.Join([]string{
		`group = "tests"`,
		"",
		"[jobs.cleanup]",
		`command = "/bin/echo"`,
		`schedule = "daily"`,
		"hour = 3",
		"minute = 45",
	}, "\n")
	if err := os.WriteFile(pruneConfigPath, []byte(pruneData), 0o644); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}

	if err := app.run([]string{"apply", "--dry-run", "--prune", pruneConfigPath}); err != nil {
		t.Fatalf("apply dry-run error = %v", err)
	}
	got := stdout.String()
	if !strings.Contains(got, "- update agent job: cleanup (daily at 03:45)\n") ||
		!strings.Contains(got, "- prune managed job: sync (agent)\n") ||
		!strings.Contains(got, "dry run: no changes made\n") {
		t.Fatalf("stdout = %q", got)
	}
	if len(runner.bootedOut) != 0 || len(runner.bootstrapped) != 0 {
		t.Fatalf("runner changed state: bootedOut=%#v bootstrapped=%#v", runner.bootedOut, runner.bootstrapped)
	}
	if _, err := app.loadManagedSpec("sync"); err != nil {
		t.Fatalf("expected sync metadata to remain, err = %v", err)
	}
}

func TestApplyPrunesPerJobLogsAndLockFiles(t *testing.T) {
	app := newTestApp(t)
	var stdout bytes.Buffer
	app.stdout = &stdout

	stale, err := app.store.Install(job.Spec{
		Group:    "tests",
		Name:     "stale",
		Command:  "/bin/echo",
		Schedule: job.Schedule{Kind: job.ScheduleDaily, Hour: 3, HourSet: true, Minute: 45, MinuteSet: true},
	})
	if err != nil {
		t.Fatalf("Install(stale) error = %v", err)
	}
	if err := os.WriteFile(stale.StdoutPath, []byte("stdout\n"), 0o644); err != nil {
		t.Fatalf("WriteFile(stdout) error = %v", err)
	}
	if err := os.WriteFile(stale.StderrPath, []byte("stderr\n"), 0o644); err != nil {
		t.Fatalf("WriteFile(stderr) error = %v", err)
	}
	if err := os.WriteFile(app.store.MetadataPathForSpec(stale)+".lock", []byte("lock"), 0o644); err != nil {
		t.Fatalf("WriteFile(lock) error = %v", err)
	}

	configPath := filepath.Join(testHome(t), "current.toml")
	if err := os.WriteFile(configPath, []byte("group = \"tests\"\n\n[jobs.cleanup]\ncommand = \"/bin/echo\"\nschedule = \"daily\"\nhour = 3\nminute = 45\n"), 0o644); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}
	if err := app.run([]string{"apply", "--prune", configPath}); err != nil {
		t.Fatalf("apply error = %v", err)
	}

	for _, path := range []string{
		stale.StdoutPath,
		stale.StderrPath,
		app.store.MetadataPathForSpec(stale),
		app.store.MetadataPathForSpec(stale) + ".lock",
	} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("expected %s to be removed, stat err = %v", path, err)
		}
	}
}

func TestApplyWithPruneReportsNoJobsToPrune(t *testing.T) {
	app := newTestApp(t)
	var stdout bytes.Buffer
	app.stdout = &stdout

	configPath := filepath.Join(testHome(t), "summond.toml")
	if err := os.WriteFile(configPath, []byte("[jobs.cleanup]\ncommand = \"/bin/echo\"\nschedule = \"daily\"\nhour = 3\nminute = 45\n"), 0o644); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}
	if err := app.run([]string{"apply", configPath}); err != nil {
		t.Fatalf("apply error = %v", err)
	}

	stdout.Reset()
	if err := app.run([]string{"apply", "--prune", configPath}); err != nil {
		t.Fatalf("apply error = %v", err)
	}
	if got := stdout.String(); got != "- unchanged: cleanup\napplied 1 job(s)\n1 unchanged, not reloaded (to restart one: summond restart <name>)\n" {
		t.Fatalf("stdout = %q", got)
	}
}

func TestApplyRejectsConfigForOtherScope(t *testing.T) {
	for _, tc := range []struct {
		name    string
		app     func(*testing.T) *App
		header  string
		wantErr string
	}{
		{"daemon config in agent scope", newTestApp, `target = "daemon"`, "daemon jobs are managed as root; run: sudo summond apply"},
		{"agent config in daemon scope", newDaemonTestApp, `target = "agent"`, "agent jobs are managed without sudo; run: summond apply"},
		{"default config in daemon scope", newDaemonTestApp, "", "agent jobs are managed without sudo; run: summond apply"},
	} {
		for _, dryRun := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s dry-run=%t", tc.name, dryRun), func(t *testing.T) {
				app := tc.app(t)
				var stdout bytes.Buffer
				app.stdout = &stdout
				runner := app.runner.(*fakeRunner)

				configPath := filepath.Join(testHome(t), "summond.toml")
				data := strings.Join([]string{
					tc.header,
					"[jobs.cleanup]",
					`command = "/bin/echo"`,
					`schedule = "daily"`,
				}, "\n")
				if err := os.WriteFile(configPath, []byte(data), 0o644); err != nil {
					t.Fatalf("WriteFile() error = %v", err)
				}

				args := []string{"apply", configPath}
				if dryRun {
					args = []string{"apply", "--dry-run", configPath}
				}
				err := app.run(args)
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("apply error = %v, want %q", err, tc.wantErr)
				}
				if got := stdout.String(); got != "" {
					t.Fatalf("stdout = %q, want empty", got)
				}
				if len(runner.bootstrapped) != 0 {
					t.Fatalf("bootstrapped = %#v", runner.bootstrapped)
				}
				if _, err := app.loadManagedSpec("cleanup"); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("Load() error = %v, want not exist", err)
				}
			})
		}
	}
}

func TestApplyDaemonConfigInDaemonScope(t *testing.T) {
	app := newDaemonTestApp(t)
	var stdout bytes.Buffer
	app.stdout = &stdout

	configPath := filepath.Join(testHome(t), "summond.toml")
	data := strings.Join([]string{
		`target = "daemon"`,
		"[jobs.cleanup]",
		`command = "/bin/echo"`,
		`schedule = "daily"`,
	}, "\n")
	if err := os.WriteFile(configPath, []byte(data), 0o644); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}

	if err := app.run([]string{"apply", configPath}); err != nil {
		t.Fatalf("apply error = %v", err)
	}
	if got := stdout.String(); got != "- create: cleanup\napplied 1 job(s)\n" {
		t.Fatalf("stdout = %q", got)
	}
	spec, err := app.loadManagedSpec("cleanup")
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if spec.Target != job.TargetDaemon {
		t.Fatalf("Target = %q, want daemon", spec.Target)
	}
}

// Daemon state lives under /Library, which every local user can traverse, and
// holds job env values, commands, and output, so apply makes it owner-only.
// The state home here already exists with mode 0755, as an earlier version
// left it.
func TestApplyInDaemonScopeMakesStateOwnerOnly(t *testing.T) {
	app := newDaemonTestApp(t)
	home := app.store.Paths().Home
	if err := os.Chmod(home, 0o755); err != nil {
		t.Fatalf("Chmod() error = %v", err)
	}
	configPath := filepath.Join(testHome(t), "summond.toml")
	data := strings.Join([]string{
		`target = "daemon"`,
		"[jobs.cleanup]",
		`command = "/bin/echo"`,
		`schedule = "daily"`,
		`env = { TOKEN = "secret" }`,
	}, "\n")
	if err := os.WriteFile(configPath, []byte(data), 0o644); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}

	if err := app.run([]string{"apply", configPath}); err != nil {
		t.Fatalf("apply error = %v", err)
	}
	spec, err := app.loadManagedSpec("cleanup")
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	for path, want := range map[string]os.FileMode{
		home:                                0o700,
		app.store.JobsFilePath():            0o700,
		app.store.JobDirForSpec(spec):       0o700,
		app.store.MetadataPathForSpec(spec): 0o600,
		app.store.MetadataPathForSpec(spec) + ".lock": 0o600,
		spec.StdoutPath:         0o600,
		spec.StderrPath:         0o600,
		spec.PlistPath:          0o600,
		app.store.EnvFilePath(): 0o600,
		filepath.Dir(app.store.RuntimeBinaryPath()): 0o755,
	} {
		assertPerm(t, path, want)
	}
	info, err := os.Stat(app.store.RuntimeBinaryPath())
	if err != nil {
		t.Fatalf("Stat(runtime binary) error = %v", err)
	}
	if info.Mode().Perm()&0o100 == 0 {
		t.Fatalf("runtime binary mode = %o, want executable by owner", info.Mode().Perm())
	}
}

// Reloading a job stops it if it is running. A job that applies its own config
// therefore kills its own run, so apply must leave an unchanged, loaded job alone.
func TestApplyReloadsOnlyChangedJobs(t *testing.T) {
	app := newTestApp(t)
	app.stdout = &bytes.Buffer{}
	runner := app.runner.(*fakeRunner)
	configPath := filepath.Join(t.TempDir(), "summond.toml")
	apply := func(editedHour string) (steadyChecksum string) {
		t.Helper()
		data := strings.Join([]string{
			"[jobs.steady]",
			`command = "/bin/echo"`,
			`schedule = "login"`,
			"",
			"[jobs.edited]",
			`command = "/bin/echo"`,
			`schedule = "daily"`,
			"hour = " + editedHour,
			"minute = 45",
		}, "\n")
		if err := os.WriteFile(configPath, []byte(data), 0o644); err != nil {
			t.Fatalf("WriteFile() error = %v", err)
		}
		runner.bootedOut, runner.bootstrapped = nil, nil
		if err := app.run([]string{"apply", configPath}); err != nil {
			t.Fatalf("apply error = %v", err)
		}
		spec, err := app.loadManagedSpec("steady")
		if err != nil {
			t.Fatalf("loadManagedSpec() error = %v", err)
		}
		return spec.Checksum
	}

	before := apply("3")
	if after := apply("4"); after != before {
		t.Fatalf("steady checksum changed from %s to %s", before, after)
	}
	if got := strings.Join(runner.bootedOut, ","); got != "edited" {
		t.Errorf("bootedOut = %q, want only the changed job", got)
	}
	if got := strings.Join(runner.bootstrapped, ","); got != "edited" {
		t.Errorf("bootstrapped = %q, want only the changed job", got)
	}
}

func TestApplyLoadsUnchangedJobThatIsNotLoaded(t *testing.T) {
	app := newTestApp(t)
	var stdout bytes.Buffer
	app.stdout = &stdout
	runner := app.runner.(*fakeRunner)
	configPath := writeTestConfig(t, "[jobs.cleanup]", `command = "/bin/echo"`, `schedule = "login"`)
	if err := app.run([]string{"apply", configPath}); err != nil {
		t.Fatalf("first apply error = %v", err)
	}
	runner.bootedOut, runner.bootstrapped = nil, nil
	runner.printCalls = nil
	runner.printErr = map[string]error{"cleanup": errors.New("Could not find service")}
	stdout.Reset()

	if err := app.run([]string{"apply", configPath}); err != nil {
		t.Fatalf("second apply error = %v", err)
	}
	if got := strings.Join(runner.bootstrapped, ","); got != "cleanup" {
		t.Errorf("bootstrapped = %q, want cleanup", got)
	}
	if got := stdout.String(); got != "- load: cleanup\napplied 1 job(s)\n" {
		t.Errorf("stdout = %q", got)
	}
}

func TestApplyPrunePromptFailsAtEndOfInput(t *testing.T) {
	app := newTestApp(t)
	app.stdout = &bytes.Buffer{}
	configPath := writeTestConfig(t, "[jobs.cleanup]", `command = "/bin/echo"`, `schedule = "daily"`)
	if err := app.run([]string{"apply", configPath}); err != nil {
		t.Fatalf("apply error = %v", err)
	}
	if err := os.WriteFile(configPath, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	err := app.run([]string{"apply", configPath})
	if err == nil || !strings.Contains(err.Error(), "rerun with --prune") {
		t.Fatalf("apply error = %v, want a pointer to --prune", err)
	}
	if _, err := app.loadManagedSpec("cleanup"); err != nil {
		t.Fatalf("job was removed: %v", err)
	}
}

func TestApplyPrunesLastJobOfConfig(t *testing.T) {
	app := newTestApp(t)
	configPath := writeTestConfig(t, "[jobs.cleanup]", `command = "/bin/echo"`, `schedule = "daily"`)
	if err := app.run([]string{"apply", configPath}); err != nil {
		t.Fatalf("apply error = %v", err)
	}
	if err := app.run([]string{"add", "other", "--schedule", "daily", "--", "/bin/echo"}); err != nil {
		t.Fatalf("add error = %v", err)
	}
	if err := os.WriteFile(configPath, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := app.run([]string{"apply", "--prune", configPath}); err != nil {
		t.Fatalf("prune error = %v", err)
	}
	if _, err := app.loadManagedSpec("cleanup"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("cleanup error = %v, want not exist", err)
	}
	if _, err := app.loadManagedSpec("other"); err != nil {
		t.Fatalf("job outside the config was pruned: %v", err)
	}
}

func TestApplyDryRunMatchesApply(t *testing.T) {
	app := newTestApp(t)
	var stdout bytes.Buffer
	app.stdout = &stdout
	runner := app.runner.(*fakeRunner)
	configPath := filepath.Join(t.TempDir(), "summond.toml")
	job := func(name, minute string) string {
		return "[jobs." + name + "]\ncommand = \"/bin/echo\"\nschedule = \"hourly\"\nminute = " + minute + "\n"
	}
	write := func(jobs ...string) {
		t.Helper()
		if err := os.WriteFile(configPath, []byte(strings.Join(jobs, "")), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(job("edited", "1"), job("lost", "2"), job("same", "3"))
	if err := app.run([]string{"apply", configPath}); err != nil {
		t.Fatalf("apply error = %v", err)
	}
	write(job("edited", "9"), job("lost", "2"), job("same", "3"), job("new", "4"))
	runner.printErr = map[string]error{"lost": errors.New("Could not find service")}
	want := map[string]string{"edited": "update", "lost": "load", "same": "unchanged", "new": "create"}

	runner.printCalls = nil
	stdout.Reset()
	if err := app.run([]string{"apply", "--dry-run", configPath}); err != nil {
		t.Fatalf("dry-run error = %v", err)
	}
	for name, action := range want {
		if line := "- " + action + " agent job: " + name + " "; !strings.Contains(stdout.String(), line) {
			t.Errorf("dry run lacks %q: %s", line, stdout.String())
		}
	}
	runner.printCalls = nil
	stdout.Reset()
	if err := app.run([]string{"apply", configPath}); err != nil {
		t.Fatalf("apply error = %v", err)
	}
	for name, action := range want {
		if line := "- " + action + ": " + name + "\n"; !strings.Contains(stdout.String(), line) {
			t.Errorf("apply lacks %q: %s", line, stdout.String())
		}
	}
}
