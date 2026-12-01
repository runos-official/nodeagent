# needrestart and unattended-upgrades on a RunOS node: measurement and restart policy

Measured on 2026-12-01. This document records what an Ubuntu unattended security install does to the services that RunOS runs on a node. It also states the needrestart drop-in that RunOS writes and the restart policy for each service.

Evidence classes used below:

- **measured (run A)**, **measured (run B)** or **measured (run C)**: recorded on the node during that run.
- **read on the node**: read from a file or command on the node, with no run.
- **unverified**: not measured. Section 9 lists each one.

## 1. Summary

- With the stock Ubuntu 24.04 configuration, one unattended run restarted containerd once, kubelet twice, haproxy five times and dnsmasq three times (measured, run A). One kubelet start also failed, because kubelet started before the containerd socket was ready. systemd started it again 10 seconds later.
- The node agent (`runos.service`) and the WireGuard unit (`wg-quick@wg0.service`) were not restarted in any run (measured, runs A, B and C).
- With the drop-in in section 7, the same run restarted none of the six RunOS units (measured, runs B and C). After the run, `needrestart -b` still listed containerd, dnsmasq, haproxy and kubelet as running an old library. This shows that the drop-in, and not a lack of work, stopped the restarts.
- Every run also restarted systemd-resolved and systemd-networkd, which RunOS depends on for name resolution and for the VM group bridges. In run C, 4 restarts of each by needrestart and 1 by the systemd package itself caused no failed name lookup in 2810 samples and no failed bridge check in 2811 samples (measured, run C). These two units keep the stock behaviour (section 7.2).
- The run removed both older kernels that were marked automatic, and installed the new kernel. The free space on `/boot` went from 680734720 to 736161792 bytes (measured, runs A, B and C).
- Decision: RunOS writes `/etc/needrestart/conf.d/50-runos.conf` with the content in section 7. All other services keep the stock needrestart behaviour, including its stock deferrals.

## 2. Platform

| Item | Value | Evidence |
|---|---|---|
| Ubuntu release | Ubuntu 24.04.5 LTS (noble) | read on the node |
| Running kernel | 6.8.0-142-generic | read on the node |
| unattended-upgrades | 2.9.1+nmu4ubuntu1 | read on the node |
| needrestart | 3.6-7ubuntu4.5 (4.6 was waiting, and the run installed it) | read on the node |
| apt | 2.8.4ubuntu0.1 | read on the node |
| Node agent | 1.9.1, the build that DEV served | read on the node |
| Kubernetes | kubelet, kubeadm and kubectl 1.35.9-1.1 in runs A and B; 1.36.5-1.1 in run C, because the DEV default changed between the runs | read on the node |
| containerd | 2.2.1-0ubuntu1~24.04.4 (Ubuntu package) | read on the node |
| haproxy | 2.8.5-1ubuntu3 | read on the node |
| dnsmasq | 2.90-2ubuntu0.4 | read on the node |
| libc6 before the run | 2.39-0ubuntu8.9 | read on the node |
| Machine | A KVM guest with 8 vCPUs and 14 GB RAM, Ubuntu 24.04 cloud image, `/boot` on its own 881 MB partition | read on the node |
| Cluster | One node that is control plane and worker, installed through the RunOS DEV install command | read on the node |

The cloud image already carries `needrestart` and `unattended-upgrades`. The RunOS install did not install or remove either package (read on the node: package list before and after the install).

The RunOS install holds nine packages: containerd, cri-tools, dnsmasq, haproxy, kubeadm, kubectl, kubelet, kubernetes-cni and wireguard-tools (read on the node: `apt-mark showhold`). unattended-upgrades does not upgrade a held package. A held service still uses shared libraries from packages that are not held, for example libc6.

## 3. Method

Each run used a fresh node: the test machine was reset to the same cloud image, and a new one-node cluster was installed through the RunOS DEV install command. All three nodes had the same package versions apart from Kubernetes, and the same list of waiting unattended upgrades (the `unattended-upgrade --dry-run -d` lists have the same checksum).

| Run | needrestart configuration | Extra on the node | Purpose |
|---|---|---|---|
| A | stock | none | the stock restart list |
| B | stock plus `50-runos.conf` | none | the restart list with the drop-in |
| C | stock plus `50-runos.conf` (the same file as run B) | one VM group bridge and a stand-in guest (section 5.5) | the effect of the remaining restarts on name resolution and on a VM group bridge |

