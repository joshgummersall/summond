# summond

Schedule and manage macOS background jobs without writing a single plist.

`launchd` is powerful but painful to use directly. Summond wraps it with a CLI that handles plist generation, log management, and job lifecycle — so you can focus on what the job actually does.

## Install

```sh
brew install --cask joshgummersall/summond/summond
```

Or install from source (requires Go 1.24+):

```sh
go install github.com/joshgummersall/summond/cmd/summond@latest
```

Jobs run from a copy of summond in its state directory. After `brew install` or `brew upgrade`, the cask replaces that copy so jobs run the new version. If you have daemon jobs, this step asks for your password. If it can't run (for example, an unattended upgrade with no terminal), the next `summond apply` or `sudo summond apply` replaces the copy.

## Uninstall

Jobs run from a copy of summond in Application Support, so they keep running after `brew uninstall`. To remove every job, plist, log, and state directory:

```sh
brew uninstall --zap summond
```

Zap runs `summond uninstall` twice: once as you, for agent jobs, and once with `sudo`, for daemon jobs. It also removes the `newsyslog` config that summond v1 installed.

Or run `summond uninstall` (agents) and `sudo summond uninstall` (daemons) before `brew uninstall`. Each run removes one scope. Homebrew runs a cask's plain uninstall steps on every upgrade too, so only `--zap` removes jobs.

## How it works

Define jobs in a TOML file and apply them:

```toml
[jobs.cleanup]
command  = "/usr/local/bin/my-script"
schedule = "daily"
hour     = 3
minute   = 0

[jobs.cleanup.env]
MODE = "nightly"
```

```sh
summond apply
```

That's it. There is no separate setup step: Summond creates its state directory on first use, generates and loads the launchd plist, creates and rotates log files, and tracks execution history. When you delete a job from the config, `summond apply --prune` removes it cleanly.

`summond apply` reloads only the jobs whose definition changed, and prints `create`, `update`, `load`, or `unchanged` for each job. `summond apply --dry-run` prints the same without changing anything. `summond apply --help` lists every config key. An unchanged job that is running keeps running, so a job can safely apply the config that defines it. If that job's own definition changed, the reload still stops its run, and can stop `apply` before it loads the job again or reaches later jobs. Run `summond apply` from outside the job to finish.

To restart an unchanged login or boot job, use `summond restart <name>`; `apply` does not do it. Restart such a job after `summond env set` or a summond upgrade, because a running job keeps its old environment and its old copy of summond.

`command`, `args`, `working_dir`, `watch_paths`, and `env` values all support `$VAR`/`${VAR}` expansion, resolved against summond's own environment when you run `apply`. Referencing an unset variable is an error rather than silently resolving to an empty string. `shell_command` is not expanded at apply time: bash expands it when the job runs, with the job's `env` and summond's runtime variables such as `$SUMMOND_JOB_NAME` set:

```toml
[jobs.cleanup]
command     = "$HOME/bin/my-script"
working_dir = "$HOME/projects/foo"
```

## Or skip the config file entirely

```sh
# Run a binary on a schedule
summond add cleanup --schedule daily --hour 3 --minute 0 -- /usr/local/bin/my-script

# Run a shell snippet
summond add rotate-logs --schedule daily --hour 3 --minute 30 <<'EOF'
find /tmp -type f -mtime +7 -delete
EOF
```

## Schedules

`login`, `boot`, `hourly`, `daily`, `weekly`, `interval`, and `calendar` — with `--hour`, `--minute`, `--weekday`, and `--interval-minutes` flags to tune them. Omit the timing flags and summond deterministically seeds them from the job spec to spread load.

`daily` and `weekly` schedules also accept a `window`, which constrains the seeded hour to a named time-of-day range instead of the full day:

| Window      | Default hours |
| ----------- | ------------- |
| `morning`   | 05:00-11:59   |
| `afternoon` | 12:00-16:59   |
| `evening`   | 17:00-21:59   |

```toml
[jobs.report]
command  = "/usr/local/bin/weekly-report"
schedule = "weekly"
weekday  = 1
window   = "morning"
```

Override the default window bounds in `summond.toml`:

