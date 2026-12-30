package state

import (
	"errors"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"syscall"
	"testing"
	"time"

	"github.com/joshgummersall/summond/internal/job"
)

func TestDiscoverPathsUsesUserHomeForNonRoot(t *testing.T) {
	current, err := user.Current()
	if err != nil {
		t.Fatalf("Current() error = %v", err)
	}
	uid, err := strconv.Atoi(current.Uid)
	if err != nil {
		t.Fatalf("Atoi(%q) error = %v", current.Uid, err)
	}
	if uid == 0 {
		t.Skip("test needs a non-root user")
	}

	paths, err := DiscoverPaths(uid)
	if err != nil {
		t.Fatalf("DiscoverPaths() error = %v", err)
	}
	if paths.Home != filepath.Join(current.HomeDir, "Library", "Application Support", "summond") {
		t.Fatalf("Home = %q", paths.Home)
	}
	if paths.LaunchDir != filepath.Join(current.HomeDir, "Library", "LaunchAgents") {
		t.Fatalf("LaunchDir = %q", paths.LaunchDir)
	}
}

func TestDiscoverPathsUsesSystemPathsForRoot(t *testing.T) {
	t.Setenv("SUDO_USER", "someone")
	paths, err := DiscoverPaths(0)
	if err != nil {
		t.Fatalf("DiscoverPaths() error = %v", err)
	}
	if paths.Home != "/Library/Application Support/summond" {
		t.Fatalf("Home = %q", paths.Home)
	}
	if paths.LaunchDir != "/Library/LaunchDaemons" {
		t.Fatalf("LaunchDir = %q", paths.LaunchDir)
	}
}

func TestInstallCreatesManagedLogFiles(t *testing.T) {
	dir := t.TempDir()
	store := NewStore(Paths{
		Home:      filepath.Join(dir, "state"),
		LaunchDir: filepath.Join(dir, "LaunchAgents"),
	})

	spec, err := store.Install(job.Spec{
		Name:    "hello-world",
		Target:  job.TargetAgent,
		Command: "/bin/echo",
		Schedule: job.Schedule{
			Kind: job.ScheduleLogin,
		},
	})
	if err != nil {
		t.Fatalf("Install() error = %v", err)
	}

	for _, path := range []string{spec.StdoutPath, spec.StderrPath} {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatalf("Stat(%q) error = %v", path, err)
		}
		if info.Size() != 0 {
			t.Fatalf("log file %q size = %d, want 0", path, info.Size())
		}
	}
	if spec.Checksum == "" {
		t.Fatal("expected checksum")
	}
}

func TestInstallAlwaysUsesManagedLogPaths(t *testing.T) {
	dir := t.TempDir()
	store := NewStore(Paths{
		Home:      filepath.Join(dir, "state"),
		LaunchDir: filepath.Join(dir, "LaunchAgents"),
	})
	stdoutPath := filepath.Join(dir, "custom", "logs", "stdout.log")
	stderrPath := filepath.Join(dir, "custom", "logs", "stderr.log")

	spec, err := store.Install(job.Spec{
		Name:       "custom-logs",
		Target:     job.TargetAgent,
		Command:    "/bin/echo",
		StdoutPath: stdoutPath,
		StderrPath: stderrPath,
		Schedule: job.Schedule{
			Kind: job.ScheduleLogin,
		},
	})
	if err != nil {
		t.Fatalf("Install() error = %v", err)
	}

	if spec.StdoutPath == stdoutPath || spec.StderrPath == stderrPath {
		t.Fatalf("expected managed log paths, got stdout=%q stderr=%q", spec.StdoutPath, spec.StderrPath)
	}
	for _, path := range []string{spec.StdoutPath, spec.StderrPath} {
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("Stat(%q) error = %v", path, err)
		}
	}
}