Commands, in run order (all as root on the node):

```sh
# 1. Baseline (section 4). The RunOS install has already masked the five units.
apt-config dump | grep -E '^(Unattended-Upgrade|APT::Periodic|DPkg::Post-Invoke|APT::NeverAutoRemove|APT::VersionedKernelPackages)'
apt-mark showhold
apt-get update; apt-get -s dist-upgrade; unattended-upgrade --dry-run -d

# 2. Kernel removal candidates (section 6): two older kernels, marked automatic.
#    NEEDRESTART_SUSPEND stops the apt hook, so this step restarts nothing.
NEEDRESTART_SUSPEND=1 apt-get install -y --no-install-recommends \
  linux-image-6.8.0-136-generic linux-image-6.8.0-139-generic
apt-mark auto linux-image-6.8.0-136-generic linux-image-6.8.0-139-generic \
  linux-modules-6.8.0-136-generic linux-modules-6.8.0-139-generic

# 3. Runs B and C only: place the candidate drop-in (section 7).
install -m 0644 50-runos.conf /etc/needrestart/conf.d/50-runos.conf

# 4. Before capture, then unmask the five units. The timers are NOT started.
capture.sh before
systemctl unmask apt-daily.timer apt-daily-upgrade.timer apt-daily.service \
  apt-daily-upgrade.service unattended-upgrades.service

# 5. API probe: once per second, ends by itself after 30 minutes.
#    curl -sk -o /dev/null -m 2 -w '%{http_code}' https://127.0.0.1:6443/livez, and the same for
#    port 6446 (the haproxy proxy). The probe records the HTTP status, not the curl exit code.
#    A sample passes only when the status is 200; 000 (no connection) or any other status fails.
nohup probe.sh probe.txt &
#    Run C only: the name lookup probe and the bridge probe of section 5.5, every 0.2 s.
nohup dnsprobe.sh dns.txt 1500 &
nohup brprobe.sh br.txt 1500 &

# 6. The two services that the timers start. This is the unattended path.
systemctl start apt-daily.service
systemctl start --no-block apt-daily-upgrade.service   # then wait for ActiveState=inactive

# 7. After capture, then stop and mask again with the commands that node install uses.
capture.sh after
systemctl stop apt-daily.timer apt-daily-upgrade.timer apt-daily.service apt-daily-upgrade.service unattended-upgrades.service
systemctl mask apt-daily.timer apt-daily-upgrade.timer apt-daily.service apt-daily-upgrade.service unattended-upgrades.service
```

`capture.sh` records, for each of the six units, `systemctl show` with `MainPID`, `InvocationID`, `ActiveEnterTimestamp` and `NRestarts`. A changed `InvocationID` is a restart. It also records the `wg0` interface index, the containers from `crictl ps`, the pod restart counts, `needrestart -b`, the kernel packages, `df /boot` and `/var/run/reboot-required*`.

`needrestart -b` (batch mode) lists the services that run an old library and restarts nothing. Source read on the node: in batch mode, `/usr/sbin/needrestart` prints `NEEDRESTART-SVC:` for each service and skips the restart command.

No update or upgrade stamp existed in `/var/lib/apt/periodic/` before any run, so `apt.systemd.daily` ran both the update and the install step (read on the node).

## 4. Baseline

### 4.1 apt and unattended-upgrades configuration (read on the node)

```text
APT::Periodic::Update-Package-Lists "1";
APT::Periodic::Download-Upgradeable-Packages "0";
APT::Periodic::AutocleanInterval "0";
APT::Periodic::Unattended-Upgrade "1";
DPkg::Post-Invoke:: "test -x /usr/lib/needrestart/apt-pinvoke && /usr/lib/needrestart/apt-pinvoke -m u || true";
Unattended-Upgrade::Allowed-Origins:: "${distro_id}:${distro_codename}";
Unattended-Upgrade::Allowed-Origins:: "${distro_id}:${distro_codename}-security";
Unattended-Upgrade::Allowed-Origins:: "${distro_id}ESMApps:${distro_codename}-apps-security";
Unattended-Upgrade::Allowed-Origins:: "${distro_id}ESM:${distro_codename}-infra-security";
Unattended-Upgrade::DevRelease "auto";
APT::NeverAutoRemove:: "^linux-image-[a-z0-9]*$";
APT::NeverAutoRemove:: "^linux-image-[a-z0-9]*-[a-z0-9]*$";
APT::VersionedKernelPackages:: "linux-.*";
```