```toml
[windows]
morning = { start_hour = 6, end_hour = 10 }
```

## File watch trigger

Run a job when files change instead of on a schedule:

```toml
[jobs.on-config-change]
command = "/usr/local/bin/reload"
trigger = "on_change"

[jobs.on-config-change.watch]
paths            = ["./config.json"]
throttle_seconds = 2   # debounce delay; defaults to 2
```

The flat keys `watch_paths` and `throttle_interval_seconds` are also accepted for backwards compatibility.

The job receives a `SUMMOND_CHANGED_PATHS` environment variable — a colon-separated list of entries from `watch_paths` that changed since the last successful run. Note that these are the paths you listed in `watch_paths`, so a watched directory appears as the directory itself, not the individual file that changed within it. On the first execution (no prior baseline), all `watch_paths` are included.

```sh
# shell_command example
for path in ${SUMMOND_CHANGED_PATHS//:/ }; do
  reload "$path"
done
```

## USB attach trigger

Run a job whenever a specific USB device is plugged in — for example, reapplying a webcam setting that doesn't persist across unplug/replug:

```toml
[jobs.brio-zoom]
shell_command = "uvc-util -I 0 -s zoom-abs=150"
trigger       = "on_usb_attach"

[jobs.brio-zoom.usb]
vendor_id  = "0x046d"   # Logitech
product_id = "0x085e"   # Brio
```

`vendor_id` and `product_id` identify the device and are both required. They can be hex strings (`"0x046d"`), TOML hex integers (`0x046d`), or decimal (`1133`). Find them with `system_profiler SPUSBDataType`, `ioreg -p IOUSB -l`, or `uvc-util --list-devices`.

Under the hood this renders a launchd `LaunchEvents` > `com.apple.iokit.matching` subscription, so launchd itself watches for the device — no summond process stays resident. The trigger fires whenever the device enumerates, including behind a hub or dock. Two things to know:

- If the device is already attached when the job loads (e.g. after a reboot), the matching event fires once at load. For idempotent device-setup commands this is usually what you want.
- There is no `on_usb_detach`: launchd only delivers IOKit *matching* (arrival) events, not termination events, and watching for removal would require a resident daemon. To react to an unmounted volume, watch its mount point with the `on_change` trigger instead.

Like `on_change`, the trigger debounces via `throttle_interval_seconds` (default 2) in case the device enumerates more than once on attach.

## Interactive TUI

```sh
summond tui
```

Opens a two-pane terminal UI. The left pane lists all jobs; the right pane shows details for the selected job across three tabs:

- **State** — schedule, command, last run status, execution counts, and file paths
- **Plist** — the generated launchd plist XML
- **Logs** — last 500 lines of stdout and stderr

Keybindings:

| Key | Action |
|---|---|
| `↑` / `↓` or `j` / `k` | Navigate job list |
| `tab` / `shift+tab` | Cycle tabs forward / backward |
| scroll wheel | Scroll right pane |
| `X` | Run selected job immediately in the foreground |
| `r` | Force refresh |
| `q` / `ctrl+c` | Quit |