func TestInstallPreservesRuntimeState(t *testing.T) {
	dir := t.TempDir()
	store := NewStore(Paths{
		Home:      filepath.Join(dir, "state"),
		LaunchDir: filepath.Join(dir, "LaunchAgents"),
	})

	spec, err := store.Install(job.Spec{
		Name:    "hello-world",
		Target:  job.TargetAgent,
		Command: "/bin/echo",
		Schedule: job.Schedule{
			Kind: job.ScheduleLogin,
		},
	})
	if err != nil {
		t.Fatalf("Install() error = %v", err)
	}

	started := time.Now().Add(-time.Minute).UTC()
	finished := time.Now().UTC()
	exitCode := 0
	if err := store.RecordExecutionStart(spec.Name, started); err != nil {
		t.Fatalf("RecordExecutionStart() error = %v", err)
	}
	if err := store.RecordExecutionFinish(spec.Name, job.ExecutionRecord{
		StartedAt:  started,
		FinishedAt: &finished,
		ExitCode:   &exitCode,
	}); err != nil {
		t.Fatalf("RecordExecutionFinish() error = %v", err)
	}

	reinstalled, err := store.Install(job.Spec{
		Name:    "hello-world",
		Target:  job.TargetAgent,
		Command: "/bin/echo",
		Args:    []string{"hello"},
		Schedule: job.Schedule{
			Kind: job.ScheduleLogin,
		},
	})
	if err != nil {
		t.Fatalf("Install() error = %v", err)
	}
	if reinstalled.RunCount != 1 || reinstalled.SuccessCount != 1 || reinstalled.FailureCount != 0 {
		t.Fatalf("unexpected runtime counters: %+v", reinstalled)
	}
	if len(reinstalled.RecentRuns) != 1 {
		t.Fatalf("RecentRuns len = %d", len(reinstalled.RecentRuns))
	}
}

func TestRecordExecutionUpdatesMetadata(t *testing.T) {
	dir := t.TempDir()
	store := NewStore(Paths{
		Home:      filepath.Join(dir, "state"),
		LaunchDir: filepath.Join(dir, "LaunchAgents"),
	})

	spec, err := store.Install(job.Spec{
		Name:    "hello-world",
		Target:  job.TargetAgent,
		Command: "/bin/echo",
		Schedule: job.Schedule{
			Kind: job.ScheduleLogin,
		},
	})
	if err != nil {
		t.Fatalf("Install() error = %v", err)
	}

	started := time.Now().Add(-time.Second).UTC()
	if err := store.RecordExecutionStart(spec.Name, started); err != nil {
		t.Fatalf("RecordExecutionStart() error = %v", err)
	}
	loaded, err := store.Load(spec.Name)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if loaded.LastStartedAt == nil || !loaded.LastStartedAt.Equal(started) {
		t.Fatalf("LastStartedAt = %v, want %v", loaded.LastStartedAt, started)
	}
	if loaded.LastFinishedAt != nil {
		t.Fatalf("LastFinishedAt = %v, want nil", loaded.LastFinishedAt)
	}

	finished := time.Now().UTC()
	exitCode := 125
	if err := store.RecordExecutionFinish(spec.Name, job.ExecutionRecord{
		StartedAt:  started,
		FinishedAt: &finished,
		ExitCode:   &exitCode,
		Error:      "exit status 125",
	}); err != nil {
		t.Fatalf("RecordExecutionFinish() error = %v", err)
	}
	loaded, err = store.Load(spec.Name)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if loaded.LastExitCode == nil || *loaded.LastExitCode != exitCode {
		t.Fatalf("LastExitCode = %v, want %d", loaded.LastExitCode, exitCode)
	}
	if loaded.RunCount != 1 || loaded.FailureCount != 1 || loaded.SuccessCount != 0 {
		t.Fatalf("unexpected counters: %+v", loaded)
	}
	if len(loaded.RecentRuns) != 1 || loaded.RecentRuns[0].Error != "exit status 125" {
		t.Fatalf("unexpected recent runs: %+v", loaded.RecentRuns)
	}
}

