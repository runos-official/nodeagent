# needrestart and unattended-upgrades on a RunOS node: measurement and restart policy

Measured on 2026-12-01. This document records what an Ubuntu unattended security install does to the services that RunOS runs on a node. It also states the needrestart drop-in that RunOS writes and the restart policy for each service.

Evidence classes used below:

- **measured (run A)** or **measured (run B)**: recorded on the node during that run.
- **read on the node**: read from a file or command on the node, with no run.
- **unverified**: not measured. Section 9 lists each one.

## 1. Summary

- With the stock Ubuntu 24.04 configuration, one unattended run restarted containerd once, kubelet twice, haproxy five times and dnsmasq three times (measured, run A). One kubelet start also failed, because kubelet started before the containerd socket was ready. systemd started it again 10 seconds later.
- The node agent (`runos.service`) and the WireGuard unit (`wg-quick@wg0.service`) were not restarted in either run (measured, runs A and B).
- With the drop-in in section 7, the same run restarted none of the six RunOS units (measured, run B). After the run, `needrestart -b` still listed containerd, dnsmasq, haproxy and kubelet as running an old library. This proves that the drop-in stopped the restarts.
- The run removed both older kernels that were marked automatic, and installed the new kernel. The free space on `/boot` went from 680734720 to 736161792 bytes (measured, runs A and B).
- Decision: RunOS writes `/etc/needrestart/conf.d/50-runos.conf` with the content in section 7. All other services keep the stock needrestart behaviour.

## 2. Platform

| Item | Value | Evidence |
|---|---|---|
| Ubuntu release | Ubuntu 24.04.5 LTS (noble) | read on the node |
| Running kernel | 6.8.0-142-generic | read on the node |
| unattended-upgrades | 2.9.1+nmu4ubuntu1 | read on the node |
| needrestart | 3.6-7ubuntu4.5 (4.6 was waiting, and the run installed it) | read on the node |
| apt | 2.8.4ubuntu0.1 | read on the node |
| Node agent | 1.9.1, the build that DEV served | read on the node |
| Kubernetes | kubelet, kubeadm and kubectl 1.35.9-1.1 | read on the node |
| containerd | 2.2.1-0ubuntu1~24.04.4 (Ubuntu package) | read on the node |
| haproxy | 2.8.5-1ubuntu3 | read on the node |
| dnsmasq | 2.90-2ubuntu0.4 | read on the node |
| libc6 before the run | 2.39-0ubuntu8.9 | read on the node |
| Machine | A KVM guest with 8 vCPUs and 14 GB RAM, Ubuntu 24.04 cloud image, `/boot` on its own 881 MB partition | read on the node |
| Cluster | One node that is control plane and worker, installed through the RunOS DEV install command | read on the node |

The cloud image already carries `needrestart` and `unattended-upgrades`. The RunOS install did not install or remove either package (read on the node: package list before and after the install).

The RunOS install holds nine packages: containerd, cri-tools, dnsmasq, haproxy, kubeadm, kubectl, kubelet, kubernetes-cni and wireguard-tools (read on the node: `apt-mark showhold`). unattended-upgrades does not upgrade a held package. A held service still uses shared libraries from packages that are not held, for example libc6.

## 3. Method

Each run used a fresh node: the test machine was reset to the same cloud image, and a new one-node cluster was installed through the RunOS DEV install command. Both nodes had the same package versions and the same list of waiting unattended upgrades (the `unattended-upgrade --dry-run -d` lists have the same checksum).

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

# 3. Run B only: place the candidate drop-in (section 7).
install -m 0644 50-runos.conf /etc/needrestart/conf.d/50-runos.conf

# 4. Before capture, then unmask the five units. The timers are NOT started.
capture.sh before
systemctl unmask apt-daily.timer apt-daily-upgrade.timer apt-daily.service \
  apt-daily-upgrade.service unattended-upgrades.service

# 5. API probe: once per second, ends by itself after 30 minutes.
#    curl -sk https://127.0.0.1:6443/livez and https://127.0.0.1:6446/livez (the haproxy proxy)
nohup probe.sh probe.txt &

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

No update or upgrade stamp existed in `/var/lib/apt/periodic/` before either run, so `apt.systemd.daily` ran both the update and the install step (read on the node).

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

- The apt hook `/etc/apt/apt.conf.d/99needrestart` runs `apt-pinvoke -m u` after every dpkg run. unattended-upgrades calls dpkg once per small package group, so needrestart printed a result 47 times in run A and 47 times in run B.
- `-m u` is the Ubuntu mode. In `/usr/sbin/needrestart`, the Ubuntu mode sets the restart mode to `a` (restart automatically) only when no configuration sets `$nrconf{restart}` or `$nrconf{ui}`. If a drop-in sets either key, the Ubuntu mode is turned off. The drop-in in section 7 sets neither key.
- The environment variable `NEEDRESTART_MODE` overrides the restart mode. `NEEDRESTART_SUSPEND` makes the hook exit without a check.
- `needrestart.conf` reads every `/etc/needrestart/conf.d/*.conf` file as Perl, in sorted order, after the stock settings.
- The stock `$nrconf{override_rc}` hash excludes dbus, display managers, network managers (`^network`, `^NetworkManager` and others), gettys, `user@`, docker, libvirt, the apt services, cloud-init and `systemd-logind`. It has no entry for kubelet, containerd, haproxy, dnsmasq, wg-quick or runos.
- needrestart never restarts the unit that called it. In both runs it deferred `apt-daily-upgrade.service` for this reason.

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

