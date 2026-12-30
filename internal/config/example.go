package config

// Example is a config file that uses every key, for apply's help text. A test
// checks that it loads and that it covers every key.
const Example = `# Top-level keys go before the first table. All are optional.
target = "agent"        # agent (default) or daemon; applies to the whole file
group  = "my-jobs"      # default: a hash of this file's path

[windows]               # override the hours of morning, afternoon, evening
morning = { start_hour = 6, end_hour = 10 }

[jobs.backup]           # the job name
command     = "$HOME/bin/backup"  # command, args, working_dir, watch.paths, and
args        = ["--full"]          # env expand $VAR when apply runs
working_dir = "$HOME"   # default: this file's directory
schedule    = "weekly"  # login, boot, hourly, daily, weekly, interval, calendar
weekday     = 1         # 0-7, 0 and 7 = Sunday (weekly, calendar)
window      = "morning" # picks the hour if hour is not set (daily, weekly)
minute      = 30        # 0-59 (hourly, daily, weekly, calendar)
concurrency = false     # true allows overlapping runs
abandon_process_group = false  # true lets child processes outlive the job
label = "com.example.backup"   # launchd label; default: from group and name

[jobs.backup.env]       # this job's own environment
MODE = "nightly"

[jobs.backup.retry]
attempts = 3            # retries after the first attempt
delay_seconds = 5       # doubles after each retry; default 1
max_delay_seconds = 60  # 0 = no cap

[jobs.poll]
# shell_command replaces command and args. It runs in bash with set -euo
# pipefail, so an unset variable or a failed command stops the job.
shell_command = "curl -fsS https://example.com/health"
schedule = "interval"
interval_minutes = 10

[jobs.monthly]
shell_command = "echo report"
schedule = "calendar"   # leave out a field to match every value of it
month = 1
day = 1
hour = 9

[jobs.reload]           # trigger replaces schedule
shell_command = "echo \"changed: $SUMMOND_CHANGED_PATHS\""
trigger = "on_change"
[jobs.reload.watch]     # same as the flat keys watch_paths and
paths = ["./config.json"]  # throttle_interval_seconds
throttle_seconds = 2

[jobs.webcam]
shell_command = "echo attached"
trigger = "on_usb_attach"
[jobs.webcam.usb]
vendor_id = "0x046d"
product_id = "0x085e"
`
