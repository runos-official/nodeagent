# Maintenance

Regular maintenance ensures your RunOS Node Agent runs smoothly and efficiently.

## Routine Maintenance Tasks

### Daily Tasks

**Monitor agent status:**
```bash
# Check if agent is running
sudo systemctl status runos

# Quick log check for errors
sudo journalctl -u runos --since today -p err
```

### Weekly Tasks

**Review logs:**
```bash
# Check for warning messages
sudo journalctl -u runos --since "7 days ago" -p warn

# Look for connection issues
sudo grep -i "connect\|error" /var/log/runos.log | tail -50

# Check log disk usage
du -sh /var/log/runos.log*
```

**Verify VPN connectivity:**
```bash
# Check peer count
sudo wg show wg0 | grep peer

# Test connectivity to other nodes
# (Get peer IPs from: sudo wg show wg0 endpoints)
ping -c 3 <peer-wg0-ip>
```

### Monthly Tasks

**Certificate expiration check:**
```bash
# Check certificate validity
openssl x509 -in /etc/runos/mtls.crt -noout -dates

# Should show dates like:
# notBefore=Jan 1 00:00:00 2025 GMT
# notAfter=Jan 1 00:00:00 2026 GMT

# Alert if expiring within 30 days
```

**Disk space cleanup:**
```bash
# Check disk usage
df -h /var/log

# Review old log files
ls -lh /var/log/runos.log*

# Remove old compressed logs if needed (optional)
sudo find /var/log -name "runos.log.*.gz" -mtime +60 -delete
```

**System updates:**
```bash
# Update system packages (example for Ubuntu/Debian)
sudo apt update
sudo apt upgrade -y

# Reboot if kernel was updated
sudo reboot
```

## Log Management

### Log Rotation Configuration

The agent uses logrotate to manage log files automatically.

**View current configuration:**
```bash
cat /etc/logrotate.d/runos
```

**Default settings:**
- Rotate daily
- Keep 7 days of logs
- Compress old logs
- Don't rotate empty logs

### Manual Log Rotation

Force immediate log rotation:
```bash
sudo logrotate -f /etc/logrotate.d/runos
```

### Checking Log Disk Usage

```bash
# Total log directory size
du -sh /var/log/runos.log*

# List individual log files
ls -lh /var/log/runos.log*

# Check disk space
df -h /var/log
```

### Cleaning Old Logs

**Automatic cleanup** (configured in logrotate):
```bash
# Edit rotation configuration
sudo nano /etc/logrotate.d/runos

# Change rotation period
rotate 30  # Keep 30 days instead of 7
```

**Manual cleanup:**
```bash
# Remove compressed logs older than 60 days
sudo find /var/log -name "runos.log.*.gz" -mtime +60 -delete

# Be careful with manual deletion - verify first
sudo find /var/log -name "runos.log.*.gz" -mtime +60 -ls
```

**Emergency cleanup** (when disk is full):
```bash
# Check what's using space
sudo du -sh /var/log/*

# Compress current log (if very large)
sudo gzip /var/log/runos.log

# Remove old archives
sudo rm /var/log/runos.log.*.gz

# Restart agent to create fresh log
sudo systemctl restart runos
```

## Updates

### Checking for Updates

Check the current agent version:
```bash
runos version
```

Check for new releases:
- Visit RunOS console for update notifications
- Subscribe to RunOS release announcements
- Check RunOS status page

### Updating the Agent

Updates are applied with the built-in `runos update` command. The agent ships as
attested binaries on GitHub Releases (github.com/runos-official/nodeagent); the
updater downloads the binary for the requested version, verifies its sha256, swaps
`/usr/local/bin/runos`, and restarts `runos.service`. There is no manual download
step.

**Update to the advertised version**
```bash
sudo runos update
```

**Pin to an exact version**
```bash
sudo runos update --version vX.Y.Z
```

The updater prints the previous and new versions on completion. If you are already
on the requested version it reports "No Update Available" and makes no changes.

The updater never moves the agent down by itself. An advertised version older than
the running one keeps the running binary. An explicit older version needs
`--allow-downgrade`, and the agent logs the downgrade. A release below the agent's
built-in minimum version is always refused.

**Verify operation after updating**
```bash
# Confirm the new version
runos version

# Confirm the service is running
sudo systemctl status runos

# Check logs for errors
sudo journalctl -u runos -n 50

# Verify connectivity
runos status
```

