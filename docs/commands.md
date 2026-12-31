# Commands Reference

The RunOS Node Agent provides several commands for managing your node's lifecycle and operations.

## Command Overview

```bash
runos [command] [flags]
```

**Core Commands:**
- `agent` - Start the agent daemon
- `register` - Register node with RunOS
- `install` - Install Kubernetes and VPN components
- `uninstall` - Remove components from node
- `status` - Check agent status
- `version` - Display version information

**Operational Commands:**
- `preflight` - Check system readiness before installation
- `logs` - View agent logs with color formatting
- `sync vpn` - Synchronize VPN peer configuration
- `certificate renew` - Renew mTLS certificate
- `update` - Update the agent to the advertised (or a pinned) version
- `kubeproxy` - Manage the local HAProxy Kubernetes API proxy
- `etcd` - Manage etcd cluster membership
- `maintenance packages` - Move held runtime packages to a newer revision of the same version
- `maintenance haproxy` - Update haproxy to the newest version of the same release line
- `maintenance auto-security on|off|status` - Turn the RunOS automatic security updates on or off on this node, or show their state
- `set-config <key> <value>` - Set and persist a configuration value

## Available Commands

### `agent`

Start the Node Agent daemon.

```bash
runos agent
```

**Description:**
Starts the agent in daemon mode, connecting to the RunOS control plane and processing management commands.

**What it does:**
- Establishes secure connection to RunOS control plane
- Begins processing instructions from control plane
- Sends regular heartbeat messages
- Reports node health and status
- Manages VPN connectivity
- Proxies Kubernetes API requests

**Usage:**
```bash
# Start in foreground
sudo runos agent

# Start as background service (recommended)
sudo systemctl start runos.service
```

**Logs:** Written to `/var/log/runos.log` in daemon mode

---

### `register`

Register the node with RunOS and obtain security certificates.

```bash
runos register --token <TOKEN> --aid <ACCOUNT_ID> --control-plane <0|1>
```

**Flags:**
- `--token` (required) - Registration token from RunOS console
- `--aid` (required) - Your RunOS account ID
- `--control-plane` (optional) - Set to `1` for control plane, `0` for worker. Defaults to `0`.

**Description:**
Registers this node with the RunOS control plane and downloads security certificates for authenticated communication.

**Example:**
```bash
# Register as worker node
sudo runos register --token abc123 --aid acct_5678 --control-plane 0

# Register as control plane node
sudo runos register --token abc123 --aid acct_5678 --control-plane 1
```

**What it creates:**
- `/etc/runos/config.yaml` - Configuration file
- `/etc/runos/mtls.crt` - Client certificate
- `/etc/runos/mtls.key` - Private key
- `/etc/runos/ca.crt` - CA certificate

**Note:** Registration only needs to be done once per node.

---

### `install`

Install required components (VPN and Kubernetes).

```bash
runos install
```

**Description:**
Installs and configures all necessary software components for the node to join your RunOS cluster.

**What it installs:**
- WireGuard VPN software and configuration
- Kubernetes components (kubeadm, kubelet, kubectl)
- Container runtime (containerd)
- Required network plugins

**Usage:**
```bash
sudo runos install
```

**Duration:** Installation typically takes 5-15 minutes depending on network speed.

**While it runs:** The node refuses to turn automatic security updates on, and a second install is refused. After an install that did not complete, the node keeps refusing until `runos install` or `runos install k8s` succeeds. See "During a node install" in `docs/maintenance.md`.

**On a node that is already part of a cluster:** `runos install` and `runos install k8s` refuse, because a new install would erase the cluster data on the node. To repair the VPN only, run `sudo runos install wireguard`. To install the node again on purpose, delete it in RunOS first, then use a new join command. An install that failed before the node became ready can be repeated.

**Prerequisites:** Node must be registered first.

---

### `uninstall`

Remove RunOS components from the node.

```bash
runos uninstall
```

**Description:**
Removes Kubernetes, container runtime, and VPN components from the node.

