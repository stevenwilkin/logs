# logs

Central rsyslog setup that collects logs from services over the network and
stores them one file per service.

## Install (on the log host)

Deployed with Ansible:

```sh
cd ansible
cp inventory.example.ini inventory.ini   # set your log host
ansible-playbook -i inventory.ini playbook.yml
```

The playbook installs rsyslog and logrotate, creates `/var/log/services`,
installs `/etc/rsyslog.d/10-services.conf` and `/etc/logrotate.d/services`,
checks the full rsyslog config with `rsyslogd -N1`, and restarts rsyslog only
if the config changed. It only loads `imudp`/`imtcp` if `/etc/rsyslog.conf`
doesn't already load them.

Settings (override with `-e`, or in `group_vars/log_servers.yml`):

| Variable | Default | Purpose |
| --- | --- | --- |
| `syslog_port` | `514` | UDP and TCP listen port |
| `syslog_listen_address` | `""` (all) | Listen on one interface only |
| `services_log_dir` | `/var/log/services` | Where per-service files go |
| `services_log_retention_days` | `14` | Days of rotated logs to keep |

Services must be able to reach the port. Syslog has no authentication, so
restrict it to your network with a firewall rule or `syslog_listen_address`.

## Sending logs

The file name comes from the syslog tag (APP-NAME), so give each service a
distinct tag. To test from any machine:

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

Messages without a tag go to `/var/log/services/unknown.log`.