Shell commands and plist XML are syntax-highlighted if [`bat`](https://github.com/sharkdp/bat) is installed, with graceful fallback to plain text. Under `sudo`, the TUI shows plain text and does not run `bat`.

## Logs, status, and execution history

```sh
summond list                  # all jobs with last-run status, and whether launchd has them loaded
summond logs cleanup          # output from the last execution
summond logs cleanup --run 2  # output from the run before the last one
summond logs cleanup -f       # stream new output live
summond exec cleanup          # run immediately in the foreground
summond kill cleanup          # stop a running job and reconcile its state
summond restart cleanup       # restart through launchd (needed for unchanged login jobs)
summond restart --wait cleanup  # the same, then exit with the job's exit code
summond state cleanup         # job state and recent runs as JSON
```

`exec` runs the job directly, so it works even when launchd does not have the job loaded. To test what launchd does, use `restart --wait`.

## Scripts and agents

- `summond list --json` and `summond state <job>` print `key`, `loaded` (whether launchd has the job), and `status` (`never`, `running`, `interrupted`, `ok`, or `failed`).
- `list --json` hides the values of per-job `env`, and `summond env list --keys` prints only names. `state` and `plist` show the values of per-job `env`.
- Prompts fail with exit code 1 when stdin has no answer. Use `apply --prune` and `uninstall --yes`.
- `exec` and `restart --wait` exit with the job's exit code. `exec` exits 75 if it skipped the run because the job is already running. `restart --wait` exits 124 if the job does not finish before `--timeout`.

Stdout and stderr go to `stdout.log` and `stderr.log` in the job's directory under `jobs/` in the summond state directory. `summond cd <job>` takes you there.

summond rotates these logs itself. Before each run, a log larger than 5 MiB is copied to `stdout.log.1` or `stderr.log.1` (replacing the older copy) and then truncated. summond keeps one old copy per log. It truncates in place instead of renaming, so launchd keeps writing to the same file.

## Agents and daemons

`summond` manages LaunchAgents for the current user. `sudo summond` manages system-wide LaunchDaemons, with its own state and env file under `/Library/Application Support/summond`.

Each config file targets one scope. Set `target` at the top of the file, before any `[jobs]` table. It applies to every job in the file and defaults to `"agent"`:

```toml
target = "daemon"

[jobs.nightly-backup]
command  = "/usr/local/bin/backup"
schedule = "daily"
hour     = 2
```

Apply agent configs with `summond apply` and daemon configs with `sudo summond apply`. Applying a config for the other scope is an error, so a stray `sudo` never turns agent jobs into root daemons. Keep agent and daemon jobs in separate files; a `target` inside a job table is rejected. See `summond.toml` and `summond.daemon.toml` in this repo for examples.

Every command follows the same rule: `summond add`, `list`, `env`, `logs`, `uninstall`, and the rest act on agent jobs, and the same commands under `sudo` act on daemon jobs. For example, `sudo summond add backup --schedule boot -- /usr/local/bin/backup` adds a daemon job, and `sudo summond list` lists daemon jobs. No command switches scope or prompts for `sudo` on its own.

Under `sudo`, `apply` expands `$VAR` references (outside `shell_command`) against root's environment, so `$HOME` may not be your home directory. Use absolute paths in daemon configs.

Only root can read daemon state and logs. In daemon scope, summond makes the state directory, the `jobs` directory, and each job directory mode 0700, and `state.json`, lock files, logs (including the rotated `.1` copies), and the plists in `/Library/LaunchDaemons` mode 0600. `sudo summond apply` tightens files and directories that an earlier version left readable by everyone. Use `sudo summond logs` and `sudo summond state` to read them. Agent state keeps its modes; your home's `~/Library` already keeps other users out.

Put daemon secrets in the daemon env file with `sudo summond env set`, not in a per-job `env` in the config file. summond keeps its own copies of per-job `env` values root-only, but the config file is yours, and any process that runs as you can read it.

Daemon jobs run as root with a default `PATH` of `/usr/bin:/bin:/usr/sbin:/sbin`, which holds only directories that root owns. Homebrew directories such as `/opt/homebrew/bin` are not in it: your user can write to them, so any process that runs as you could plant a command there for a root job to run. Call commands in daemon jobs by absolute path (`/opt/homebrew/bin/jq`, not `jq`). To add a Homebrew directory anyway, do it on purpose with `sudo summond env set PATH=/opt/homebrew/bin:/usr/bin:/bin:/usr/sbin:/sbin`. `sudo summond apply` warns about each daemon `PATH` entry that is not owned by root, is writable by group or other, or is empty or relative.

The same risk applies to the files a daemon job runs. If a job's `command` is a script in your home directory or a tool in the Homebrew prefix, or its working directory is one you own, any process that runs as you can change that file or directory and get root at the job's next run, with no `sudo` prompt. This is the same risk as a root cron entry that runs a script you can edit. For daemon jobs, use root-owned scripts: copy the script to a directory that root owns, for example `sudo install -d -o root -g wheel -m 755 /Library/Scripts/summond` then `sudo install -o root -g wheel -m 755 backup.sh /Library/Scripts/summond/backup.sh`, and point `command` and `working_dir` at root-owned paths that group and other cannot write. `sudo summond apply` and `sudo summond add` (also with `--dry-run`) warn about each daemon job whose `command` is a bare name, or a file that is not owned by root or is writable by group or other, or sits in a directory with either property, and about a working directory with either property. The warnings do not stop the apply. summond does not inspect `shell_command` text.

See [ADR 1](docs/adr/0001-sudo-selects-daemon-scope.md) for the reasoning.

## Retry and backoff

Jobs that exit non-zero can be automatically retried with exponential backoff:

```toml
[jobs.flaky-api-sync]
command  = "/usr/local/bin/sync"
schedule = "hourly"

[jobs.flaky-api-sync.retry]
attempts         = 3   # retries after the initial attempt
delay_seconds    = 5   # wait before first retry (default 1)
max_delay_seconds = 60  # cap the doubling delay (0 = no cap)
```

Or via `summond add`:

```sh
summond add flaky-api-sync --schedule hourly \
  --retry-attempts 3 \
  --retry-delay-seconds 5 \
  --retry-max-delay-seconds 60 \
  -- /usr/local/bin/sync
```

Delay doubles between each retry (5 s → 10 s → 20 s … up to the cap). Only exit-code failures are retried; if the binary can't be launched at all, summond gives up immediately.

Each job receives a `SUMMOND_ATTEMPT` environment variable (0-indexed) so scripts can adapt their behavior on retries:

```sh
# shell_command example — skip expensive setup on retries
if [ "$SUMMOND_ATTEMPT" -eq 0 ]; then
  do-expensive-preflight
fi
do-the-actual-work
```

A run and its retries count as one run. `summond state` shows its number of `attempts`.

## Concurrency

By default, a job's next scheduled trigger is skipped while a previous run of that job is still in progress:

```toml
[jobs.long-running-sync]
command  = "/usr/local/bin/sync"
schedule = "interval"
interval_minutes = 5
```

If `sync` takes longer than 5 minutes, the overlapping trigger is skipped (logged to stderr) rather than starting a second instance. Set `concurrency = true` to allow overlapping runs instead:

```toml
[jobs.long-running-sync]
command     = "/usr/local/bin/sync"
schedule    = "interval"
interval_minutes = 5
concurrency = true
```

Or via `summond add --concurrency`.

## Shared environment

```sh
summond env set API_KEY                   # agent jobs: prompts for the value, echo off
sudo summond env set API_KEY              # daemon jobs: prompts for the value, echo off
pbpaste | summond env set API_KEY         # agent jobs: reads the value from stdin
pbpaste | sudo summond env set API_KEY    # daemon jobs: reads the value from stdin
summond env set LOG_LEVEL=debug           # not secret: value on the command line
```

Set secrets with `KEY` alone, not `KEY=VALUE`, so the value stays out of shell history and `ps`. On a terminal, summond prompts for the value and does not echo it. Otherwise it reads the value from stdin and removes one trailing newline (`\n` or `\r\n`). An empty value from stdin is an error; `KEY=` stores an empty value on purpose. Every value set is injected into each job of its scope when a run starts. A job that is already running, such as a login job, keeps the old values until you run `summond restart <name>`; `summond apply` does not restart it.

Each scope has its own env file, `env.json` in its state directory, written with mode 0600. summond passes it to each job through the process environment, never on the command line, so values do not show in `ps`. Per-job `[jobs.name.env]` values are merged on top, and summond's `SUMMOND_*` variables on top of both.

summond creates `env.json` on first use with a default `PATH`: `/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin` for agent jobs and `/usr/bin:/bin:/usr/sbin:/sbin` for daemon jobs. summond never rewrites an existing `env.json`, so a daemon `env.json` from an earlier version keeps its Homebrew directories until you change it; `sudo summond apply` warns about them. If neither `env.json` nor the job's own env sets `PATH`, the job gets its scope's default `PATH`.

A missing `env.json` is fine. If the file cannot be read or parsed, or has a key that does not match `[A-Za-z_][A-Za-z0-9_]*`, the run fails before the job starts and is recorded as failed.