**What it removes:**
- Kubernetes components (kubeadm, kubelet, kubectl)
- Container runtime (containerd)
- WireGuard VPN
- Network configuration

**Usage:**
```bash
sudo runos uninstall
```

**Warning:**
- This operation is destructive and will remove all Kubernetes resources on the node
- The node will reboot after uninstallation
- A package update that runs at the same time (for example unattended-upgrades) is not stopped. The uninstall waits up to 30 minutes for it before it removes the packages. If the update still runs then, the packages stay and the command reports a partial uninstall. Run `sudo runos uninstall --yes` again after the update has ended
- Configuration and certificates in `/etc/runos/` are preserved

---

### `sync vpn`

Synchronize VPN peer configuration with RunOS control plane.

```bash
runos sync vpn
```

**Description:**
Updates the VPN configuration to reflect the current cluster topology.

**When to use:**
- After adding or removing nodes from the cluster
- When experiencing VPN connectivity issues
- As part of troubleshooting network problems

**Usage:**
```bash
sudo runos sync vpn
```

**What it does:**
- Retrieves current VPN peer list from control plane
- Updates WireGuard configuration
- Refreshes VPN tunnels to all cluster nodes

---

### `status`

Display the current status of the node agent.

```bash
runos status
```

**Description:**
Shows whether the agent is running and connected to the control plane.

**Usage:**
```bash
runos status
```

**Example output** (representative; actual values vary):
```
╔═══════════════════════════════════════════════╗
║   RunOS Node Agent Status                     ║
╚═══════════════════════════════════════════════╝

Agent Version:
  Version: 0.21.22
  Binary:  /usr/local/bin/runos

Connection Status:
  ✓ Connected to Nodeward: nodeward.runos.com

Kubernetes Status:
  ✓ Kubernetes is installed
  → Node Type: Worker
  ✓ Node Status: Ready

Node Configuration:
  Account ID (AID):  <account-id>
  Node ID (NID):     <node-id>
  Node IP:           <node-ip>
  External IP:       <external-ip>
  VPN IP (wg0):      <wg0-ip>
  Nodeward Server:   nodeward.runos.com

mTLS Certificate:
  Certificate Path:  /etc/runos/mtls.crt
  Expires:           2026-01-01 00:00:00 UTC
  ✓ Certificate expires in 195 days

Log File:
  Log File:          /var/log/runos.log
  ✓ Size:            2.4M
```

---

### `version`

Display version information.

```bash
runos version
```

**Description:**
Shows the current version of the Node Agent. The command prints the version
string only (the value injected at build time from the git tag).

**Usage:**
```bash
runos version
```

**Example output** (representative; actual value varies):
```
0.21.22
```

---

### `preflight`

Check if the system is ready for installation.

```bash
runos preflight
```

**Description:**
Performs comprehensive pre-flight checks to ensure the system meets all requirements before attempting installation. This helps identify potential issues early and saves time troubleshooting failed installations.

**What it checks:**
- **System Requirements:**
  - Minimum 2 CPU cores
  - Minimum 4 GB RAM
  - Minimum 16 GB available disk space on root partition
  - Operating system: Ubuntu 24.04
- **System State:**
  - No pending system reboot required
  - No running package manager (apt, dpkg, unattended-upgrades) and no package manager lock held. The check waits up to 10 minutes for a running package job to end

**Usage:**
```bash
# Run preflight checks before installation
sudo runos preflight
```

**Example output (success):**
```
System is ready for installation
```

**Example output (failure):**
```
Preflight check failed: insufficient RAM: found 2.0 GB, need at least 4 GB
```

**Common failures:**

1. **System reboot required:**
   ```
   system reboot required before installation can proceed
   Packages requiring reboot:
   linux-image-5.15.0-89-generic

   Please reboot the system with: sudo reboot
   ```

2. **Package manager running:**
   ```
   package manager is currently running: apt-get(1234), also after a wait of 10m0s

   Wait until the package operation ends, then re-run. Do not remove a lock file. If the registration token has expired by then, make a new join command
   ```