func TestDiscoverPathsMakesOnlyDaemonScopePrivate(t *testing.T) {
	paths, err := DiscoverPaths(0)
	if err != nil {
		t.Fatalf("DiscoverPaths(0) error = %v", err)
	}
	if !paths.Private {
		t.Fatal("daemon paths are not private")
	}
	if paths.DirMode() != 0o700 || paths.FileMode() != 0o600 {
		t.Fatalf("daemon modes = %o, %o, want 700, 600", paths.DirMode(), paths.FileMode())
	}
	if agent := (Paths{}); agent.DirMode() != 0o755 || agent.FileMode() != 0o644 {
		t.Fatalf("agent modes = %o, %o, want 755, 644", agent.DirMode(), agent.FileMode())
	}
}

// withUmask sets the process umask for the test, so created modes are
// predictable.
func withUmask(t *testing.T, mask int) {
	t.Helper()
	old := syscall.Umask(mask)
	t.Cleanup(func() { syscall.Umask(old) })
}

func installHello(t *testing.T, store *Store) job.Spec {
	t.Helper()
	spec, err := store.Install(job.Spec{
		Name:        "hello-world",
		Target:      job.TargetDaemon,
		Command:     "/bin/echo",
		Environment: map[string]string{"TOKEN": "secret"},
		Schedule:    job.Schedule{Kind: job.ScheduleBoot},
	})
	if err != nil {
		t.Fatalf("Install() error = %v", err)
	}
	return spec
}

// stateModes lists every path summond keeps for spec, with the mode that the
// scope's dirMode and fileMode call for.
func stateModes(store *Store, spec job.Spec, dirMode, fileMode os.FileMode) map[string]os.FileMode {
	return map[string]os.FileMode{
		store.Paths().Home:                        dirMode,
		store.JobsFilePath():                      dirMode,
		store.JobDirForSpec(spec):                 dirMode,
		store.MetadataPathForSpec(spec):           fileMode,
		store.MetadataPathForSpec(spec) + ".lock": fileMode,
		spec.StdoutPath:                           fileMode,
		spec.StderrPath:                           fileMode,
		spec.PlistPath:                            fileMode,
		filepath.Dir(store.RuntimeBinaryPath()):   0o755,
	}
}

func assertModes(t *testing.T, want map[string]os.FileMode) {
	t.Helper()
	for path, mode := range want {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatalf("Stat(%q) error = %v", path, err)
		}
		if got := info.Mode().Perm(); got != mode {
			t.Errorf("mode of %s = %o, want %o", path, got, mode)
		}
	}
}

func TestInstallCreatesOwnerOnlyStateInDaemonScope(t *testing.T) {
	withUmask(t, 0o022)
	dir := t.TempDir()
	store := NewStore(Paths{
		Home:      filepath.Join(dir, "state"),
		LaunchDir: filepath.Join(dir, "LaunchDaemons"),
		Private:   true,
	})
	spec := installHello(t, store)
	assertModes(t, stateModes(store, spec, 0o700, 0o600))
}

func TestInstallKeepsAgentScopeModes(t *testing.T) {
	withUmask(t, 0o022)
	dir := t.TempDir()
	store := NewStore(Paths{
		Home:      filepath.Join(dir, "state"),
		LaunchDir: filepath.Join(dir, "LaunchAgents"),
	})
	spec := installHello(t, store)
	assertModes(t, stateModes(store, spec, 0o755, 0o644))
}

func TestInstallTightensExistingStateInDaemonScope(t *testing.T) {
	withUmask(t, 0o022)
	dir := t.TempDir()
	paths := Paths{
		Home:      filepath.Join(dir, "state"),
		LaunchDir: filepath.Join(dir, "LaunchDaemons"),
	}
	// State that an earlier summond left readable by every user.
	old := NewStore(paths)
	spec := installHello(t, old)
	extra := []string{
		spec.StdoutPath + ".1",
		spec.StderrPath + ".1",
		filepath.Join(old.JobDirForSpec(spec), "exec.lock"),
	}
	for _, path := range extra {
		if err := os.WriteFile(path, []byte("x\n"), 0o644); err != nil {
			t.Fatalf("WriteFile() error = %v", err)
		}
	}
	want := stateModes(old, spec, 0o755, 0o644)
	for _, path := range extra {
		want[path] = 0o644
	}
	assertModes(t, want)

	paths.Private = true
	store := NewStore(paths)
	spec = installHello(t, store)
	want = stateModes(store, spec, 0o700, 0o600)
	for _, path := range extra {
		want[path] = 0o600
	}
	assertModes(t, want)
}