### Rolling Back Updates

If a version has issues, pin back to the previous known-good version:

```bash
sudo runos update --version vX.Y.Z
```

Substitute the exact tag of the version you want to return to (for example the
version reported by `runos version` before the upgrade).

## Backup and Recovery

### What to Backup

**Critical files:**
- `/etc/runos/config.yaml` - Configuration
- `/etc/runos/mtls.crt` - Client certificate
- `/etc/runos/mtls.key` - Private key
- `/etc/runos/ca.crt` - CA certificate

**Optional:**
- `/var/log/runos.log` - Recent logs (for troubleshooting)

### Files the Agent Reads for the Patch Facts Report

The patch facts report includes the result of the last automatic security
install. The agent reads it from the log of the `unattended-upgrade` program,
`/var/log/unattended-upgrades/unattended-upgrades.log`. When that file is
missing or holds no finished run, the agent reads the newest rotated file,
`unattended-upgrades.log.1.gz`. The agent never writes either file. It
recognises the English messages of the program only. When the newest lines of
the log are in another language, the report says that the result is unknown
rather than show an older run.

`runos install` writes one small state file before it changes the node:
`/var/lib/runos/automatic-updates-before-install.json`. The file keeps the
state of the automatic update units as the install found them. The first
install writes the file, and later installs leave it as it is. `runos
uninstall` keeps the file. Do not edit or delete it: the patch facts report
reads it.

While a reboot is pending, the agent keeps its onset in
`/run/runos/reboot-required-onset.json`. The agent writes and removes this
file. It reads the boot id from `/proc/sys/kernel/random/boot_id`.

### The Onset of a Pending Reboot

The patch facts report holds `rebootRequiredSince`, the time since when a node
waits for a reboot. Ubuntu writes `/var/run/reboot-required` again on each
later update that needs a reboot. The modification time of the flag is then the
time of the last such update, not of the first one.

The agent therefore keeps the earliest onset that it saw in the current boot:

- The report holds the earlier of the stored onset and the flag time.
- A restart or an update of the agent keeps the stored onset.
- A read that finds no flag removes the stored onset.
- A boot starts a new interval. The boot clears `/run`. The state file also
  holds the boot id, and the agent discards an onset from another boot.
- The agent does not compare the onset with the boot time. A flag with a time
  before the boot keeps that time as its onset until the next boot.

The state file holds one JSON document, with mode 0644:

```json
{"schema":1,"onset":"2026-01-02T03:04:05.123456789Z","bootId":"<kernel boot id>"}
```

**Limits.**

- An onset that a later update replaced before the first read by an agent with
  this rule is lost. This covers a node that already waits for a reboot when
  the agent is updated to this rule, and a node whose agent was not running.
- A flag that is removed and created again between two reads keeps the old
  onset.
- A clock correction discards nothing. An onset that the node recorded before
  the correction stays as it was written.

**When the stored onset cannot be used.** The report then still says that a
reboot is required, and `rebootRequiredSince` is the flag time. The agent writes
a warning to its log, once for each different failure text. It adds no entry to
`fieldErrors`.

| Failure | What the agent does with the file |
|---|---|
| The content is damaged | Replaces it |
| The file cannot be read | Leaves it |
| The file cannot be written | Tries again at the next report |
| The file path is a symbolic link or not a regular file | Leaves it and writes nothing |
| The folder is a symbolic link, belongs to another user, or is writable by another user | Reads, writes and removes nothing |
| The boot id cannot be read | Leaves it. The stored onset returns when the boot id can be read again and is the same |

While a failure lasts, a later write of the flag can therefore move the
reported onset forward. It moves back when the failure ends only when the state
file still holds the earlier onset. A state file that the agent cannot remove
stays. The agent remembers that it is out of date and gives a new flag its own
time. An agent that restarts before it could replace the file forgets this, and
a new flag in the same boot then gets the old onset.

### Automatic Security Updates

RunOS masks the five automatic package units at node install:
`apt-daily.timer`, `apt-daily.service`, `apt-daily-upgrade.timer`,
`apt-daily-upgrade.service` and `unattended-upgrades.service`. When RunOS turns
automatic security updates on for a node, the agent writes three files. RunOS
owns these files, and only the agent writes them:

| File | What it does |
|---|---|
| `/etc/apt/apt.conf.d/52runos-unattended-upgrades` | Clears the stock origin lists, then allows the Ubuntu security origin and the two Ubuntu Pro (ESM) security origins only. Sets no automatic reboot and no mail. Excludes every package that RunOS pins: the held packages of the agent, plus kubelet, kubeadm, kubectl, runc and etcd-client. On a node with a GPU, or where the GPU probe cannot decide, it also excludes the kernel and GPU driver packages. |
| `/etc/apt/apt.conf.d/21runos-auto-upgrades` | Sets `APT::Periodic::Update-Package-Lists` and `APT::Periodic::Unattended-Upgrade` to `1`. |
| `/etc/needrestart/conf.d/50-runos.conf` | Stops needrestart from restarting kubelet, containerd, haproxy, dnsmasq, the WireGuard unit and the agent after a library update. Every other service keeps the stock needrestart behaviour. The restart policy and its measurement are in [measurements/needrestart-unattended-upgrades.md](measurements/needrestart-unattended-upgrades.md). |

Each file starts with an ownership line,
`<comment> runos-managed automatic-security-updates format=1 sha256=<digest>`.
The apt policy file also keeps two declaration lines:
`// runos-policy kernel-packages-excluded=<true|false>` and
`// runos-policy kernel-exclusion-forced=<true|false>`. Do not edit the files:
the patch facts report reads an edited file as `unknown`, and the next "on"
replaces it.

**On.** The agent stops the two timers and masks the five units. It writes the
three files, each through a temporary file and a rename. It reads the merged
apt configuration with `apt-config dump` and checks every setting above. It
reads each list the way unattended-upgrade reads it: every child of
`Allowed-Origins`, `Origins-Pattern` and `Package-Blacklist`, also a named
child such as `Unattended-Upgrade::Allowed-Origins::extra "..."`, is an
entry. A value on an origin key itself also fails the check. A
later apt file of the node owner can override a RunOS setting; the agent then
refuses with `effective_config_mismatch` and names the setting. Only then does
the agent unmask the five units and enable the two timers. It reads the node
back and expects the state `runos_managed`.

**Off.** The agent stops the two timers and masks the five units first. It
removes the RunOS files only after it has read back that all five units are
masked.

**During a node install.** The agent refuses "on" while the node install is
not complete. An "on" in the middle of an install would unmask the units, and
an automatic run would then take the package lock from the install. The agent
knows these facts about the node:

| Fact | How the agent knows it | It ends when |
|---|---|---|
| An install process runs now | `runos install`, `runos install wireguard` or `runos install k8s` holds a file lock on `/run/runos/node-install.lock` | The process ends or dies. A reboot ends it too. |
| The last install did not complete | The file `/var/lib/runos/node-install-incomplete.json` exists. `runos install` and `runos install k8s` write it before their first command | A later `runos install` or `runos install k8s` succeeds, or RunOS refuses it because the node was ready once. A failed install, a killed install and a reboot keep it. `runos uninstall` removes it once `/etc/kubernetes/kubelet.conf` and `/etc/kubernetes/admin.conf` are gone; while one of them remains after a failed wipe, the file stays. |
| The node has no Kubernetes install | Neither `/etc/kubernetes/kubelet.conf` nor `/etc/kubernetes/admin.conf` exists | A Kubernetes install writes one of the files. |

`runos install wireguard` writes no incomplete file: it neither completes an
earlier install nor makes a completed node incomplete.

While a fact is true, the instruction, `runos maintenance auto-security on`
and the check at agent start change nothing. The result is `failed` with the
reason code `node_install_incomplete`, and the sentence names the next step:

| Condition | Reason | Next step |
|---|---|---|
| An install runs | `node_install_incomplete: a node install runs on this node now; nothing changed. Wait for the install to end; RunOS then sends the setting again.` | Wait for the install to end. |
| The last install did not complete | `node_install_incomplete: the last node install on this node did not complete; nothing changed. If this node never became ready in RunOS, run "sudo runos install" again. If it runs in its cluster, run "sudo runos install k8s": RunOS then does not install Kubernetes again, and it ends this state.` | On a node that never became ready, run `sudo runos install` again. On a node that runs in its cluster, run `sudo runos install k8s`. RunOS refuses to install Kubernetes there again, and the refusal ends this state. Do not run `sudo runos install` there: it sets up the VPN again first, which interrupts it. |
| No Kubernetes install | `node_install_incomplete: this node has no Kubernetes install yet; nothing changed. Run "sudo runos install" (or "sudo runos install k8s" after the WireGuard phase).` | Run `sudo runos install`, or `sudo runos install k8s` after the WireGuard phase. |