3. **Insufficient resources:**
   ```
   insufficient disk space: found 10 GB available, need at least 16 GB
   ```

**When to use:**
- Before running `runos install`
- After system updates or configuration changes
- When troubleshooting installation failures
- As part of automated provisioning scripts

**Best practice:** Always run `preflight` before attempting installation to catch issues early.

---

### `logs`

Display RunOS Node Agent logs with color formatting.

```bash
runos logs [flags]
```

**Flags:**
- `-f, --follow` - Follow log output in real-time (like `tail -f`)
- `-n, --lines int` - Number of lines to display (default: 50)

**Description:**
Displays formatted logs from `/var/log/runos.log` with colored output for easy reading. Automatically parses JSON log entries and presents them in a human-readable format.

**Usage:**
```bash
# Show last 50 lines (default)
runos logs

# Show last 100 lines
runos logs -n 100

# Follow logs in real-time
runos logs -f

# Follow with specific line count
runos logs -f -n 200
```

**Color coding:**
- **Gray** - Timestamp
- **Cyan** - INFO level
- **Yellow** - WARN level
- **Red** - ERROR level
- **Magenta** - DEBUG level
- **Blue** - Request tags/IDs
- **White** - Log messages

**Example output:**
```
15:04:05.123 [a1b2c3d4] INFO  Connected to control plane
15:04:10.456 [a1b2c3d4] INFO  Heartbeat sent
15:04:15.789 [e5f6g7h8] INFO  VPN peers synchronized
15:04:20.012 [i9j0k1l2] WARN  Certificate expires in 30 days
15:04:25.345           ERROR Failed to execute command
```

**Features:**
- JSON log parsing and formatting
- Color-coded log levels
- Shortened request/tag IDs (8 characters)
- Real-time following with `-f`
- Handles log rotation automatically
- Only displays valid JSON log entries

**When to use:**
- Monitoring agent operations
- Troubleshooting issues
- Viewing real-time agent activity
- Checking for errors or warnings

**Note:** This command provides a more user-friendly alternative to `journalctl` or directly reading `/var/log/runos.log`.

---

### `certificate`

Manage node agent mTLS certificates.

```bash
runos certificate <subcommand>
```

**Subcommands:**

#### `certificate renew`

Renew the mTLS certificate used for secure communication with the control plane.

```bash
runos certificate renew
```

**Description:**
Renews the node's mTLS certificate by requesting a new one from the Nodeward control plane. This is necessary when certificates are approaching expiration or have been compromised.

**What it does:**
1. Connects to Nodeward using the current certificate
2. Requests a new certificate from the control plane
3. Tests the new certificate to ensure it works
4. Saves the new certificate to `/etc/runos/mtls.crt` if successful
5. Backs up the old certificate

**Usage:**
```bash
sudo runos certificate renew
```

The running agent moves its connection to the new certificate by itself, normally
within a minute. No restart is needed when the service runs this version. While an
instruction or a terminal session runs on the node, the move waits for its end, and
the open connection works on. The
log (`runos logs`) says `The control stream uses the renewed certificate now`.

**When to use:**
- Certificate is expiring soon (check with: `openssl x509 -in /etc/runos/mtls.crt -noout -dates`)
- Certificate has been compromised
- As part of regular security maintenance
- Before certificate expiration alerts

**Certificate validity:**
- Check expiration: `openssl x509 -in /etc/runos/mtls.crt -noout -enddate`
- Check issuer: `openssl x509 -in /etc/runos/mtls.crt -noout -issuer`
- View full details: `openssl x509 -in /etc/runos/mtls.crt -noout -text`

**Typical renewal process:**
```bash
# 1. Check current certificate expiration
openssl x509 -in /etc/runos/mtls.crt -noout -dates

# 2. Renew certificate
sudo runos certificate renew

# 3. Verify new certificate
openssl x509 -in /etc/runos/mtls.crt -noout -dates

# 4. Verify connection
runos status
```

