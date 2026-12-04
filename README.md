# logs

Central rsyslog setup that collects logs from services over the network and
stores them one file per service.

## Install (on the log host)

Deployed with Ansible:

```sh
cd ansible
cp inventory.example.ini inventory.ini   # set your log host
cp group_vars/log_servers.example.yml group_vars/log_servers.yml   # list your services
ansible-playbook -i inventory.ini playbook.yml
```

The playbook installs rsyslog and logrotate, creates `/var/log/services`,
installs `/etc/rsyslog.d/10-services.conf` and `/etc/logrotate.d/services`,
checks the full rsyslog config with `rsyslogd -N1`, and restarts rsyslog only
if the config changed. It only loads `imudp`/`imtcp` if `/etc/rsyslog.conf`
doesn't already load them.

Settings (set in `group_vars/log_servers.yml`, or override with `-e`):

| Variable | Default | Purpose |
| --- | --- | --- |
| `syslog_port` | `514` | UDP and TCP listen port |
| `syslog_listen_address` | `""` (all) | Listen on one interface only |
| `services_log_dir` | `/var/log/services` | Where per-service files go |
| `services_log_retention_days` | `14` | Days of rotated logs to keep |
| `allowed_services` | none (required) | Services whose logs are accepted |

Only services listed in `allowed_services` are accepted; messages from any
other service, or with no tag, are dropped. The play fails if the list is
missing or empty. Set it in `group_vars/log_servers.yml`, which git ignores, so your
service list stays out of the repo. Start from
[`group_vars/log_servers.example.yml`](ansible/group_vars/log_servers.example.yml).

Services must be able to reach the port. Syslog has no authentication, so
restrict it to your network with a firewall rule or `syslog_listen_address`.

## Sending logs

The file name comes from the syslog tag (APP-NAME), so give each service a
distinct tag and add it to `allowed_services`. To test from any machine:

```sh
logger -n LOGHOST -P 514 -T -t api "hello from api"
```

From Go:

```go
w, err := syslog.Dial("tcp", "LOGHOST:514", syslog.LOG_INFO|syslog.LOG_DAEMON, "api")
log.SetOutput(w)
```

For a service on a machine that already runs rsyslog (for example, a
systemd service logging to stdout), forward its logs from that machine
instead of changing the service's code. See
[`examples/rsyslog-forward-api.conf`](examples/rsyslog-forward-api.conf).
It buffers to disk while the log host is unreachable.

## Viewing logs

```sh
ls /var/log/services/                # one file per service
tail -f /var/log/services/api.log    # follow one service
less /var/log/services/api.log       # browse
zcat /var/log/services/api.log.*.gz  # rotated history
```

Messages from services not in `allowed_services`, or without a tag, are
dropped.

## Processing errors

`cmd/errorscan` finds every error-level entry written since it last ran
and passes each one to a handler. It understands two text formats, and
compares levels case-insensitively:

- `log/slog` `TextHandler`: `level=ERROR`, plus `ERROR+n` above it
- logrus `TextFormatter`: `level=error`, plus `fatal` and `panic` above it

 The handler in `cmd/errorscan/handler.go` is a placeholder that
writes `[service] line` to stdout. Replace it with the real processing.

```sh
GOOS=linux GOARCH=amd64 go build -o errorscan ./cmd/errorscan
scp errorscan LOGHOST:/tmp/ && ssh LOGHOST sudo install /tmp/errorscan /usr/local/bin/
ssh LOGHOST sudo errorscan -init   # once: skip entries already in the logs
```

Then install [`examples/cron.d-errorscan`](examples/cron.d-errorscan) as
`/etc/cron.d/errorscan`.

**How it avoids repeats:** `/var/lib/errorscan/state.json` records each log
file's inode and the byte offset read up to, and each run starts from there.
When logrotate replaces a file, the inode changes. errorscan then finishes
reading the rotated `api.log.1` (left uncompressed by `delaycompress`) from
the saved offset before reading the new file from the start. A line still
being written (no trailing newline) is left for the next run. A lock file
stops overlapping runs.

**If the handler fails:** errorscan saves its place just before the failed
entry and exits non-zero. The next run starts with that entry, so the
handler sees every entry at least once. A crash after the handler succeeds
but before the state is saved can make it see an entry twice.

Flags: `-dir` (default `/var/log/services`), `-state` (default
`/var/lib/errorscan/state.json`), `-init`.