Every update in this table was in the `unattended-upgrade --dry-run -d` list, so it came from an allowed origin. No package was downgraded. Both runs used the node as installed.

## 5. Run A and run B

### 5.1 Restart list of the six RunOS units

| Unit | Run A: stock configuration | Run B: with `50-runos.conf` |
|---|---|---|
| `kubelet.service` | restarted 2 times by needrestart, plus 1 failed start and 1 automatic start by systemd | not restarted; still on the old library after the run |
| `containerd.service` | restarted 1 time | not restarted; still on the old library after the run |
| `haproxy.service` | restarted 5 times | not restarted; still on the old library after the run |
| `dnsmasq.service` | restarted 3 times | not restarted; still on the old library after the run |
| `wg-quick@wg0.service` | not restarted (`wg0` interface index unchanged) | not restarted (`wg0` interface index unchanged) |
| `runos.service` | not restarted | not restarted |

Evidence: the `InvocationID` of each unit before and after the run, the needrestart lines in `unattended-upgrades-dpkg.log`, and the unit journal. In run B, the `systemctl show` output of the six units was identical before and after the run, and the journal had no stop or start line for them.

### 5.2 Other units that needrestart restarted (sweep)

Run A restarted, in addition: cron, multipathd, packagekit, polkit, qemu-guest-agent, rsyslog, ssh, systemd-journald, systemd-networkd, systemd-resolved, systemd-timesyncd, systemd-udevd and udisks2.

Run B restarted the same additional units, and no RunOS unit.

Both runs deferred: apt-daily-upgrade, dbus, getty@tty1, serial-getty@ttyS0, systemd-logind and ModemManager. needrestart deferred these units because of the stock `override_rc` entries or because the unit called needrestart.

The restart of `ssh.service` refused one new SSH connection for a short time during run A. Open SSH sessions stayed open. The restarts of systemd-networkd and systemd-resolved did not change the `wg0` interface and caused no failed probe on the API port (measured, runs A and B).

### 5.3 Workloads and the API probe

| Check | Run A | Run B |
|---|---|---|
| Pod restart counts (10 kube-system pods) | all 0 after the run | all 0 after the run |
| Containers (`crictl ps`) | the same 10 container ids before and after | the same 10 container ids before and after |
| Probe of the API server, port 6443 | 0 failed reads of 569 | 0 failed reads of 560 |
| Probe of the haproxy proxy, port 6446 | 1 failed read of 569 (06:23:12, at a haproxy restart) | 0 failed reads of 560 |
| Duration of `apt-daily-upgrade.service` | 8 min 32 s | 8 min 25 s |

The probe reads once per second, so it can miss a gap that is shorter than one second.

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

## 6. Kernels and /boot

Measured in run A and again in run B, with the same result.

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

RunOS writes `/etc/needrestart/conf.d/50-runos.conf`, mode 0644, owner root. Run B used this exact content:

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
- **haproxy**: needrestart never restarts haproxy, because each restart drops the local Kubernetes API proxy on port 6446, and run A restarted it five times.
- **dnsmasq**: needrestart never restarts dnsmasq, because the node DNS forwarder that RunOS configures must not restart outside a RunOS step.
- **wg-quick@ (WireGuard)**: needrestart never restarts a wg-quick unit, because a wg-quick restart deletes and re-creates the `wg0` interface and cuts the node from the cluster for that time (needrestart did not select it in either run, the entry is a guard, and the interface effect of a restart is unverified here).
- **runos (node agent)**: needrestart never restarts the node agent, because only RunOS updates and restarts its own agent (the binary is static, needrestart did not select it in either run, and the entry is a guard).
- **Every other service**: keeps the stock Ubuntu needrestart behaviour, so a patched library reaches it at once, and both runs show no effect of these restarts on the RunOS units or on the API.

## 8. Consequences

- After an unattended run with the drop-in, kubelet, containerd, haproxy and dnsmasq continue to run the old library until the node reboots or RunOS restarts them (measured, run B: `needrestart -b` lists them). A security fix in libc6 or libssl3t64 is therefore not active in these services until then.
- Ubuntu lists libc6 in `/var/run/reboot-required.pkgs` after a libc6 update (measured). RunOS shows the node as "Reboot pending" with libc6 among the trigger packages (read through the RunOS node maintenance read after run B). RunOS does not show which services run an old library.
- unattended-upgrades removes older kernels that are marked automatic (measured). A node keeps the running kernel and the newest kernel.
- The unattended run takes the dpkg lock for about 8.5 minutes on a node with about 100 waiting packages (measured). A run on a node that is up to date is shorter (unverified).

## 9. Not verified

- Ubuntu 22.04 and any release other than 24.04.5: NOT RUN, because the test machine image is 24.04.
- A real GPU node and GPU driver packages: NOT RUN, because the test machine has no GPU.
- A node with storage or virtualization services on the host (LINSTOR, KubeVirt, iSCSI): NOT RUN. The sweep found no restart of `iscsid` or `open-iscsi` on this node, where they were inactive.
- A cluster with more than one control plane: NOT RUN. The result for each unit applies per node.
- A small `/boot` partition that is too full for a new kernel: NOT RUN. `/boot` had 650M free.
- An unattended run that starts from the timers: NOT RUN. Both runs started the two services by hand. The services are the units that the timers start.
- An update of a held package itself (for example a new containerd): NOT RUN. Held packages are not upgraded by unattended-upgrades.
- The node agent restart path: needrestart never selected `runos.service` in this measurement. A future dynamically linked agent is unverified.
- The run duration on a node that is up to date: unverified.
