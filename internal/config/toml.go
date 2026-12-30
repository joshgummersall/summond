package config

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/BurntSushi/toml"

	"github.com/joshgummersall/summond/internal/job"
)

type fileConfig struct {
	Target  string               `toml:"target"`
	Group   string               `toml:"group"`
	Windows map[string]rawWindow `toml:"windows"`
	Jobs    map[string]rawJob    `toml:"jobs"`
}

type rawWindow struct {
	StartHour *int `toml:"start_hour"`
	EndHour   *int `toml:"end_hour"`
}

type rawRetry struct {
	Attempts        *int `toml:"attempts"`
	DelaySeconds    *int `toml:"delay_seconds"`
	MaxDelaySeconds *int `toml:"max_delay_seconds"`
}

type rawWatch struct {
	Paths           []string `toml:"paths"`
	ThrottleSeconds *int     `toml:"throttle_seconds"`
}

// rawUSB accepts vendor/product ids as TOML integers (including 0x hex
// literals) or as strings like "0x046d" copied from ioreg/system_profiler.
type rawUSB struct {
	VendorID  any `toml:"vendor_id"`
	ProductID any `toml:"product_id"`
}

type rawJob struct {
	Label                   string            `toml:"label"`
	Command                 string            `toml:"command"`
	Args                    []string          `toml:"args"`
	ShellCommand            string            `toml:"shell_command"`
	WorkingDir              string            `toml:"working_dir"`
	Environment             map[string]string `toml:"env"`
	Schedule                string            `toml:"schedule"`
	Trigger                 string            `toml:"trigger"`
	IntervalMinutes         *int              `toml:"interval_minutes"`
	Minute                  *int              `toml:"minute"`
	Hour                    *int              `toml:"hour"`
	Weekday                 *int              `toml:"weekday"`
	Day                     *int              `toml:"day"`
	Month                   *int              `toml:"month"`
	Window                  string            `toml:"window"`
	WatchPaths              []string          `toml:"watch_paths"`
	ThrottleIntervalSeconds *int              `toml:"throttle_interval_seconds"`
	Concurrency             bool              `toml:"concurrency"`
	AbandonProcessGroup     bool              `toml:"abandon_process_group"`
	Retry                   *rawRetry         `toml:"retry"`
	Watch                   *rawWatch         `toml:"watch"`
	USB                     *rawUSB           `toml:"usb"`
}

// File is a loaded config file. Target and Group apply to every job in the
// file, and are set even when the file has no jobs.
type File struct {
	Target job.Target
	Group  string
	Specs  []job.Spec
}

// LoadFile returns the jobs in the config file at path.
func LoadFile(path string) ([]job.Spec, error) {
	file, err := Load(path)
	if err != nil {
		return nil, err
	}
	return file.Specs, nil
}

// Load reads the config file at path. The top-level target, which defaults
// to agent, sets the target of every job in the file.
func Load(path string) (File, error) {
	absPath, err := filepath.Abs(path)
	if err != nil {
		return File{}, err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return File{}, err
	}

	var cfg fileConfig
	meta, err := toml.Decode(string(data), &cfg)
	if err != nil {
		return File{}, err
	}
	if undecoded := meta.Undecoded(); len(undecoded) > 0 {
		return File{}, unknownKeysError(undecoded)
	}

	target, err := parseTarget(cfg.Target)
	if err != nil {
		return File{}, err
	}

	windows, err := resolveWindows(cfg.Windows)
	if err != nil {
		return File{}, err
	}

	names := make([]string, 0, len(cfg.Jobs))
	for name := range cfg.Jobs {
		names = append(names, name)
	}
	sort.Strings(names)

	specs := make([]job.Spec, 0, len(names))
	baseDir := filepath.Dir(absPath)
	group := strings.TrimSpace(cfg.Group)
	if group == "" {
		group = defaultGroup(absPath)
	}
	var problems []error
	for _, name := range names {
		spec, err := cfg.Jobs[name].toSpec(name, group)
		if err != nil {
			problems = append(problems, fmt.Errorf("job %s: %w", name, err))
			continue
		}
		spec.Target = target
		if window, ok := windows[spec.Schedule.Window]; ok {
			spec.Schedule.WindowStartHour = window.start
			spec.Schedule.WindowEndHour = window.end
			spec.Schedule.WindowSet = true
		}
		if err := resolvePaths(&spec, baseDir); err != nil {
			problems = append(problems, fmt.Errorf("job %s: %w", spec.Name, err))
			continue
		}
		if err := spec.Normalize(); err != nil {
			problems = append(problems, fmt.Errorf("job %s: %w", spec.Name, err))
			continue
		}
		specs = append(specs, spec)
	}
	if err := errors.Join(problems...); err != nil {
		return File{}, err
	}
	return File{Target: target, Group: group, Specs: specs}, nil
}