Cut: 3 `DPkg::Post-Invoke` lines for PackageKit and update-notifier, 4 other `NeverAutoRemove` and `VersionedKernelPackages` patterns. `Unattended-Upgrade::Package-Blacklist` is empty.

### 4.2 needrestart (read on the node)

- The apt hook `/etc/apt/apt.conf.d/99needrestart` runs `apt-pinvoke -m u` after every dpkg run. unattended-upgrades calls dpkg once per small package group, so needrestart printed a result 47 times in each of runs A, B and C.
- `-m u` is the Ubuntu mode. In `/usr/sbin/needrestart`, the Ubuntu mode sets the restart mode to `a` (restart automatically) only when no configuration sets `$nrconf{restart}` or `$nrconf{ui}`. If a drop-in sets either key, the Ubuntu mode is turned off. The drop-in in section 7 sets neither key.
- The environment variable `NEEDRESTART_MODE` overrides the restart mode. `NEEDRESTART_SUSPEND` makes the hook exit without a check.
- `needrestart.conf` reads every `/etc/needrestart/conf.d/*.conf` file as Perl, in sorted order, after the stock settings.
- The stock `$nrconf{override_rc}` hash excludes dbus, display managers, network managers (`^network`, `^NetworkManager` and others), gettys, `user@`, docker, libvirt, the apt services, cloud-init and `systemd-logind`. It has no entry for kubelet, containerd, haproxy, dnsmasq, wg-quick or runos.
- needrestart never restarts the unit that called it. In every run it deferred `apt-daily-upgrade.service` for this reason.
- In run C, after the systemd package update, a `systemctl` call from `apt-daily-upgrade.service` re-executed systemd (PID 1) during the libpcre2-8-0 install (journal: "Reexecuting requested from client ... (unit apt-daily-upgrade.service)"). The source of that call (needrestart or a maintainer script) is unverified.

### 4.2a Name resolution on a RunOS node (read on the node)

- RunOS writes `DNS=` with the node's WireGuard address into `/etc/systemd/resolved.conf`. dnsmasq on the node answers at that address.
- RunOS points `/etc/resolv.conf` at `/run/systemd/resolve/resolv.conf` (the systemd-resolved "uplink" file), not at the stub file. `resolvectl status` reports `resolv.conf mode: uplink`. The RunOS uninstall puts the stub link back (`commons/uninstall.go`).
- So the libc resolver, the Go resolver of the node agent, apt and kubelet send queries straight to dnsmasq. They do not use the systemd-resolved stub at 127.0.0.53. systemd-resolved owns the content of `/run/systemd/resolve/resolv.conf`.

### 4.3 Library links (read on the node)

| Binary | Link type | Packages of the mapped libraries of the running process |
|---|---|---|
| `/usr/bin/kubelet` | dynamic | libc6, libcap2, libnss-systemd |
| `/usr/bin/containerd` | dynamic | libc6 |
| `/usr/bin/containerd-shim-runc-v2` | static | none |
| `/usr/sbin/runc` | dynamic | libc6 (runc runs per container, not as a service) |
| `/usr/sbin/haproxy` | dynamic | libc6, libssl3t64, libcap2, libcrypt1, libgcc-s1, libgcrypt20, libgpg-error0, liblua5.4-0, liblz4-1, liblzma5, libpcre2-8-0, libsystemd0, libzstd1 |
| `/usr/sbin/dnsmasq` | dynamic | libc6, libdbus-1-3, libgmp10, libhogweed6t64, libidn2-0, libjansson4, libnettle8t64, libnftables1, libsystemd0, liblzma5 and 11 more |
| `/usr/local/bin/runos` (node agent) | static | none |
| `wg-quick@wg0.service` | oneshot unit, no running process | none |

### 4.4 Coverage: a waiting security update for a mapped library

| Unit | Waiting update for a mapped library | Path |
|---|---|---|
| kubelet | libc6 2.39-0ubuntu8.9 to 2.39-0ubuntu8.12, libnss-systemd | natural |
| containerd | libc6 | natural |
| haproxy | libc6, libssl3t64, libsystemd0, liblzma5, libpcre2-8-0 | natural |
| dnsmasq | libc6, libsystemd0, liblzma5 | natural |
| wg-quick@wg0 | not applicable: no process | natural |
| runos | not applicable: static binary | natural |