**Error handling:**
- If renewal fails, the old certificate remains unchanged
- The agent can continue operating with the old certificate
- Check logs for specific error messages: `runos logs | grep -i certificate`

**Best practices:**
- Renew certificates 30 days before expiration
- Test the renewal process in a non-production environment first
- Monitor certificate expiration dates proactively

---

### `update`

Update the installed node agent binary to the advertised (or a pinned) version.

```bash
runos update [--version <tag>] [--allow-downgrade] [--json]
```

**Flags:**
- `--version <tag>` (optional) - Exact release tag to pin to (e.g. `v0.24.0`).
  A leading `v` is accepted and stripped.
- `--allow-downgrade` (optional) - Allow an explicit `--version` below the running
  version. The agent logs the downgrade to the control plane. This flag never
  allows a release below the built-in minimum version.
- `--json` (optional) - Print one machine-readable result object.

**Description:**
Downloads and installs a node agent release from the installer. The agent ships
as attested binaries on GitHub Releases, so the installer always needs an exact
version, never a floating "latest".

**Behavior:**
- `runos update --version v0.24.0` pins to that exact release tag.
- `runos update` (no flag) updates to the version advertised by the installer.
  When the version is empty, no `?version=` pin is sent and the installer is
  fail-closed: it will **not** fall back to a floating "latest".
- The version floor runs before any download. A target below the built-in minimum
  version is refused. An explicit `--version` below the running version is refused
  unless `--allow-downgrade` is given. An advertised version below the running
  version keeps the running binary and reports the status `kept`.

**Usage:**
```bash
# Update to the advertised version
sudo runos update

# Pin to an exact release tag
sudo runos update --version v0.24.0
```

**Note:** Publishing a release does not roll the live fleet; which version a node
runs is gated downstream by the advertised `NODE_AGENT_VERSION` and a per-cluster
conductor pin.

---

### `kubeproxy`

Manage the local HAProxy Kubernetes API proxy (the load balancer on port 6446
that fronts the control-plane API servers).

```bash
runos kubeproxy <subcommand>
```

**Subcommands:**
- `list` - List the current HAProxy backend servers.
- `refresh` - Refresh HAProxy backends by updating kube-proxy.

**Usage:**
```bash
# List configured backends
sudo runos kubeproxy list

# Refresh backends
sudo runos kubeproxy refresh
```

---

### `etcd`

Manage etcd cluster membership.

```bash
runos etcd <subcommand>
```

**Subcommands:**

#### `etcd list`

List the etcd members with detailed cluster information.

```bash
sudo runos etcd list
```

#### `etcd remove`

Remove an etcd member, by IP or by member ID.

```bash
runos etcd remove --ip <NODE_IP>
runos etcd remove --id <MEMBER_ID>
```

**Flags:**
- `--ip` - IP address of the etcd member to remove.
- `--id` - Member ID to remove (find it with `runos etcd list`).

**Usage:**
```bash
# Remove a member by IP
sudo runos etcd remove --ip 10.0.0.5

# Remove a member by ID
sudo runos etcd remove --id 8e9e05c52164694d
```

---

### `maintenance packages`

Move each named package to a newer distribution revision of the upstream
version that the node already runs, then hold it again.

```bash
sudo runos maintenance packages [--packages <list>] [--dry-run] [--json]
```

**Flags:**
- `--packages` - Comma-separated package list. The default is every package that RunOS holds, except the Kubernetes packages. The list can also name `runc` and `etcd-client`. The command refuses `kubeadm`, `kubelet` and `kubectl`: only a Kubernetes upgrade moves them.
- `--dry-run` - Report the decision for each package and change nothing.
- `--json` - Write one JSON result object to standard output.

**The package lock:**
Another package manager, for example an unattended security install, can hold
the package lock when the command starts. The command then waits for the lock
before each `apt-mark` and `apt-get install` call, for at most 600 seconds per
call. While it waits, it writes one line to standard error when the wait starts
and one line each 30 seconds:

```
Waiting for the package lock (/var/lib/dpkg/lock-frontend): 30s so far, at most 10m0s
```

Past 600 seconds the command stops for that package with the reason
`lock-timeout`, the status `failed` and a non-zero exit code. It then tries to
hold the package again, with the same bound. Every `apt-get` call runs with
`-o DPkg::Lock::Timeout=600`, `DEBIAN_FRONTEND=noninteractive` and
`NEEDRESTART_MODE=l`, so needrestart lists the services to restart and restarts
none.

**Result reasons:** `dry-run`, `install-failed`, `install-unverified`,
`lock-timeout`, `no-candidate`, `not-installed`, `not-newer-revision`,
`unhold-failed` and `unreadable-version`.

---

### `maintenance haproxy`

Update haproxy to the newest version of the same release line, for example from
2.8.5 to 2.8.30. Ubuntu ships security updates of haproxy also as a new upstream
version, and `maintenance packages` never installs those.

```bash
sudo runos maintenance haproxy [--dry-run] [--json]
```

The command restarts haproxy, so the path of this node to the Kubernetes API is
away for some seconds. Running pods go on. Update one node at a time.

**What it does:**
1. It checks that an API server answers through haproxy now, with tries for 15 seconds. Otherwise it changes nothing.
2. It downloads the installed version and the new one. When it cannot get the installed version, from the package sources, the package cache of the node or the folder below, it changes nothing, because there is no way back. It keeps the file of the installed version in `/var/lib/runos/haproxy-previous` until the next update.
3. It installs the new version, keeps `/etc/haproxy/haproxy.cfg`, and restarts haproxy.
4. It waits up to 60 seconds until an API server answers through haproxy. When haproxy does not start or none answers, it puts the version from before back, restarts haproxy and checks again.
5. It holds the package again when it was held before.

Before the change it waits at most 5 minutes in total for the package lock.

To go back later by hand:

```bash
sudo apt-get install --allow-downgrades --allow-change-held-packages /var/lib/runos/haproxy-previous/haproxy_*.deb
sudo systemctl restart haproxy
sudo apt-mark hold haproxy
```

**Flags:**
- `--dry-run` - Check and report, and change nothing.
- `--json` - Write one JSON result object to standard output.

**Result reasons:** `api-path-down-before`, `api-path-lost`, `download-failed`,
`dry-run`, `hold-failed`, `hold-unreadable`, `install-changed-nothing`,
`install-failed`, `install-unverified`, `installed-version-not-available`,
`no-candidate`, `not-installed`, `old-program-running`, `other-release-line`, `restart-failed`,
`unhold-failed`, `unreadable-version` and `up-to-date`. With `hold-failed` haproxy is
updated and works, and only its hold is missing. With `old-program-running` the
newest version is installed, but the program from before still runs, for example
because an earlier update was cut off. Run `sudo systemctl restart haproxy` and
check that it starts, before you reboot the node.

When the command itself was cut off, the hold of the package can be missing. Check
it with `apt-mark showhold`, and set it again with `sudo apt-mark hold haproxy`.

---

### `maintenance auto-security`

Turn the RunOS automatic security updates on or off on this node, or show
their state. The node agent runs the same code when RunOS sends the
instruction `SET_AUTOMATIC_SECURITY_UPDATES`.

```bash
sudo runos maintenance auto-security on [--force-kernel-exclusion=<true|false>] [--json]
sudo runos maintenance auto-security off [--json]
runos maintenance auto-security status [--json]
```

**Subcommands:**
- `on` - Write the three RunOS policy files, check the merged apt configuration, then unmask the five automatic package units and enable `apt-daily.timer` and `apt-daily-upgrade.timer`.
- `off` - Stop the two timers, mask the five units, then remove the RunOS policy files.
- `status` - Print the automatic update state, the policy format, the kernel exclusion, the stored forced value, the GPU probe result and the capability. It changes nothing and does not need root.