func parseTarget(raw string) (job.Target, error) {
	switch target := job.Target(raw); target {
	case "", job.TargetAgent:
		return job.TargetAgent, nil
	case job.TargetDaemon:
		return target, nil
	default:
		return "", fmt.Errorf("invalid target %q (must be agent or daemon)", raw)
	}
}

// unknownKeysError lists keys the config does not define. A per-job target,
// which v1 configs used, gets a hint because target is now a file-level key.
func unknownKeysError(undecoded []toml.Key) error {
	keys := make([]string, 0, len(undecoded))
	jobTarget := false
	for _, key := range undecoded {
		keys = append(keys, key.String())
		if len(key) == 3 && key[0] == "jobs" && key[2] == "target" {
			jobTarget = true
		}
	}
	sort.Strings(keys)
	err := fmt.Errorf("unknown config key(s): %s", strings.Join(keys, ", "))
	if jobTarget {
		return fmt.Errorf("%w (target applies to the whole file: move it to the top, before any [jobs] table)", err)
	}
	return fmt.Errorf("%w (see 'summond apply --help' for the valid keys)", err)
}

var windowKinds = map[string]job.WindowKind{
	"morning":   job.WindowMorning,
	"afternoon": job.WindowAfternoon,
	"evening":   job.WindowEvening,
}

type windowBounds struct {
	start int
	end   int
}

func resolveWindows(raw map[string]rawWindow) (map[job.WindowKind]windowBounds, error) {
	resolved := make(map[job.WindowKind]windowBounds, len(raw))
	for name, w := range raw {
		kind, ok := windowKinds[name]
		if !ok {
			return nil, fmt.Errorf("unknown window %q (must be one of morning, afternoon, evening)", name)
		}
		if w.StartHour == nil || w.EndHour == nil {
			return nil, fmt.Errorf("window %q requires both start_hour and end_hour", name)
		}
		start, end := *w.StartHour, *w.EndHour
		if start < 0 || start > 23 {
			return nil, fmt.Errorf("window %q start_hour must be between 0 and 23, got %d", name, start)
		}
		if end < 0 || end > 23 {
			return nil, fmt.Errorf("window %q end_hour must be between 0 and 23, got %d", name, end)
		}
		if start > end {
			return nil, fmt.Errorf("window %q start_hour must be <= end_hour, got %d > %d", name, start, end)
		}
		resolved[kind] = windowBounds{start: start, end: end}
	}
	return resolved, nil
}