Every update in this table was in the `unattended-upgrade --dry-run -d` list, so it came from an allowed origin. No package was downgraded. Every run used the node as installed.

## 5. Runs A, B and C

### 5.1 Restart list of the six RunOS units

| Unit | Run A: stock configuration | Runs B and C: with `50-runos.conf` |
|---|---|---|
| `kubelet.service` | restarted 2 times by needrestart, plus 1 failed start and 1 automatic start by systemd | not restarted; still on the old library after the run |
| `containerd.service` | restarted 1 time | not restarted; still on the old library after the run |
| `haproxy.service` | restarted 5 times | not restarted; still on the old library after the run |
| `dnsmasq.service` | restarted 3 times | not restarted; still on the old library after the run |
| `wg-quick@wg0.service` | not restarted (`wg0` interface index unchanged) | not restarted (`wg0` interface index unchanged) |
| `runos.service` | not restarted | not restarted |

Evidence: the `InvocationID` of each unit before and after the run, the needrestart lines in `unattended-upgrades-dpkg.log`, and the unit journal. In runs B and C, the `systemctl show` output of the six units was identical before and after the run, and the journal had no stop or start line for them.

### 5.2 Other units that needrestart restarted (sweep)

Run A restarted, in addition: cron, multipathd, packagekit, polkit, qemu-guest-agent, rsyslog, ssh, systemd-journald, systemd-networkd, systemd-resolved, systemd-timesyncd, systemd-udevd and udisks2. Runs B and C restarted the same additional units (run C also fwupd), and no RunOS unit.

needrestart restarted systemd-resolved and systemd-networkd 4 times each in every run. In run C these were the dpkg runs that installed libc6, libpcre2-8-0, libssl3t64 and liblzma5. In run C, the systemd package's own maintainer scripts restarted both units once more during the systemd 255.4-1ubuntu8.18 install (journal 08:21:05 and 08:21:10; the needrestart output of that dpkg run does not name them). A needrestart drop-in cannot stop that second kind of restart. The run A and run B captures did not include the journal of these two units, so the package restart is measured in run C only.

All runs deferred: apt-daily-upgrade, dbus, getty@tty1, serial-getty@ttyS0, systemd-logind and ModemManager. needrestart deferred these units because of the stock `override_rc` entries or because the unit called needrestart. After the run, `needrestart -b` still listed dbus, getty@tty1, serial-getty@ttyS0 and systemd-logind as running an old library.

The restart of `ssh.service` refused one new SSH connection for a short time during run A. Open SSH sessions stayed open. Section 5.5 gives the effect of the systemd-resolved and systemd-networkd restarts.

### 5.3 Workloads and the API probe

| Check | Run A | Run B | Run C |
|---|---|---|---|
| Pod restart counts (10 kube-system pods) | all 0 after the run | all 0 after the run | all 0 after the run |
| Containers (`crictl ps`) | the same 10 container ids before and after | the same | the same |
| Probe of the API server, port 6443 | 0 failed reads of 569 | 0 failed reads of 560 | 0 failed reads of 603 |
| Probe of the haproxy proxy, port 6446 | 1 failed read of 569 | 0 failed reads of 560 | 0 failed reads of 603 |
| Elapsed time of `apt-daily-upgrade.service` (ExecMainStart to ExecMainExit) | 8 min 32 s | 8 min 25 s | 9 min 6 s |

In run A, haproxy restarted at 06:21:26, 06:22:01, 06:23:12, 06:24:14 and 06:25:30. The proxy probe recorded one failed sample, status 000, at 06:23:12. The other four restarts fell between samples or caused no failed read. The probe reads once per second, so it can miss a gap that is shorter than one second, and the result does not show how long the proxy was down at each restart.

### 5.4 Log excerpts

Run A, the first needrestart run after the libc6 install (`unattended-upgrades-dpkg.log`):

