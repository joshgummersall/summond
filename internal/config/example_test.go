package config

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestExampleLoadsAndCoversEveryKey(t *testing.T) {
	path := filepath.Join(t.TempDir(), "summond.toml")
	if err := os.WriteFile(path, []byte(Example), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path); err != nil {
		t.Fatalf("Load(Example) error = %v", err)
	}
	for _, typ := range []any{fileConfig{}, rawWindow{}, rawJob{}, rawRetry{}, rawWatch{}, rawUSB{}} {
		v := reflect.TypeOf(typ)
		for i := 0; i < v.NumField(); i++ {
			key := v.Field(i).Tag.Get("toml")
			if !strings.Contains(Example, key) {
				t.Errorf("Example does not mention %s key %q", v.Name(), key)
			}
		}
	}
}

func TestLoadReportsEveryBadJob(t *testing.T) {
	path := filepath.Join(t.TempDir(), "summond.toml")
	data := "[jobs.a]\ncommand=\"/bin/echo\"\nschedule=\"dayly\"\n[jobs.b]\nschedule=\"daily\"\n"
	if err := os.WriteFile(path, []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := Load(path)
	if err == nil {
		t.Fatal("Load() error = nil")
	}
	for _, want := range []string{"job a: invalid schedule kind \"dayly\" (must be one of login,", "job b: either command or shell_command is required"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q lacks %q", err, want)
		}
	}
}

func TestLoadResolvesGroupWithoutJobs(t *testing.T) {
	path := filepath.Join(t.TempDir(), "summond.toml")
	if err := os.WriteFile(path, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	file, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if file.Group != defaultGroup(path) {
		t.Fatalf("Group = %q, want %q", file.Group, defaultGroup(path))
	}
}