func (r rawJob) toSpec(name string, group string) (job.Spec, error) {
	spec := job.Spec{
		Name:         name,
		Group:        group,
		Label:        r.Label,
		Command:      r.Command,
		Args:         r.Args,
		ShellCommand: r.ShellCommand,
		WorkingDir:   r.WorkingDir,
		Environment:  r.Environment,
		Schedule: job.Schedule{
			Kind:   job.ScheduleKind(r.Schedule),
			Window: job.WindowKind(r.Window),
		},
		Trigger:    job.TriggerKind(r.Trigger),
		WatchPaths: r.WatchPaths,
	}
	spec.Concurrency = r.Concurrency
	spec.AbandonProcessGroup = r.AbandonProcessGroup
	if r.IntervalMinutes != nil {
		spec.Schedule.IntervalMinutes = *r.IntervalMinutes
		spec.Schedule.IntervalSet = true
	}
	if r.Minute != nil {
		spec.Schedule.Minute = *r.Minute
		spec.Schedule.MinuteSet = true
	}
	if r.Hour != nil {
		spec.Schedule.Hour = *r.Hour
		spec.Schedule.HourSet = true
	}
	if r.Weekday != nil {
		spec.Schedule.Weekday = *r.Weekday
		spec.Schedule.WeekdaySet = true
	}
	if r.Day != nil {
		spec.Schedule.Day = *r.Day
		spec.Schedule.DaySet = true
	}
	if r.Month != nil {
		spec.Schedule.Month = *r.Month
		spec.Schedule.MonthSet = true
	}
	if r.ThrottleIntervalSeconds != nil {
		spec.ThrottleIntervalSeconds = *r.ThrottleIntervalSeconds
	}
	if r.Retry != nil {
		if r.Retry.Attempts != nil {
			spec.RetryAttempts = *r.Retry.Attempts
		}
		if r.Retry.DelaySeconds != nil {
			spec.RetryDelaySeconds = *r.Retry.DelaySeconds
		}
		if r.Retry.MaxDelaySeconds != nil {
			spec.RetryMaxDelaySeconds = *r.Retry.MaxDelaySeconds
		}
	}
	if r.Watch != nil {
		if len(r.Watch.Paths) > 0 {
			spec.WatchPaths = r.Watch.Paths
		}
		if r.Watch.ThrottleSeconds != nil {
			spec.ThrottleIntervalSeconds = *r.Watch.ThrottleSeconds
		}
	}
	if r.USB != nil {
		var err error
		if spec.USBVendorID, err = parseUSBID("usb.vendor_id", r.USB.VendorID); err != nil {
			return job.Spec{}, err
		}
		if spec.USBProductID, err = parseUSBID("usb.product_id", r.USB.ProductID); err != nil {
			return job.Spec{}, err
		}
	}
	return spec, nil
}

// parseUSBID converts a [jobs.X.usb] id to an int. TOML integers (including
// 0x hex literals) pass through; strings are parsed as hex with an optional
// 0x prefix or as decimal, matching how ioreg/system_profiler print ids.
func parseUSBID(key string, value any) (int, error) {
	switch v := value.(type) {
	case nil:
		return 0, fmt.Errorf("%s is required", key)
	case int64:
		return int(v), nil
	case string:
		text := strings.TrimSpace(v)
		base := 10
		if rest, ok := strings.CutPrefix(strings.ToLower(text), "0x"); ok {
			text, base = rest, 16
		}
		id, err := strconv.ParseUint(text, base, 16)
		if err != nil {
			return 0, fmt.Errorf("%s: cannot parse %q as a USB id (use hex like \"0x046d\" or decimal)", key, v)
		}
		return int(id), nil
	default:
		return 0, fmt.Errorf("%s must be an integer or string, got %T", key, value)
	}
}

func defaultGroup(path string) string {
	sum := sha256.Sum256([]byte(path))
	return hex.EncodeToString(sum[:6])
}

// expandEnv expands $var/${var} references using the current process
// environment, returning an error if any referenced variable is unset so
// that typos don't silently resolve to an empty string.
func expandEnv(s string) (string, error) {
	var missing []string
	expanded := os.Expand(s, func(name string) string {
		value, ok := os.LookupEnv(name)
		if !ok {
			missing = append(missing, name)
		}
		return value
	})
	if len(missing) > 0 {
		sort.Strings(missing)
		return "", fmt.Errorf("unset environment variable(s) referenced: %s", strings.Join(missing, ", "))
	}
	return expanded, nil
}

func resolvePaths(spec *job.Spec, baseDir string) error {
	var err error
	if spec.WorkingDir, err = expandEnv(spec.WorkingDir); err != nil {
		return err
	}
	for i, path := range spec.WatchPaths {
		if spec.WatchPaths[i], err = expandEnv(path); err != nil {
			return err
		}
	}
	if spec.Command, err = expandEnv(spec.Command); err != nil {
		return err
	}
	// shell_command is not expanded here: bash expands it when the job runs,
	// with the job's env and summond's runtime variables (SUMMOND_*) set.
	for i, arg := range spec.Args {
		if spec.Args[i], err = expandEnv(arg); err != nil {
			return err
		}
	}
	for k, v := range spec.Environment {
		if spec.Environment[k], err = expandEnv(v); err != nil {
			return err
		}
	}

	if spec.WorkingDir == "" {
		spec.WorkingDir = filepath.Clean(baseDir)
	}
	for i, path := range spec.WatchPaths {
		if filepath.IsAbs(path) {
			spec.WatchPaths[i] = filepath.Clean(path)
			continue
		}
		spec.WatchPaths[i] = filepath.Clean(filepath.Join(baseDir, path))
	}
	return nil
}