```text
Setting up libc-dev-bin (2.39-0ubuntu8.12) ...
Setting up libc-devtools (2.39-0ubuntu8.12) ...
Setting up libc6-dev:amd64 (2.39-0ubuntu8.12) ...
Processing triggers for man-db (2.12.0-4build2) ...

Running kernel seems to be up-to-date.

Restarting services...
 systemctl restart containerd.service cron.service dnsmasq.service haproxy.service kubelet.service multipathd.service packagekit.service polkit.service qemu-guest-agent.service rsyslog.service ssh.service systemd-journald.service systemd-networkd.service systemd-resolved.service systemd-timesyncd.service systemd-udevd.service udisks2.service

Service restarts being deferred:
 systemctl restart ModemManager.service
 systemctl restart apt-daily-upgrade.service
 /etc/needrestart/restart.d/dbus.service
 systemctl restart getty@tty1.service
 systemctl restart serial-getty@ttyS0.service
 systemctl restart systemd-logind.service

No containers need to be restarted.
```

Run A, the kubelet journal at that restart:

```text
06:21:26 systemd[1]: Stopping containerd.service - containerd container runtime...
06:21:26 systemd[1]: Stopping kubelet.service - kubelet: The Kubernetes Node Agent...
06:21:26 systemd[1]: Started kubelet.service - kubelet: The Kubernetes Node Agent.
06:21:27 kubelet[...]: "command failed" err="failed to run Kubelet: validate service connection: validate CRI v1 runtime API for endpoint \"unix:///var/run/containerd/containerd.sock\": rpc error: ...
06:21:27 systemd[1]: kubelet.service: Main process exited, code=exited, status=1/FAILURE
06:21:27 systemd[1]: Started containerd.service - containerd container runtime.
06:21:37 systemd[1]: kubelet.service: Scheduled restart job, restart counter is at 1.
06:21:37 systemd[1]: Started kubelet.service - kubelet: The Kubernetes Node Agent.
```

Cut: the dnsmasq and haproxy lines, the `Stopped` and `Deactivated` lines, and 40 containerd lines about the `containerd-shim` processes. Those lines say that the shim processes kept running while containerd restarted, so the containers kept running.

Run B, a needrestart run with the drop-in:

```text
Restarting services...

Service restarts being deferred:
 systemctl restart apt-daily-upgrade.service
 systemctl restart containerd.service
 /etc/needrestart/restart.d/dbus.service
 systemctl restart dnsmasq.service
 systemctl restart getty@tty1.service
 systemctl restart haproxy.service
 systemctl restart kubelet.service
 systemctl restart serial-getty@ttyS0.service
 systemctl restart systemd-logind.service

No containers need to be restarted.
```

Run B, `needrestart -b` after the run. This is the proof that run B tested the drop-in:

```text
NEEDRESTART-VER: 3.6
NEEDRESTART-KCUR: 6.8.0-142-generic
NEEDRESTART-KEXP: 6.8.0-151-generic
NEEDRESTART-KSTA: 3
NEEDRESTART-SVC: containerd.service
NEEDRESTART-SVC: dbus.service
NEEDRESTART-SVC: dnsmasq.service
NEEDRESTART-SVC: getty@tty1.service
NEEDRESTART-SVC: haproxy.service
NEEDRESTART-SVC: kubelet.service
NEEDRESTART-SVC: serial-getty@ttyS0.service
NEEDRESTART-SVC: systemd-logind.service
```

Cut: 2 `NEEDRESTART-SESS` lines for the SSH session of the test user. Before each run, `needrestart -b` listed no service.

### 5.5 Name resolution and a VM group bridge across the restarts (run C)

RunOS depends on systemd-resolved for name resolution (section 4.2a) and on systemd-networkd for the VM group bridges. RunOS writes each VM group bridge as `90-rvg<gid>.netdev` and `90-rvg<gid>.network` in `/etc/systemd/network/`. Run C added these checks.

Test bridge, in the documented shape of node script 076-vm-group-bridge (the documentation addresses are placeholders):

```ini
# /etc/systemd/network/90-rvg9.netdev
[NetDev]
Name=rvg9
Kind=bridge

# /etc/systemd/network/90-rvg9.network
[Match]
Name=rvg9

[Network]
Address=192.0.2.1/24
IPv4ProxyARP=yes
ConfigureWithoutCarrier=yes
```

A stand-in guest: a veth pair, one end `vrvg9` enslaved to `rvg9` with `ip link set vrvg9 master rvg9` (as the bridge CNI plugin does, so networkd does not manage it), the other end in a network namespace with 192.0.2.10/24.

Probes, every 0.2 s, each line with a millisecond time stamp:

- **Name lookup**: `getent ahostsv4` for the Nodeward host name of the node agent configuration and for `pkgs.k8s.io`. This is the libc path that apt, kubelet and the node agent use. A sample passes only when getent prints an IPv4 address for both names.
- **Bridge**: `ping -c1 -W1 192.0.2.10` through the bridge, the address 192.0.2.1/24 present on `rvg9`, and `vrvg9` still enslaved to `rvg9`. A sample passes only when all three hold.
- **State before and after**: `resolvectl status`, the target and nameserver of `/etc/resolv.conf`, `ip -br addr`, `bridge link`, and `InvocationID` of both units.

Results:

| Step | systemd-resolved restarts | systemd-networkd restarts | Failed lookup samples | Failed bridge samples |
|---|---|---|---|---|
| Restarts by hand before run C: resolved alone, networkd alone, then both in one `systemctl restart` (as needrestart does) | 2 | 2 | 0 of 531 | 0 of 533 |
| Run C (unattended run with `50-runos.conf`) | 5 (4 by needrestart, 1 by the systemd package) | 5 (4 by needrestart, 1 by the systemd package) | 0 of 2810 | 0 of 2811 |

- The `InvocationID` of both units changed at each restart by hand, so the restarts happened.
- `resolvectl status` was identical before and after each step (same checksum). `/etc/resolv.conf` named the same nameserver throughout.
- `rvg9` kept 192.0.2.1/24, and `vrvg9` stayed enslaved and in the forwarding state, after each step.
- The node agent journal had no warning or error line during run C.

## 6. Kernels and /boot

Measured in runs A, B and C, with the same result.

| | Before the run | After the run |
|---|---|---|
| Kernel images | 6.8.0-136 (automatic), 6.8.0-139 (automatic), 6.8.0-142 (running) | 6.8.0-142 (running), 6.8.0-151 (new) |
| `/boot` free space | 680734720 bytes (650M) | 736161792 bytes (703M) |
| `/var/run/reboot-required` | present (from the kernel preparation step) | present; `reboot-required.pkgs` adds libc6 and linux-image-6.8.0-151-generic |

- The kernels 6.8.0-136 and 6.8.0-139 were installed by hand for this test and marked automatic. They stand for kernels that earlier updates left behind. A fresh node from the cloud image had one kernel and 756M free on `/boot`.
- unattended-upgrades removed 6.8.0-136 before the upgrade and 6.8.0-139 after the new kernel was installed (`unattended-upgrades.log`: "Packages that were successfully auto-removed"). It kept the running kernel. The removed packages stay in state `rc` (configuration files only).
- The run installed `linux-image-6.8.0-151-generic` through `linux-image-virtual`. The node did not reboot. needrestart reported the kernel as pending (`NEEDRESTART-KSTA: 3`).

## 7. Decision

### 7.1 Drop-in content

RunOS writes `/etc/needrestart/conf.d/50-runos.conf`, mode 0644, owner root. Runs B and C used this exact content:

```perl
# Managed by RunOS. Do not edit: RunOS rewrites this file.
# needrestart must not restart the services that RunOS runs on this node.
# A patched library reaches these services at the next node reboot or RunOS restart.
$nrconf{override_rc}{qr(^kubelet\.service$)} = 0;
$nrconf{override_rc}{qr(^containerd\.service$)} = 0;
$nrconf{override_rc}{qr(^haproxy\.service$)} = 0;
$nrconf{override_rc}{qr(^dnsmasq\.service$)} = 0;
$nrconf{override_rc}{qr(^wg-quick@.+\.service$)} = 0;
$nrconf{override_rc}{qr(^runos\.service$)} = 0;
```

Rules for the file:

- The first line is the RunOS ownership marker. The story that owns the classifier can change the text of that line. A comment line does not change what needrestart does.
- The file adds entries to the stock `override_rc` hash. It must not assign a new hash (`$nrconf{override_rc} = {...}`), because that removes the stock exclusions, for example dbus and systemd-logind.
- The file must not set `$nrconf{restart}` or `$nrconf{ui}`. Either key turns off the Ubuntu mode, and the other services then stop getting their restarts.
- Each pattern is anchored, so a unit such as `kubelet-foo.service` keeps the stock behaviour.

### 7.2 Restart policy, one sentence per service