func TestTryLockExecutionCreatesOwnerOnlyLockInDaemonScope(t *testing.T) {
	withUmask(t, 0o022)
	dir := t.TempDir()
	store := NewStore(Paths{
		Home:      filepath.Join(dir, "state"),
		LaunchDir: filepath.Join(dir, "LaunchDaemons"),
		Private:   true,
	})
	spec := installHello(t, store)
	unlock, acquired, err := store.TryLockExecution(spec.ManagedKey())
	if err != nil || !acquired {
		t.Fatalf("TryLockExecution() = %v, %v", acquired, err)
	}
	unlock()
	assertModes(t, map[string]os.FileMode{filepath.Join(store.JobDirForSpec(spec), "exec.lock"): 0o600})
}

func TestPrepareRuntimeBinaryUsesFixedMode(t *testing.T) {
	withUmask(t, 0)
	for _, sourceMode := range []os.FileMode{0o775, 0o777, 0o700, 0o644} {
		dir := t.TempDir()
		source := filepath.Join(dir, "source")
		if err := os.WriteFile(source, []byte("binary"), sourceMode); err != nil {
			t.Fatalf("WriteFile() error = %v", err)
		}
		if err := os.Chmod(source, sourceMode); err != nil {
			t.Fatalf("Chmod() error = %v", err)
		}
		store := NewStore(Paths{Home: filepath.Join(dir, "state"), Private: true})
		path, err := store.PrepareRuntimeBinary(source)
		if err != nil {
			t.Fatalf("PrepareRuntimeBinary() error = %v", err)
		}
		assertModes(t, map[string]os.FileMode{path: 0o755})
	}
}

func TestPrepareRuntimeBinaryTightensItsDirectories(t *testing.T) {
	for _, tc := range []struct {
		name    string
		private bool
		home    os.FileMode
	}{
		{"daemon", true, 0o700},
		{"agent", false, 0o755},
	} {
		t.Run(tc.name, func(t *testing.T) {
			withUmask(t, 0)
			dir := t.TempDir()
			source := filepath.Join(dir, "source")
			if err := os.WriteFile(source, []byte("binary"), 0o755); err != nil {
				t.Fatalf("WriteFile() error = %v", err)
			}
			store := NewStore(Paths{Home: filepath.Join(dir, "state"), Private: tc.private})
			bin := filepath.Dir(store.RuntimeBinaryPath())
			// Directories that an earlier run left writable by every user.
			if err := os.MkdirAll(bin, 0o777); err != nil {
				t.Fatalf("MkdirAll() error = %v", err)
			}
			if _, err := store.PrepareRuntimeBinary(source); err != nil {
				t.Fatalf("PrepareRuntimeBinary() error = %v", err)
			}
			assertModes(t, map[string]os.FileMode{
				store.Paths().Home: tc.home,
				bin:                0o755,
			})
		})
	}
}