**Flags:**
- `--force-kernel-exclusion` - `on` only. Keep kernel and GPU driver packages out of automatic installs whatever the GPU probe says. Without the flag, `on` keeps the value that the policy file holds, and `false` on a node with no policy file.
- `--json` - Write one JSON object to standard output.

**Result:** `on` and `off` print the result (`applied`, `refused_set_outside_runos` or `failed`), the state that the node reads after the change, and for `failed` a reason. The exit code is non-zero unless the result is `applied`. After `on` or `off`, the command asks the running agent to send a patch facts report.

**Refusals:** `on` is refused with `node_install_incomplete` while a node install runs, after a node install that did not complete, and on a node with no Kubernetes install. A node whose automatic updates somebody turned on outside RunOS is refused, and nothing on it changes. A file at a RunOS policy path that has no RunOS ownership line is never replaced or removed. `docs/maintenance.md` lists the reason codes.

The cluster setting in RunOS is the authority. When this node differs from the
setting, RunOS sends its own value again.

---

### `set-config`

Set a single configuration value and persist it to `/etc/runos/config.yaml`.

```bash
runos set-config <key> <value>
```

**Arguments:**
- `<key>` (required) - Dotted config key (e.g. `client.server.nodeward`).
- `<value>` (required) - The value to store.

**Usage:**
```bash
sudo runos set-config client.server.installer https://my-server.com
sudo runos set-config client.server.nodeward nodeward.runos.com
sudo runos set-config node.ip 192.168.1.100
```

**Description:**
Writes the key/value into the config file. Useful for repointing the installer or
nodeward host, or overriding the detected node IP, without hand-editing YAML.

---

### `--help`

Display help information.

```bash
runos --help
runos [command] --help
```

**Description:**
Shows available commands and usage information.

**Usage:**
```bash
# General help
runos --help

# Command-specific help
runos register --help
runos sync --help
runos preflight --help
```

---

## Common Command Workflows

### Initial Node Setup

```bash
# 1. Run preflight checks
sudo runos preflight

# 2. Register the node
sudo runos register --token <TOKEN> --aid <ACCOUNT> --control-plane 0

# 3. Install components
sudo runos install

# 4. Start the agent
sudo systemctl start runos.service

# 5. Verify status
runos status

# 6. View logs
runos logs
```

### Troubleshooting Connectivity

```bash
# 1. Check agent status
runos status

# 2. View recent logs for errors
runos logs | grep -i error

# 3. Follow logs in real-time
runos logs -f

# 4. Sync VPN configuration
sudo runos sync vpn

# 5. Restart agent if needed
sudo systemctl restart runos.service

# 6. Monitor startup
runos logs -f
```

### Certificate Renewal

```bash
# 1. Check certificate expiration
openssl x509 -in /etc/runos/mtls.crt -noout -dates

# 2. Renew the certificate
sudo runos certificate renew

# 3. Verify new expiration date
openssl x509 -in /etc/runos/mtls.crt -noout -dates

# 4. Verify connectivity
runos status

# 5. Check logs for any issues
runos logs -n 20
```

### Node Decommissioning

```bash
# 1. Stop the agent
sudo systemctl stop runos.service

# 2. Uninstall components
sudo runos uninstall

# (System will reboot automatically)
```

## Running Commands with Systemd

When the agent is running as a systemd service:

```bash
# View service status
sudo systemctl status runos.service

# Start service
sudo systemctl start runos.service

# Stop service
sudo systemctl stop runos.service

# Restart service
sudo systemctl restart runos.service

# View service logs (journalctl)
sudo journalctl -u runos.service -f

# Or use the built-in logs command (recommended)
runos logs -f
```

## Exit Codes

The agent uses standard exit codes:
- `0` - Success
- `1` - General error
- `2` - Invalid arguments
- `130` - Interrupted by user (Ctrl+C)

## Command Permissions

All commands require root privileges (sudo) because they:
- Manage system networking
- Install system packages
- Configure kernel modules
- Write to protected directories

Always run commands with `sudo` or as root user.