When the agent cannot read a fact, "on" changes nothing and answers
`state_unreadable`. "Off" and `runos uninstall` do not read these facts. A
node that an earlier agent installed has a Kubernetes file and no incomplete
file, so "on" applies there.

An install that starts while an "on" or an "off" runs waits for it to end
before the first install command, for at most 150 seconds. After that the
install fails before its first command and says to run it again. Only one
install runs at a time: a second one fails before its first command.

While an install process runs, the agent sends no patch facts report. It sends
one when the process ends, after a success or a failure. It also sends one when
it starts within 15 minutes after a boot, so a reboot shows without a wait for
the next scheduled report.

**Neither direction** changes a file that Ubuntu owns. **Neither direction
changes anything while an automatic install runs** in
`apt-daily-upgrade.service`; the agent answers `install_running`, and RunOS
sends its value again later. A stop would interrupt dpkg. A mask would too:
a masked unit loads as `/dev/null`, so systemd gives the running install the
default start timeout of 90 seconds and then stops it. Removing the needrestart
drop-in during a run would let the rest of the run restart the RunOS services.
When an install starts while the agent masks the units, the agent puts every
unit back as it found it, changes no file and answers `install_running`. When
the agent cannot read whether an install runs, it changes no file and
answers `state_unreadable`. A failure part way leaves the five units masked,
except `apt-daily-upgrade.service` when it runs an install or when the agent
cannot tell. `runos uninstall` runs "off" before it removes the node, and once
more after it when an install blocked the first "off".