func TestStoreLooksUpJobsByExactManagedKey(t *testing.T) {
	dir := t.TempDir()
	store := NewStore(Paths{
		Home:      filepath.Join(dir, "state"),
		LaunchDir: filepath.Join(dir, "LaunchAgents"),
	})
	spec, err := store.Install(job.Spec{
		Group:    "G",
		Name:     "backup",
		Target:   job.TargetAgent,
		Command:  "/bin/echo",
		Schedule: job.Schedule{Kind: job.ScheduleLogin},
	})
	if err != nil {
		t.Fatalf("Install() error = %v", err)
	}

	if _, err := store.Load("G.backup"); err != nil {
		t.Fatalf("Load(G.backup) error = %v", err)
	}
	if _, err := store.Load("backup"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("Load(backup) error = %v, want not exist", err)
	}
	if err := store.RecordExecutionStart("backup", time.Now()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("RecordExecutionStart(backup) error = %v, want not exist", err)
	}
	if _, _, err := store.TryLockExecution("backup"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("TryLockExecution(backup) error = %v, want not exist", err)
	}
	if _, err := store.Remove("backup"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("Remove(backup) error = %v, want not exist", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "state", "jobs", "backup")); !os.IsNotExist(err) {
		t.Fatalf("lookup by bare name created a job directory, stat err = %v", err)
	}
	if _, err := os.Stat(store.MetadataPathForSpec(spec)); err != nil {
		t.Fatalf("G.backup metadata missing after bare-name calls: %v", err)
	}
}

// restart and kill record the run they stop, and the stopped process records
// it too, in either order.
func TestRecordExecutionFinishMergesRecordsOfOneRun(t *testing.T) {
	started := time.Now().Add(-time.Minute)
	finished := time.Now()
	record := func(code int, message string) job.ExecutionRecord {
		return job.ExecutionRecord{StartedAt: started, FinishedAt: &finished, ExitCode: &code, Error: message}
	}
	killed := job.ExecutionRecord{StartedAt: started, FinishedAt: &finished, Error: KilledError}
	tests := []struct {
		name      string
		records   []job.ExecutionRecord
		code      int
		message   string
		successes int
	}{
		{"killed first", []job.ExecutionRecord{killed, record(143, "signal: terminated")}, 143, KilledError, 0},
		{"killed last", []job.ExecutionRecord{record(143, "signal: terminated"), killed}, 143, KilledError, 0},
		{"clean exit after kill", []job.ExecutionRecord{killed, record(0, "")}, 0, "", 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			store := NewStore(Paths{Home: filepath.Join(dir, "state"), LaunchDir: filepath.Join(dir, "agents")})
			spec := installHello(t, store)
			key := spec.ManagedKey()
			if err := store.RecordExecutionStart(key, started); err != nil {
				t.Fatal(err)
			}
			for _, r := range tt.records {
				if err := store.RecordExecutionFinish(key, r); err != nil {
					t.Fatal(err)
				}
			}
			got, err := store.Load(key)
			if err != nil {
				t.Fatal(err)
			}
			if got.RunCount != 1 || got.SuccessCount != tt.successes || got.FailureCount != 1-tt.successes || len(got.RecentRuns) != 1 {
				t.Errorf("counts = %d/%d/%d, runs = %+v", got.RunCount, got.SuccessCount, got.FailureCount, got.RecentRuns)
			}
			if got.LastExitCode == nil || *got.LastExitCode != tt.code || got.LastError != tt.message {
				t.Errorf("last = %v %q, want %d %q", got.LastExitCode, got.LastError, tt.code, tt.message)
			}
		})
	}
}

func TestRecordExecutionFinishKeepsNewerRunAsLast(t *testing.T) {
	dir := t.TempDir()
	store := NewStore(Paths{Home: filepath.Join(dir, "state"), LaunchDir: filepath.Join(dir, "agents")})
	key := installHello(t, store).ManagedKey()
	older, newer := time.Now().Add(-time.Minute), time.Now()
	for _, started := range []time.Time{older, newer} {
		if err := store.RecordExecutionStart(key, started); err != nil {
			t.Fatal(err)
		}
	}
	code := 0
	if err := store.RecordExecutionFinish(key, job.ExecutionRecord{StartedAt: older, FinishedAt: &newer, ExitCode: &code}); err != nil {
		t.Fatal(err)
	}
	got, err := store.Load(key)
	if err != nil {
		t.Fatal(err)
	}
	if !got.LastStartedAt.Equal(newer) || got.LastFinishedAt != nil || got.RunCount != 1 {
		t.Fatalf("last started %v finished %v, count %d", got.LastStartedAt, got.LastFinishedAt, got.RunCount)
	}
}