- **kubelet**: needrestart never restarts kubelet, because a restart in the same command as containerd failed once and a kubelet restart belongs to a RunOS maintenance step.
- **containerd**: needrestart never restarts containerd, because a containerd restart stops the kubelet connection to the runtime, and RunOS restarts it only in its own maintenance steps.
- **haproxy**: needrestart never restarts haproxy, because haproxy is the local Kubernetes API proxy on port 6446, run A restarted it five times, and one of those restarts gave a failed proxy read.
- **dnsmasq**: needrestart never restarts dnsmasq, because the node DNS forwarder that RunOS configures must not restart outside a RunOS step.
- **wg-quick@ (WireGuard)**: needrestart never restarts a wg-quick unit, because a wg-quick restart deletes and re-creates the `wg0` interface and cuts the node from the cluster for that time (needrestart did not select it in any run, the entry is a guard, and the interface effect of a restart is unverified here).
- **runos (node agent)**: needrestart never restarts the node agent, because only RunOS updates and restarts its own agent (the binary is static, needrestart did not select it in any run, and the entry is a guard).
- **systemd-resolved**: keeps the stock needrestart behaviour, because RunOS lookups go straight to dnsmasq, 5 restarts in run C gave no failed lookup, and the systemd package restarts it on its own update whatever needrestart does.
- **systemd-networkd**: keeps the stock needrestart behaviour, because 5 restarts in run C, and 2 more by hand before run C, left the VM group bridge address and port in place with no failed check, and the systemd package restarts it on its own update whatever needrestart does.
- **Every other service**: keeps the stock Ubuntu needrestart policy, including its stock deferrals (dbus, systemd-logind, the gettys and the unit that runs needrestart), so a patched library reaches it at the restart unless the stock policy defers it, and the runs showed no effect of these restarts on the RunOS units or on the API probes.

## 8. Consequences

- After an unattended run with the drop-in, kubelet, containerd, haproxy and dnsmasq continue to run the old library until the node reboots or RunOS restarts them (measured, run B: `needrestart -b` lists them). A security fix in libc6 or libssl3t64 is therefore not active in these services until then.
- Ubuntu lists libc6 in `/var/run/reboot-required.pkgs` after a libc6 update (measured). RunOS shows the node as "Reboot pending" with libc6 among the trigger packages (read through the RunOS node maintenance read after run B). RunOS does not show which services run an old library.
- unattended-upgrades removes older kernels that are marked automatic (measured). A node keeps the running kernel and the newest kernel.
- `apt-daily-upgrade.service` ran for 8 min 25 s to 9 min 6 s on a node with about 100 waiting packages (measured: service elapsed time). This is not a measurement of how long the run holds the dpkg lock. The dpkg log of each run has more than 90 separate sessions, and the lock may be free between them (unverified). The lock occupancy is unverified. A run on a node that is up to date is shorter (unverified).

## 9. Not verified

- Ubuntu 22.04 and any release other than 24.04.5: NOT RUN, because the test machine image is 24.04.
- A real GPU node and GPU driver packages: NOT RUN, because the test machine has no GPU.
- A node with storage or virtualization services on the host (LINSTOR, KubeVirt, iSCSI): NOT RUN. The sweep found no restart of `iscsid` or `open-iscsi` on this node, where they were inactive.
- A cluster with more than one control plane: NOT RUN. The result for each unit applies per node.
- A small `/boot` partition that is too full for a new kernel: NOT RUN. `/boot` had 650M free.
- An unattended run that starts from the timers: NOT RUN. Every run started the two services by hand. The services are the units that the timers start.
- An update of a held package itself (for example a new containerd): NOT RUN. Held packages are not upgraded by unattended-upgrades.
- The node agent restart path: needrestart never selected `runos.service` in this measurement. A future dynamically linked agent is unverified.
- The run duration on a node that is up to date: unverified.
- How long the unattended run holds the dpkg lock, and the gaps between its dpkg calls: unverified. The capture has no lock timestamps.
- The VM group bridge in run C was built from the documented shape of node script 076-vm-group-bridge, not from the script text. A bridge with a real KubeVirt guest and the `runos-pool` attachment: NOT RUN.
- A name lookup gap or a bridge gap shorter than the 0.2 s probe interval: not measurable with these probes. An API gap shorter than the 1 s probe interval: the same.
- A node where `/etc/resolv.conf` points at the systemd-resolved stub: NOT RUN. RunOS nodes use the uplink file (section 4.2a).
- Run C ran on Kubernetes 1.36.5. Runs A and B ran on 1.35.9.