**Refusals and failures.** A node whose units somebody enabled outside RunOS
is refused (`refused_set_outside_runos`) and nothing on it changes. A failure
carries one of these reason codes: `invalid_payload`, `busy` (another change
held the lock for more than 30 seconds), `unattended_upgrades_not_installed`,
`unmarked_file_at_runos_path` (a file at a RunOS path has no ownership line;
RunOS never replaces it), `state_unknown`, `state_unreadable`, `write_failed`,
`effective_config_mismatch`, `unit_change_failed`, `mask_failed`,
`readback_mismatch`, `install_running` (an automatic install runs; nothing
changed) and `node_install_incomplete` ("on" only, see "During a node
install"; nothing changed).

**GPU status.** At each start, on a node with the policy on, the agent probes
the PCI devices again. When the kernel exclusion that follows from the probe
and the stored forced value differs from the file, the agent writes the policy
again. When an automatic install runs at that moment, or the node install is
not complete, the agent tries again each minute, for at most six hours.

**Restarted services.** needrestart still restarts other services after a
library update, for example systemd-resolved and systemd-networkd. A patched
library reaches kubelet, containerd, haproxy and dnsmasq at the next node
reboot or RunOS restart. The node shows a pending reboot after a libc6 or
kernel update; the agent never reboots the node.

### The Pre-upgrade etcd Snapshot

On a control plane, the Kubernetes upgrade (`UPGRADE_NODE_K8S`) saves an etcd
snapshot of the local member before it changes anything on the node. The
snapshot is in `/var/lib/runos/etcd-snapshots`:

- `pre-upgrade.db` is the snapshot. It has the size of the etcd database.
- `pre-upgrade.json` holds its facts: `takenAt`, `revision`, `hash`,
  `totalKey`, `sizeBytes`, `targetVersion`, `fromVersion`,
  `reachedKubeadmUpgrade` and `upgradeCompleted`.

**The snapshot holds every secret of the cluster.** The folder has mode 0700
and the files have mode 0600, owned by root. The node already holds the same
data in `/var/lib/etcd`. Do not copy the file off the node unless you protect
it like the etcd data.

The agent runs the host `etcdctl` (from the `etcd-client` package) with
`ETCDCTL_API=3`, so etcdctl 3.3 of Ubuntu 22.04 works as well as 3.4 and
later. The upgrade reads the member with `etcdctl endpoint status`, checks free space
(1.2 times the database size plus 256 MiB), saves the snapshot with `etcdctl
snapshot save` (at most 5 minutes), and verifies it with `etcdctl snapshot
status`: the key count must be above zero and the revision not below the
member revision. A failure at any point stops the upgrade with
`failedStep: snapshot` and `changesMade: false`, before any package command.
A failed save leaves the earlier snapshot and its facts as they were. Before
the space check, and after a failed save or verification, the upgrade removes
the staging files of the folder: `pre-upgrade.db.new`, the
`pre-upgrade.db.new.part` file that etcdctl leaves when the 5 minute bound
stops it, and temporary facts files of an interrupted write. A file left by a
stopped save therefore never blocks a retry.

**When the upgrade keeps the snapshot and when it replaces it.** The upgrade
keeps the existing snapshot when all of these hold:

- `pre-upgrade.json` exists,
- its `targetVersion` is the target of the new request,
- `reachedKubeadmUpgrade` is true (an earlier attempt started kubeadm), and
- the installed `kubeadm` package is on the target version.

`upgradeCompleted` plays no part. In every other case the upgrade takes a new
snapshot and replaces the old one. A kept snapshot is verified against its
facts with `etcdctl snapshot status` only; the upgrade does not call the live
etcd for it, because after a failed kubeadm step the local member can be down.
The reply reports it with `retained: true` and the `takenAt` of the first
attempt. A retry days later keeps that old snapshot, so a restore from it
loses every change since `takenAt`.

The upgrade never deletes the snapshot. Only `runos uninstall` removes the
folder. A worker node takes no snapshot.

On a cluster with several control planes, each control plane takes its own
snapshot when its turn comes. Only the snapshot of the first control plane is
from before any change of the cluster.

**A damaged snapshot or facts file.** When `pre-upgrade.json` cannot be read,
or a kept snapshot does not match its facts, the upgrade stops at `snapshot`
with nothing changed, and the message names the file. The upgrade does not
replace the snapshot on its own, because it can be the only recovery point.
To let the next upgrade take a new snapshot, remove both files by hand:

```bash
sudo rm /var/lib/runos/etcd-snapshots/pre-upgrade.db /var/lib/runos/etcd-snapshots/pre-upgrade.json
```

The upgrade reply also names the kubeadm manifest backup folder of the run in
`kubeadmBackupDir`: the newest folder under `/etc/kubernetes/tmp` whose name
starts with `kubeadm-backup-manifests-` and that kubeadm wrote during this
run.

### The Upgrade Outcome Record

The reply of a Kubernetes upgrade is lost when the connection to the control
plane drops while the upgrade runs. The agent does not send it again. It keeps
the outcome of each run on the node instead, in
`/var/lib/runos/k8s-upgrade/outcome.json` (folder mode 0700, file mode 0600,
owned by root). There is one file: the latest run replaces the earlier one.
`runos uninstall` removes the folder.

| Name | Type | Content |
|---|---|---|
| `schema` | integer | 1 |
| `runId` | string | A random UUID, new for each accepted instruction |
| `targetVersion` | string | The Kubernetes version of the request |
| `isFirstCp` | boolean | As in the request |
| `startedAt` | string | RFC 3339, UTC, whole seconds |
| `state` | string | `running` or `finished` |
| `step` | string | The step that runs now, or the last step that started: one of the `failedStep` words of the reply |
| `etcdImageAtStart` | string, optional | The image of the live etcd static pod manifest before the run changed anything. Absent when the node has no etcd manifest or the image cannot be read from it |

A record with `state` `finished` also has these names. Each value is the value
of the reply.

| Name | Type | Present |
|---|---|---|
| `finishedAt` | string | Always |
| `success` | boolean | Always |
| `changesMade` | boolean | Always |
| `failedStep` | string | When the reply has a value |
| `reason` | string | When the reply has a value |
| `kubeadmBackupDir` | string | When the reply has a value |
| `preUpgradeSnapshot` | object | When the reply has a value |
| `previousVersion` | string | When the reply has a value |
| `newVersion` | string | When the reply has a value |

An optional name with an empty reply value is left out. The record never holds
an empty string, a message or command output.

**When the agent writes it.** Each write replaces the file atomically
(temporary file, sync, rename).

1. At the start, before the first command: `state` `running`, `step`
   `preflight`.
2. At each step change: the new `step`.
3. At the end: `state` `finished` with the result, before the reply is sent.
   The write happens also when the send fails.

**A failed write.** When the first write fails, the upgrade ends with
`failedStep` `preflight`, `changesMade` false and `reason`
`outcome_record_failed`, and it runs no command. When the write of the step
`kubeadm_upgrade` fails, the upgrade ends before kubeadm starts, with
`failedStep` `kubeadm_package` and the same reason. Any other failed write is
logged (`cannot write ... to the upgrade outcome record`) and the upgrade goes
on. The record then lags behind the run: it can name an earlier step, or stay
at `running` after the run ended.

**The lock.** The agent holds an exclusive `flock` on
`/run/runos/k8s-upgrade.lock` from before the first write until after the last
write and the reply send. It waits up to 10 seconds for the lock. When another
upgrade holds the lock for that long, the agent refuses the new one with
`failedStep` `preflight` and `reason` `upgrade_already_running`, and leaves the
record as it is. When the lock file cannot be opened or locked at all, the
refusal has `reason` `outcome_record_failed`. The kernel frees the lock when
the agent process ends.

**The contract for a reader.** A reader needs root. It reads the record and the
lock together:

1. Try a non-blocking exclusive `flock` on the lock file. Never create the file.
2. Granted: read the record while you hold the lock, then release it. The lock
   is free.
3. Refused because another process holds it: read the record. The lock is held.
4. No lock file: read the record, then look for the lock file again. When there
   is still no file, the lock is free. When the file exists now, start again at
   step 1. After three rounds that each found the file only on the second look,
   the lock state is not known. Any other fault of the lock test also means that
   the lock state is not known.

Hold the lock only for the read: an upgrade that waits more than 10 seconds for
it is refused. A missing lock file means that nothing holds the lock. The agent
creates the file before the first write, so a record at `running` with no lock
file is a run that ended without its last write: a reboot clears `/run`.

| The reader sees | Meaning |
|---|---|
| No record | `none`: not proof that no upgrade ran. An older agent writes no record |
| A record that cannot be read, is not JSON or has another `schema` | `unreadable`: not proof of success or of no run |
| `running`, lock held | The run is alive |
| `running`, lock free | The run ended without its last write: the agent stopped, the node rebooted, or the write failed |
| `running`, lock state not known | Not known |
| `finished` | The result of the run, whatever the lock says |

A free lock says nothing about a `kubeadm` or package command that an
interrupted agent left running.

To look by hand, without taking the lock:

```bash
sudo cat /var/lib/runos/k8s-upgrade/outcome.json
sudo lslocks | grep k8s-upgrade   # a line means that a process holds the lock
```

### Creating a Backup

```bash
# Create backup directory
mkdir -p ~/runos-backup-$(date +%Y%m%d)

# Backup configuration and certificates
sudo cp -r /etc/runos/ ~/runos-backup-$(date +%Y%m%d)/

# Backup systemd service file (if customized)
sudo cp /etc/systemd/system/runos.service ~/runos-backup-$(date +%Y%m%d)/

# Create archive
tar -czf runos-backup-$(date +%Y%m%d).tar.gz ~/runos-backup-$(date +%Y%m%d)/

# Secure the backup (contains private key!)
chmod 600 runos-backup-$(date +%Y%m%d).tar.gz

# Store securely off the node
```

### Restoring from Backup

```bash
# Extract backup
tar -xzf runos-backup-20250115.tar.gz

# Stop the agent
sudo systemctl stop runos

# Restore configuration and certificates
sudo cp -r runos-backup-20250115/runos/* /etc/runos/

# Fix permissions
sudo chmod 600 /etc/runos/mtls.key
sudo chmod 644 /etc/runos/mtls.crt

# Restore systemd service (if needed)
sudo cp runos-backup-20250115/runos.service /etc/systemd/system/
sudo systemctl daemon-reload

# Start the agent
sudo systemctl start runos

# Verify
runos status
```

## Health Monitoring

### Setting Up Monitoring

**Basic monitoring script:**

Create `/usr/local/bin/check-nodeagent.sh`:
```bash
#!/bin/bash

# Check if agent is running
if ! systemctl is-active --quiet runos; then
    echo "CRITICAL: Node agent is not running"
    exit 2
fi

# Check for recent errors (last 5 minutes)
ERROR_COUNT=$(journalctl -u runos --since "5 minutes ago" -p err | wc -l)
if [ "$ERROR_COUNT" -gt 5 ]; then
    echo "WARNING: $ERROR_COUNT errors in last 5 minutes"
    exit 1
fi

# Check disk space
DISK_USAGE=$(df /var/log | tail -1 | awk '{print $5}' | sed 's/%//')
if [ "$DISK_USAGE" -gt 90 ]; then
    echo "WARNING: Disk usage at ${DISK_USAGE}%"
    exit 1
fi

echo "OK: Node agent healthy"
exit 0
```

Make it executable:
```bash
sudo chmod +x /usr/local/bin/check-nodeagent.sh
```

**Schedule with cron:**
```bash
# Edit crontab
sudo crontab -e

# Add monitoring (runs every 5 minutes)
*/5 * * * * /usr/local/bin/check-nodeagent.sh
```

### Metrics to Monitor

**Service health:**
- Agent process running
- Connection to control plane active
- Heartbeats being sent

**Resource usage:**
- CPU usage (should be <5% normally)
- Memory usage (typically 50-200 MB)
- Disk space for logs

**Networking:**
- VPN peer count (should match cluster size)
- Connection errors in logs
- Failed heartbeat attempts

**Certificates:**
- Days until expiration
- Certificate validity

## Performance Tuning

### Log Level Optimization

Reduce log verbosity for production:

```bash
# Edit systemd service
sudo systemctl edit runos
```

Set log level to `warn` or `error`:
```ini
[Service]
Environment="RUNOS_LOG_LEVEL=warn"
```

```bash
sudo systemctl daemon-reload
sudo systemctl restart runos
```

### Resource Limits

Set resource limits if needed:

```bash
sudo systemctl edit runos
```

Add limits:
```ini
[Service]
# Limit memory to 512MB
MemoryMax=512M

# Limit CPU to 50%
CPUQuota=50%
```

```bash
sudo systemctl daemon-reload
sudo systemctl restart runos
```

## Disaster Recovery

### Complete Node Failure

If the node fails completely:

1. **Provision new node**
2. **Restore backup** (if available)
3. **Or re-register:**
   ```bash
   sudo runos register --token <TOKEN> --aid <ACCOUNT> --control-plane 0
   sudo runos install
   sudo systemctl start runos
   ```

### Certificate Issues

If certificates are lost or corrupted:

```bash
# Re-register to get new certificates
sudo runos register --token <NEW_TOKEN> --aid <ACCOUNT> --control-plane 0

# This will replace /etc/runos/ certificates
# Then restart the agent
sudo systemctl restart runos
```

### Configuration Corruption

If config.yaml is corrupted:

```bash
# Restore from backup
sudo cp ~/backup/config.yaml /etc/runos/config.yaml

# Or re-register
sudo runos register --token <TOKEN> --aid <ACCOUNT> --control-plane 0
```

## Maintenance Windows

### Planning Maintenance

For minimal disruption:

1. **Schedule during low-activity periods**
2. **Notify users of planned maintenance**
3. **Backup before making changes**
4. **Test in development first** (if possible)
5. **Have rollback plan ready**

### Performing Maintenance

```bash
# 1. Backup current state
sudo tar -czf /root/runos-pre-maintenance-$(date +%Y%m%d).tar.gz /etc/runos/

# 2. Stop the agent
sudo systemctl stop runos

# 3. Perform maintenance (update, config changes, etc.)

# 4. Start the agent
sudo systemctl start runos

# 5. Verify operation
sudo systemctl status runos
runos status

# 6. Monitor logs for issues
sudo journalctl -u runos -f
```

## Automation

### Automated Backup Script

Create `/usr/local/bin/backup-nodeagent.sh`:
```bash
#!/bin/bash

BACKUP_DIR="/root/nodeagent-backups"
DATE=$(date +%Y%m%d-%H%M%S)

mkdir -p "$BACKUP_DIR"

# Create backup
tar -czf "$BACKUP_DIR/nodeagent-$DATE.tar.gz" /etc/runos/

# Keep only last 30 days
find "$BACKUP_DIR" -name "nodeagent-*.tar.gz" -mtime +30 -delete

echo "Backup completed: nodeagent-$DATE.tar.gz"
```

Schedule daily backups:
```bash
sudo crontab -e

# Add: Daily backup at 2 AM
0 2 * * * /usr/local/bin/backup-nodeagent.sh
```

## Best Practices

1. **Regular backups** - Backup `/etc/runos/` weekly
2. **Monitor proactively** - Don't wait for failures
3. **Keep logs manageable** - Configure appropriate rotation
4. **Update promptly** - Apply updates within 30 days
5. **Test changes** - Verify after updates or configuration changes
6. **Document customizations** - Keep notes on local modifications
7. **Secure credentials** - Protect private keys and backups
8. **Plan for failures** - Have recovery procedures documented
