# Changelog

All notable changes to the RunOS node agent are documented here. The format
follows [Keep a Changelog](https://keepachangelog.com/en/1.1.0/) and the project
uses [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

The release pipeline extracts the section matching the pushed tag (`## vX.Y.Z`)
as the GitHub release notes, so every released version needs a section here.

## v1.10.3

### Fixed

- A renewed node certificate reaches the open connection to RunOS without a restart of the agent. Before, the connection stayed on the old certificate until something else ended it. The agent now opens a second connection with the new certificate and uses it once RunOS answers on it. Until then the old one works on, so a certificate that is refused costs nothing. The agent moves only while no instruction and no terminal session runs. `runos certificate renew` no longer asks for a restart, and `restartRequired` in its `--json` output is now `false`.

## v1.10.2

### Added

- `runos maintenance haproxy` updates haproxy to the newest version of the same release line, for example from 2.8.5 to 2.8.30. Ubuntu ships security updates of haproxy also as a new upstream version, and `runos maintenance packages` never installs those. The command restarts haproxy, so the path of the node to the Kubernetes API is away for some seconds. When the new version does not start or no API server answers through it, the command puts the version from before back. It keeps the package from before in `/var/lib/runos/haproxy-previous`.

### Fixed

- `runos install` and `runos install k8s` refuse to run on a node that is already part of a cluster. Before, a second run reset Kubernetes on the node, and on the first control plane it also removed the etcd data, without a question. The refusal names the ways on: `sudo runos install wireguard` repairs the VPN only, and for a wanted new install you delete the node in RunOS first and use a new join command. An install that failed before the node became ready can still be repeated. When RunOS refuses because the node was ready once, the mark of an incomplete install ends, so automatic security updates can be turned on again. Four help texts that named `sudo runos install` for a running node are corrected.
- The first control plane repeats the report that it made the cluster until RunOS has it, up to 24 times with 5 seconds between them, and again before the next report. When a later step of the install fails while that report is missing, the agent does not report the failure either. Before, the report was sent once. When it was lost and a later step failed, a waiting control plane could make a second cluster with the same id.
- A Helm install that finds an operation in progress on the same release waits up to one minute for its end and then runs. After that minute it fails with the name of the release, the state and the start of the operation, and the time from which a new try removes the lock. A lock that a stopped Helm left behind is removed 12 minutes after its start, and the install goes on; the objects of the release stay. The agent runs one Helm operation on a release at a time. Before, a retry of an install failed with `another operation (install/upgrade/rollback) is in progress`, and nothing on the platform could clear it.
- The agent runs `kubectl` for an instruction and for a manifest with a fixed environment. Preferences in the environment of the agent or in a home folder on the node no longer change the options of such a request. The proxy settings of the node still apply, and the cache of `kubectl` is in `/run/runos/kubectl-cache`.
- `runos preflight`, which the install command of a node runs first, refuses a node without `pgrep` and names the command that installs it (package `procps`). Ubuntu normally has it. Before, the check for a running package job found nothing on such a node and passed, and a later Kubernetes upgrade could not tell whether a package job runs.
- `runos preflight` sees every running package job, also unattended-upgrades between two packages, and waits up to 10 minutes for its end. Then it refuses and names the lock file or the process. Before, it tested another kind of lock than apt and dpkg take, so it passed while they held theirs, and it refused at once when it saw an `apt-get`, `apt` or `dpkg` process. It shows the wait on the terminal. An install that nobody watches, for example in cloud-init, now stops when an update of the machine takes longer than that, and nothing starts it again; `RUNOS_PREFLIGHT_SKIP=package-locks` leaves this check out. The check for a pending reboot now runs after the wait, so a new machine whose first update needs a reboot is refused until it has rebooted. The preflight also refuses when `pgrep` itself fails, which it read as no process before.
- `runos uninstall`, also when a node delete starts it, waits up to 30 minutes for a running package update, such as unattended-upgrades, and then removes the packages. Before, it waited 2 minutes, and the packages also stayed held, so Kubernetes and containerd remained installed after the reboot. It never stops the update. During this wait the machine keeps its network and DNS, so the update can still download. When the update still runs 60 seconds after the uninstall request of a node delete, the agent answers with an error, so the teardown record of the node says that the uninstall is partial so far and names the remedy: `sudo runos uninstall --yes` on the machine. The agent keeps its connection open for that answer, although the control plane no longer answers the heartbeats of a deleted node. An uninstall during an update now also removes the RunOS automatic security policy, once the update has ended.
- `runos uninstall` no longer reports a partial uninstall only because `kubeadm reset` reached its limit of 120 seconds, which happens on a node with many pods. When the reset was cut off while it cleaned up the machine, the uninstall removes the rest itself, and it reports success only when no kubelet and no process of a pod runs any more and the folders are gone. A reset that is cut off earlier, that could not take the etcd member of the node out of the cluster, or that fails in another way, still makes the uninstall partial. The limit stays.
- When a node delete asks for the uninstall and the agent answers with an error, the answer now also says whether that uninstall can still run. RunOS can then accept a new delete of a node whose uninstall never started. When the start of the uninstall fails, the agent then also prevents a later start, or says that it cannot.
- A Kubernetes upgrade refuses, before any change, when the node cannot tell whether it is a control plane: the API server manifest cannot be read, or it is missing while other files of a control plane are there, for example after an upgrade that was cut off. Before, it upgraded such a node as a worker, without the etcd snapshot. It also refuses when RunOS names the node as the first control plane and no file of a control plane is there. The message names the missing file, and a kubeadm backup only when it has the version that the API server ran last, which is the version in the controller manager manifest.
- A Kubernetes upgrade refuses, before any change, when dpkg cannot read its package database. When the database becomes unreadable during the upgrade, the failure message says that kubeadm, kubelet and kubectl may be unheld. Before, the hold of the packages was skipped and reported as done.
- A patch facts report that a local command asks for (`runos install`, `runos maintenance packages`, `runos maintenance auto-security on|off`) leaves within seconds also in the first minutes after an agent start. Before, the agent read the request only at its start and after its first scheduled pass, which can be 15 minutes later.
- The node event of a failed install command names the last install status in plain words. Before, a failure that the agent could not classify printed the whole shell command in the event. The command stays in `/var/log/runos.log`. A failure because another process holds the dpkg database lock now reads as a held package lock (`NA_APT_LOCK`) and no longer as missing privileges.
- A heartbeat no longer waits for the external IP lookup. The lookup runs beside the heartbeat, and the heartbeat carries the last known address. Before, a lookup provider that hung held each heartbeat back by up to 5 seconds, and by up to 15 seconds with three of them. While the agent knows no address yet, a heartbeat waits at most 2 seconds.
- The patch facts record no longer notes a field error for `lastPackageRunAt` when the agent read the apt history and found no run that finished without an error. `lastPackageRunAt` is then null with no field error, which means that the node never ran one. A history that cannot be read stays a field error.
- `runos certificate renew` gives the next step that fits the refusal: when the renewal opens, that the agent must be updated, or that an operator must act. Before, every refusal ended in "retry shortly", also when a retry could not help. A failure that can pass keeps the retry advice.
- `runos preflight` reports an install that runs at the same time. It now tests the lock that `runos install` holds (`/run/runos/node-install.lock`). Before, it tested a lock that nothing took, so the check could not fail.
- `runos uninstall` keeps the incomplete install record while `/etc/kubernetes/kubelet.conf` or `/etc/kubernetes/admin.conf` remains after a failed wipe, so automatic security updates stay refused on that node. Before, it removed the record after every uninstall.
- The agent log (`/var/log/runos.log`) records names, codes and sizes, and no content. A `kubectl` call is logged with its verb, kind, name, namespace and sizes, an applied manifest with the kinds, names and size of its objects, a Helm install with its release, chart, namespace, version and repository host, and an install command with its place in the list, its program name and sizes. The output of a failed install step and of the agent's own commands stays in the log with secrets masked, and the query of a URL is cut from logged errors. The replies to the control plane are unchanged. About 15 minutes after its first start this version also brings the older lines of the log and of its rotated files to this form, in the background. Program output between those older lines is blanked.
- `runos certificate status` shows when the renewal opens (`renewalOpensAt` with `--json`), and the help text names the renewal window.
- The agent log no longer grows with every periodic pass. The line `Setting WireGuard peer` appears at INFO only for a new or changed peer, and the lines of the heartbeat and of the control plane poll moved to DEBUG. Instructions from the control plane and failures are logged as before.
- The list of packages that asked for a reboot (`rebootTriggerPackages`) names each package once and leaves out the packages that are no longer installed. Before, it was the raw list of Ubuntu, which still names the kernels that the same update removed.
- After a reboot the node agent sends a patch facts report within seconds of its start. Before, the first report could come 15 minutes later, and until then RunOS still showed the reboot as pending. A restart of the agent on a machine that runs longer than 15 minutes waits for its scheduled report, as before.
- A command that an ordinary user runs without root, for example `runos version`, prints only its own output. Before, it first printed `Failed to open log file /var/log/runos.log: permission denied`, and then its log lines. Warnings and errors still show, and `RUNOS_LOG_LEVEL` brings the other lines back.
- The renewal loop of the node certificate closes some small gaps. The warning about a late renewal also comes during the wait for a stream. A certificate file that becomes unreadable shows in the state file within 30 seconds. A stream that comes up at the end of the 2 minutes still gets its 10 seconds before the first request, and a stream that ended during the startup work no longer counts as connected. After a renewal, `/run/runos/certificate-renewal.json` names the new certificate at once, also when the agent stops at that moment, and it keeps the outcome when one write of that file fails.
- A certificate renewal sends no request after the certificate expired, also when the expiry comes between two attempts, and a connection attempt ends at the expiry with the reason. Before, both could go on for up to 2 minutes. A node log entry that is slow no longer holds a finished renewal back.
- `runos install` records once how automatic updates were set before it changed the node. When it cannot tell whether an earlier install ran, it now writes no record, because the first record stays for good. When it cannot read the state, the log says so. An unattended-upgrades log that holds an unknown line after an outcome is no longer read as a finished run. A new reboot request gets its own time when the state file of the earlier one could not be removed.
- An `apt-get` that fails for another reason than a held lock, for example a missing right on the lock file, is no longer reported as a lock that another process holds.
- `runos maintenance packages` reports `lock-timeout` also when the final hold of the packages could not get the lock. Before, it gave no reason.
- A Kubernetes upgrade keeps an etcd snapshot only when the file has the checksum that etcd writes at its end. Before, a snapshot that was cut off could pass. The reply of a failed upgrade no longer names the kubeadm backup folder of another upgrade that it waited for.
- When RunOS switches the automatic security updates while an update runs and must lift its mask from `apt-daily-upgrade.service` again, it now tries three times. Before, one passing fault left the running update masked, and systemd could stop it halfway.
- `runos uninstall` leaves no upgrade data behind when an upgrade still writes while the uninstall starts.

### Security

- The agent builds with Go 1.26.12 instead of Go 1.26.11, and golang.org/x/net moves from v0.60.0 to v0.64.0 (GO-2026-7037, GO-2026-7039, GO-2026-7049, GO-2026-7051, GO-2026-7052).

## v1.10.1

### Fixed

- The release gate `scripts/release.sh` runs its code gates when it gets no version in `--check` mode (`scripts/release.sh "" --check`), which the objective baseline needs. Before, it stopped at its usage check. This baseline mode runs the sensitivity scan, the leak gate, the scannability gate, formatting, build, vet and test on `HEAD`, prints each version-bound check that it skips (version format, objective branch and record pair, `gh`, tag not taken, CHANGELOG section, branch sync, record and prod ancestry), and creates no tag, branch or push. An empty version without `--check` still fails with the usage message, and a real version runs every check as before.

## v1.10.0

### Added

- The node patch facts record can report the automatic update state `runos_managed`, and it carries three new fields: `autoUpdateCapability` (an integer, always sent, 1 in this version), `autoUpdatePolicyPresent` (a boolean, omitted when a RunOS policy path cannot be read and no ownership line was found) and `autoUpdatePolicyVersion` (an integer or null). The state now rests on three RunOS policy files as well as on the units: `/etc/apt/apt.conf.d/52runos-unattended-upgrades`, `/etc/apt/apt.conf.d/21runos-auto-upgrades` and `/etc/needrestart/conf.d/50-runos.conf`. Each file starts with an ownership line, `<comment> runos-managed automatic-security-updates format=<N> sha256=<digest of the rest of the file>`. Every unit masked still reads `masked`. Three intact files, no masked unit, an enabled `apt-daily-upgrade.timer` and periodic settings that install read `runos_managed`. A running unit with installing periodic settings and no file at any RunOS path reads `enabled_outside_runos`. Every other mix reads `unknown`, and `fieldErrors.automaticUpdateUnitState` now starts with a reason code: `runos_policy_unreadable`, `runos_policy_unmarked`, `runos_policy_incomplete`, `runos_policy_modified`, `runos_policy_format_unsupported`, `runos_policy_units_not_enabled`, `runos_policy_periodic_off`, `apt_periodic_unrecognized` or `units_install_nothing`. "Periodic settings that install" follows apt's own periodic script, for an allowlisted syntax only: the keys `APT::Periodic::Enable` and `APT::Periodic::Unattended-Upgrade` match in any letter case; `Enable` must be an optional sign and digits, and all digits zero turns the script off; `Unattended-Upgrade` must be absent or `0` (installs nothing), `always`, or a whole number with no leading zero and an optional `s`, `m`, `h` or `d` suffix, of at most 31 days. Any other value reads `unknown` with `apt_periodic_unrecognized`, because apt's script treats such values differently before and after its first run (for example `"no"` and `"08"` install once and then abort the script). Before, `enable "0"` and `Enable "+0"` read as installing. Before, a node with RunOS policy files read `enabled_outside_runos`, and RunOS would then have left it alone for good.
- The node patch facts record carries the last five fields of contract K1, so it now carries every K1 field. `gpuPresence` is `present`, `absent` or `unknown`, never null. The agent reads `/sys/bus/pci/devices` itself: a processing accelerator (PCI base class 0x12) of any vendor, or a display device (base class 0x03) whose vendor is not a management or virtual video vendor, reads `present`. The management and virtual vendors are Matrox, ASPEED, the QEMU standard VGA (0x1234), Red Hat QXL and virtio, Cirrus Logic, VMware and Microsoft Hyper-V. A device folder, class file or display vendor file that cannot be read gives `unknown` with `fieldErrors.gpuPresence`. `lastUnattendedRunAt` and `lastUnattendedRunResult` (`succeeded` or `failed`) come from `/var/log/unattended-upgrades/unattended-upgrades.log`, and from `unattended-upgrades.log.1.gz` when the live file is missing or holds no finished run. The program logs no end line, so a run counts as finished when it logs a success message, an ERROR or CRITICAL line, or a conffile prompt; dry runs and download-only runs are not reported. A `Lock file is already taken, exiting` line from a second invocation is a failed run of its own and does not end the run that holds the lock; the run whose outcome line comes last in the file is reported. The two fields are null together: with no field error when no run finished, with `fieldErrors.lastUnattendedRunAt` when the log cannot be read, or when a line after the last classified run is not an English message of the program (a translated log, or a program version the agent does not know). `kernelPackagesExcluded` is the declaration line `// runos-policy kernel-packages-excluded=<true|false>`, the second line of a valid `/etc/apt/apt.conf.d/52runos-unattended-upgrades`; null when that file does not exist, null with a field error for any other file state. `automaticUpdatesBeforeInstall` comes from `/var/lib/runos/automatic-updates-before-install.json`, which `runos install`, `runos install wireguard` and `runos install k8s` write before they fetch their first command list. The first write wins, a node that already carries a RunOS install (`/etc/wireguard/public_key` or `/etc/kubernetes/kubelet.conf` exists) gets no file, and a failed write never fails the install. On a stock Ubuntu node the value is `enabled_outside_runos`, so it does not tell a hand-set node from a stock one.
- The agent applies and removes the RunOS automatic security policy (contract K2), and reports `autoUpdateCapability: 1`. The instruction `SET_AUTOMATIC_SECURITY_UPDATES` takes `{"enabled": <bool>, "forceKernelExclusion"?: <bool>}` and replies with type `SET_AUTOMATIC_SECURITY_UPDATES_RESULT` and `{"result", "reason"?, "automaticUpdateUnitState", "kernelPackagesExcluded"}`. `result` is `applied`, `refused_set_outside_runos` or `failed`; `reason` is `<code>: <sentence>` with the code `invalid_payload`, `busy`, `unattended_upgrades_not_installed`, `unmarked_file_at_runos_path`, `state_unknown`, `state_unreadable`, `write_failed`, `effective_config_mismatch`, `unit_change_failed`, `mask_failed`, `readback_mismatch` or `install_running`. Only a payload that is not base64 or not JSON gives an `ERROR` reply. The handler takes at most 60 seconds plus a re-mask, and asks for a patch facts report after every instruction. "On" masks the five automatic package units, writes the three RunOS policy files, checks the merged apt configuration with `apt-config dump`, then unmasks the units and enables `apt-daily.timer` and `apt-daily-upgrade.timer`. "Off" masks the units first, then removes the RunOS files. While `apt-daily-upgrade.service` runs an install, neither direction changes anything and the reply is `install_running`: masking a running install makes systemd stop it after 90 seconds, and removing the needrestart drop-in during a run would let the run restart the RunOS services. The effective check reads every child of the origin and exclusion lists, also a named or indexed child, as unattended-upgrade does, and refuses a value on an origin key itself. A failed read of whether an install runs changes no file (`state_unreadable`). An install that starts while the agent masks the units makes the agent put every unit back as it found it before it answers `install_running`, so a retry finds the node unchanged. A node set outside RunOS is refused with no change; a file at a RunOS path with no ownership line is never replaced or removed; a failure part way leaves the units masked. The apt policy allows the Ubuntu security origin and the two ESM security origins only, sets no automatic reboot and no mail, and excludes every held package plus kubelet, kubeadm, kubectl, runc and etcd-client; with a GPU present or unknown, or when forced, it also excludes kernel and GPU driver packages. The needrestart drop-in is the measured one (`docs/measurements/needrestart-unattended-upgrades.md`). New local command `runos maintenance auto-security on|off|status` runs the same code. At agent start, a managed node whose GPU probe result changed gets its policy written again; a running install defers that rewrite, which the agent tries again each minute for at most six hours. `runos uninstall` runs "off" before it removes the node.
- The Kubernetes node upgrade (`UPGRADE_NODE_K8S`) saves and verifies an etcd snapshot on a control plane before it changes anything (contract K7). The snapshot is `/var/lib/runos/etcd-snapshots/pre-upgrade.db`, with its facts in `pre-upgrade.json` beside it (folder mode 0700, file mode 0600). The upgrade reads the member with `etcdctl endpoint status`, needs free space of 1.2 times the database size plus 256 MiB, saves with `etcdctl snapshot save` (at most 5 minutes), and verifies with `etcdctl snapshot status` (key count above zero, revision not below the member). A failure stops the upgrade before any package command. The staging files (`pre-upgrade.db.new`, the `pre-upgrade.db.new.part` that etcdctl leaves when the bound stops it, and temporary facts files) are removed before the space check and after a failed save or verification, so a stopped save does not block a retry. A retry keeps the snapshot of an earlier attempt when the facts name the same target, say that the attempt reached the kubeadm step, and the installed kubeadm package is on the target; every other case takes a new snapshot. The upgrade never deletes the snapshot; `runos uninstall` removes the folder. A worker takes no snapshot.
- The upgrade reply carries the K7 fields. Older replies stay valid, and a consumer of the old four fields decodes a new reply. `failedStep` (on every failure) is one of `preflight`, `snapshot`, `repo`, `kubeadm_package`, `kubeadm_upgrade`, `kubelet_package`, `containerd`, `helm`, `kubelet_restart`, `ready_wait`. `changesMade` (a boolean, on every reply, true on success) says whether this invocation changed the node; it is false only for `preflight` and `snapshot`. `kubeadmBackupDir` (a string) is the newest `kubeadm-backup-manifests-*` folder under `/etc/kubernetes/tmp` that this run wrote, when one exists. `preUpgradeSnapshot` (on a control plane once the snapshot is verified) is `{ path, takenAt, revision, hash, totalKey, sizeBytes, retained, targetVersion }`: `takenAt` is RFC 3339 UTC with whole seconds, `revision`, `totalKey` and `sizeBytes` are integers, `hash` is the etcd snapshot hash as decimal digits, and `retained` is true for a kept snapshot. The agent writes the K7 fields of each reply to its own log as the line `upgrade: reply`.
- The node keeps the outcome of each Kubernetes upgrade run in `/var/lib/runos/k8s-upgrade/outcome.json` (contract K10, folder mode 0700, file mode 0600), so a reply that is lost with the connection does not lose the recovery facts. The record holds `schema`, `runId`, `targetVersion`, `isFirstCp`, `startedAt`, `state` (`running` or `finished`), `step` and, when it can be read, `etcdImageAtStart`; a finished record also holds `finishedAt`, `success`, `changesMade` and, when the reply has a value, `failedStep`, `reason`, `kubeadmBackupDir`, `preUpgradeSnapshot`, `previousVersion` and `newVersion`. It holds no message text and no command output. The agent writes it before the first command, at each step change and before it sends the reply, and holds an exclusive lock on `/run/runos/k8s-upgrade.lock` for the whole run, including the send. The reply gains two `reason` words: `upgrade_already_running` (another upgrade held the lock for the 10 second wait) and `outcome_record_failed` (the lock file cannot be used or the first write failed, with `failedStep` `preflight` and no command run; or the record could not name the `kubeadm_upgrade` step, with `failedStep` `kubeadm_package` and kubeadm not started). Any other failed write is logged and the upgrade goes on. `runos uninstall` removes the folder. `docs/maintenance.md` states how to read the record and the lock together. No instruction, reply field or proto message changes.
- Release order: this agent sends the eight new fields in every record. Nodeward and Conductor refuse a record with an unknown field, and the agent then drops the whole record. Nodeward and Conductor must accept the new state and the eight fields in an environment before this agent reaches that environment.

### Changed

- The Kubernetes node upgrade (`UPGRADE_NODE_K8S`) and `runos maintenance packages` wait for the package lock. Before, an unattended security install that held the lock made them fail at once. Each command that takes a package lock (`apt-get update`, `apt-get install`, `apt-mark hold` and `unhold`) now waits while another process holds one of `/var/lib/dpkg/lock-frontend`, `/var/lib/dpkg/lock`, `/var/lib/apt/lists/lock` or `/var/cache/apt/archives/lock`, and runs again after a lock refusal, for at most 600 seconds per command. The agent asks fcntl whether a lock is held and takes no lock itself. The upgrade writes the log line `Waiting for the package lock (<lock>): <time> so far, at most 10m0s` when the wait starts and each 30 seconds; the maintenance command writes the same line to standard error. Past the ceiling the upgrade fails with the new optional reply field `reason: "package_lock_timeout"` and a message that starts with `package lock timeout:` and names the lock and the step. The maintenance command reports the new result reason `lock-timeout`, the status `failed` and a non-zero exit code. Every other failure is reported as before, and a reply with no lock timeout carries no `reason`. One upgrade runs up to ten package commands, and each can wait up to the ceiling, so the caller's job timeout must allow for more than one wait.
- Every `apt-get` call of the upgrade and of the maintenance command runs with `-o DPkg::Lock::Timeout=600`, `DEBIAN_FRONTEND=noninteractive` and `NEEDRESTART_MODE=l`. With the list mode, needrestart names the services to restart and restarts none: the upgrade restarts kubelet itself, and a package's own maintainer script restarts its own service.

### Fixed

- A later kernel or package update no longer resets the age of a pending reboot. Ubuntu writes `/var/run/reboot-required` again on each such update, and `rebootRequiredSince` was the modification time of that file, so a node left the due and overdue bands without a reboot. The agent now keeps the earliest onset that it saw in the current boot in `/run/runos/reboot-required-onset.json`, together with the kernel boot id, and reports the earlier of that onset and the flag time. A restart of the agent keeps the onset, a read with no flag removes it, and an onset from another boot is discarded. The agent does not compare the onset with the boot time. Two limits: an onset that an update replaced before the first read by an agent with this change is lost (a node that already waits when the agent is updated, or a node whose agent was not running), and a flag that is removed and created again between two reads keeps the old onset. A clock correction discards nothing. When the stored onset cannot be used, the record still reports the pending reboot with the flag time, and the agent logs a warning once per distinct failure. No record field changes. `docs/maintenance.md` states the rule.

- A node with a masked or disabled kubelet unit no longer reads as `not_installed`. The heartbeat and `runos status` now take Kubernetes as installed when `/etc/kubernetes/kubelet.conf` or `/etc/kubernetes/admin.conf` exists. Before, both also needed `systemctl is-enabled kubelet` to succeed, so a control plane with a masked kubelet and a serving API server sent `not_installed` with no role. Such a node now reports its roles and its status from the same sources as a node with an enabled kubelet. A heartbeat of an installed node whose reading shows no role sends `rolesKnown` false. One wire value changes during an install: from the package install until kubeadm writes a kubeconfig file, the heartbeat sends `not_installed` (before, it read the node object, and typically sent `unknown` with `rolesKnown` false).
- Automatic security updates are no longer turned on while a node install is not complete: "on" (instruction, `runos maintenance auto-security on` and the check at agent start) changes nothing and answers `failed` with `node_install_incomplete: <next step>` while an install process runs, after an install that did not complete, and on a node with neither `/etc/kubernetes/kubelet.conf` nor `/etc/kubernetes/admin.conf`; an install waits for an apply in flight, a second install at the same time is refused, and the agent sends its patch facts report when the install process ends instead of during it.

- Every host `etcdctl` call of the agent now runs with `ETCDCTL_API=3` in its environment, whatever the agent's own environment holds: the snapshot calls of the Kubernetes upgrade and the etcd member calls (member list and remove, endpoint status and health, move-leader). The `etcd-client` package of Ubuntu 22.04 is etcdctl 3.3.25, which uses API v2 without that setting and answers `Incorrect Usage.` to every v3 call (measured against etcd 3.6.15). From etcdctl 3.4 on, API v3 is the default, so nothing changes there. `etcdctl` inside the etcd pod (`kubectl exec`) is the server's own build and already uses API v3.

- A Kubernetes node upgrade that fails after it released the hold on kubeadm, kubelet or kubectl now holds all three again. Before, a failed kubeadm install, or a failed kubelet and kubectl install, returned before the hold, and left the package open to a plain `apt-get upgrade`. A hold that fails on the way out adds `kubeadm, kubelet and kubectl may be unheld` to the failure message.
- The hold and unhold loops of the Kubernetes node upgrade now act on every package that dpkg has, also in a partial state (half-installed, unpacked, half-configured, triggers-awaited, triggers-pending), and skip only a package that is not installed or has only left-over configuration. Before, they acted only on a package in the state `installed`, so a package that a failed install left half-configured or unpacked stayed unheld, and the loop still reported success. A hold now reads the selections back with `apt-mark showhold` and fails, naming the package, when a package that dpkg has is not held. The loops exit with apt-mark's own exit code. `commons.AptMarkInstalledCommand` is renamed `commons.AptMarkPresentCommand`.

## v1.9.1

### Fixed

- A remote script now replies as soon as the script ends. Since v1.9.0 the reply waited for the patch facts collection that every remote script triggers. The collection runs `apt-get -s upgrade`, `dpkg-query` and `systemctl show`, and it took 1.5 to 13 seconds on a node (measured on production, 2026-11-27), so every script that the control plane ran on a node cost that long. The collection now runs in the background after the reply. While one background collection runs, further scripts ask for one more collection and no more. A Kubernetes node upgrade still collects before it replies.

## v1.9.0

### Added

- `runos maintenance packages` moves only newer distribution revisions of the
  same installed upstream version, then restores and verifies each package's
  apt hold. It supports an explicit comma-separated package list, dry-run mode,
  and one machine-readable JSON result. Kubernetes packages are refused.
- The install-commands request the agent sends at node install now carries the agent's own version, as `nodeAgentVersion` (field 10 of `GetInstallCommandsRequest`, a string). Nodeward needs it to gate the runtime package holds on the agent version, and it must read the version from the request rather than from the stored node record, because a node that is being installed may not have sent a heartbeat yet. Nodeward must fail closed on an absent, empty or non-release value: an agent released before this change sends no field at all. `NOTES-nodeward.md` carries the full handoff.
- `make proto-check` refuses a generated `l2sec/nodeward_l2sec.pb.go` that protoc-gen-go would not produce from the file's own descriptor, and `go test ./l2sec/` holds the Go struct tag and the serialized descriptor to each other for every field of every message. This repository holds the generated file and no `.proto` source, so a field added to one copy of the definition and not the other used to be silent drift on the wire. `make proto-ref` writes the reference generated file to diff against when adding a field; it cannot overwrite the committed file, because the compiled descriptor carries no `SourceCodeInfo` and a full regeneration would delete every proto comment.

- The agent reports node patch facts with the outbound `NodePatchFactsToServer` message. A separate reporter runs every 15 minutes after a randomized first pass. Kubernetes upgrades and remote scripts trigger an immediate report. An install writes one safe, coalescing runtime marker for the daemon to consume. Failed or retryable deliveries use bounded jitter. One memory slot keeps only the newest record. The five-second heartbeat payload is unchanged.

### Changed

- One declaration, `commons.RunosPackages`, is now the single source for the hold list, the Kubernetes-upgrade move list, the uninstall unhold loop and the uninstall purge list. Those were four hand-maintained lists of the same set in two files, with no test relating them, and they had drifted. The derived lists are unchanged in content except for the purge fix below, and a test now refuses a declaration that contradicts itself or a list that carries a name the declaration does not.
- The Kubernetes node upgrade decides whether to install containerd by comparing Debian UPSTREAM VERSIONS instead of testing a string prefix. The new `commons.SameUpstreamVersion` and `commons.IsSameUpstreamNewerRevision` compare versions the way dpkg does, epoch and upstream version and revision, and a test cross-checks them against `dpkg --compare-versions` on the build host. `runos maintenance packages` uses `IsSameUpstreamNewerRevision` so a held package may move only to a newer distribution revision of the version the node already runs.

### Fixed

- The node agent now renews its client certificate while it runs. Before, the agent checked the certificate only when the process started, so an agent that ran past its renewal point kept the old certificate until it expired and lost its connection to the control plane. One renewal loop now runs for the life of the agent process; a reconnect does not restart it. The renewal point follows the life of the certificate: the agent renews between a quarter and a third of the life before expiry, at a point that is fixed per node (22.5 to 30 days before expiry for a 90-day certificate). The agent no longer renews before its first connection; the first request waits for a connected stream, or 2 minutes when no stream comes up. A refused renewal is retried on the schedule that the refusal allows, and a refusal that no retry can fix is not repeated until the certificate files change or 6 hours have passed. After a renewal the open connection stays up, and every new connection uses the new certificate. The loop writes one log line per attempt (`Certificate renewal attempt`) and its state to `/run/runos/certificate-renewal.json`. The agent makes no renewal request for an expired certificate.
- An agent with an expired client certificate stays up and says so plainly. Before, the agent ended at start with an expired certificate, and a running agent whose certificate expired dialed again and again and logged only "context deadline exceeded". Now the agent checks the certificate before every connection and opens no connection with an expired one. Without a connection it waits: it does not dial, does not restart and writes no reconnect lines. It writes one ERROR line, `Node agent certificate expired`, with the expiry time, the serial, the node id and the next step, at expiry and then once each hour. A connection that is still open at expiry stays open, and the timed tasks on it stay silent. When a valid key and certificate are on disk (written by an operator or by a renewal), the agent connects again within about 5 seconds in the same process. HAProxy keeps its last backends and WireGuard keeps its peers while the agent waits. A refusal of the client certificate in the TLS handshake now names its reason, for example `expired certificate`, instead of only "context deadline exceeded". `runos status` reports a certificate as expired from the exact time of expiry, not from the next whole day. `runos status`, `runos certificate status` and `runos certificate renew` no longer advise `runos certificate renew` for an expired certificate: that command needs the expired certificate to connect. They name the one supported next step instead. `runos certificate status --json` gains the members `expired`, `result` and `nextStep`.
- A node delete no longer leaves cri-tools installed. The uninstall released the apt hold on cri-tools and then purged a hand-typed list of nine package names that omitted it, so the package survived every node delete with its hold released. The purge list is now derived from the one declaration and is a superset of the held set by construction, which a test enforces (FCR 933).
- The Kubernetes node upgrade no longer skips a real containerd upgrade when the target version spells the start of the installed one. A target of 1.7.2 prefix-matched an installed 1.7.24, so the upgrade reported "containerd already at 1.7.2" and installed nothing. It also no longer reinstalls containerd when only the distribution revision differs, because moving a held package to a newer revision belongs to a controlled maintenance run. On a version it cannot read it installs the target, because the caller asked for that version explicitly.

### Security

- The agent builds with Go 1.26.11 instead of Go 1.26.10. Go 1.26.11 fixes GO-2026-6859, a race in net/http that can crash an HTTP/1 server, which govulncheck reported as reachable from this code. The toolchain line in go.mod selects the new version.

## v1.8.7

### Changed

- The Kubernetes node upgrade releases the apt hold on containerd, cri-tools and kubernetes-cni before it installs packages, and holds them again afterwards, also when the upgrade fails half way. Nodeward is about to hold these packages at node install so that a plain `apt-get upgrade` cannot move them (FCR 933); the upgrade is the explicit operation that may. Only packages that are installed are held or released. Release this agent before that Nodeward change reaches new nodes.
- `runos uninstall` releases the apt hold on every package the node install holds (containerd, haproxy, dnsmasq, wireguard-tools, cri-tools, kubernetes-cni besides kubelet, kubeadm and kubectl), so the package purge cannot be refused by a held package.

### Fixed

- A shell command that exits quickly now always returns all of its output. The two runners that watch a command for silence (package-manager commands and the install steps) read the output in one goroutine while another called `Wait`, and `Wait` closes the pipes, so a fast command could return an empty string ("read |0: file already closed"). The Kubernetes node upgrade then read the installed containerd as empty and ran a needless containerd install (FCR 1661). Output now goes straight into one collector that `Wait` drains before it returns.
- A command that prints one line longer than 64 KiB is no longer killed as hung: the old line reader stopped at that size, stopped draining the pipe, and the command blocked until the silence timer fired.
- Output of the two runners now keeps the order the command wrote its standard output and standard error in (before, all standard output came first).
- The Kubernetes node upgrade holds containerd, cri-tools and kubernetes-cni again when releasing the hold stops part way (for example `apt-mark unhold` fails on cri-tools after it released containerd). Before, the safety re-hold was set up only after the release step, so containerd could stay unheld (FCR 933).
- Downgrading a node below v1.8.7 after a v1.8.7 Kubernetes upgrade held containerd, cri-tools and kubernetes-cni is not supported: the v1.8.6 uninstall does not release those holds, so its package purge would fail.

## v1.8.6

### Fixed

- A reply larger than 16 MiB (minus a small margin) no longer ends the connection to Nodeward. The agent answers that one request with an `ERROR` reply that starts with `REPLY_TOO_LARGE` and names the size, the limit and the reply type, and the connection stays up. Before, Nodeward refused the message with ResourceExhausted and every call in flight on the connection failed (FCR 1288).
- A control plane that has no `/etc/kubernetes/kubeadm-config.yaml` now answers a request for a control-plane join command with an error that names the missing file, instead of a generic failure that read like a network fault (FCR 1095). Nodeward now writes that file on every control plane it joins.

## v1.8.5

This release is a security release. The agent refuses to move to an older release, the build moves to a supported Go toolchain and patched dependencies, `runos test` proves the Nodeward health check, and the node installer now lives in this repository as a static file.

### Security

- `runos update` refuses a release below the minimum version built into the agent (v1.8.4, the first release with the FCR 1648 fix). The check runs before any download (FCR 1650).
- An explicit `--version` below the running version is refused unless the caller passes the new `--allow-downgrade` flag. The agent logs an allowed downgrade to the control plane.
- An advertised version below the running version keeps the running binary. The JSON result reports the status `kept`.

### Changed

- Dependencies with known, reachable vulnerabilities move to fixed releases: golang.org/x/net v0.23.0 to v0.60.0 (HTTP/2 server and transport fixes), google.golang.org/grpc v1.64.0 to v1.83.2 (HTTP/2 DATA frame memory exhaustion, and in v1.83.2 a server panic on a missing authority header), golang.org/x/text to v0.42.0 and gorilla/websocket to v1.5.3. grpc 1.83 needs Go 1.26 language mode, so go.mod now declares go 1.26.0. govulncheck reports no vulnerabilities (FCR 1671).
- The agent builds with Go 1.26.10 (go.mod toolchain line). v1.8.5-rc.2 and earlier built with Go 1.22.0, a line without security fixes; 1.26.10 carries the standard-library fixes, including the HTTP/2 SETTINGS denial of service (CVE-2026-78669) (FCR 1654).
- `runos test` proves that Nodeward answers with a standard gRPC health check instead of gRPC reflection, so Nodeward can stop serving reflection on its public registration port (FCR 1649, FCR 1226). A Nodeward without the health service still passes, because its Unimplemented answer proves the server answers. The check is now named "Nodeward gRPC server answers".

### Added

- `installer/node-install.sh`, the node installer, now lives in this repository. It is a static file: the RunOS API serves it unchanged, and the install command passes the API host, the account, the registration token and an optional version as arguments. The script checks the shape of every argument before it runs any command, and it writes the API host into `client.server.conductor`, so a new node no longer derives its conductor host from the installer host.
- The installer refuses any release below the security floor (v1.8.4) and installs an exact release, a hidden release candidate included, when the install command passes `--version`. It verifies the binary against that release's own `checksums.txt`. The agent binary is the same as v1.8.5-rc.5.

## v1.8.4

This release hardens the Kubernetes upgrade instruction against malformed version fields.

### Security

- The Kubernetes upgrade instruction refuses a version field that does not have the shape the control plane sends. Kubernetes, containerd and helm versions must be X.Y.Z, and the apt repo version must be vX.Y for the same minor. The agent checks this before it runs any command (FCR 1648).
- The upgrade runs curl, gpg, kubeadm and kubectl without a shell, and writes the apt source list from Go. The apt-get and helm steps that still use a shell quote each version.

## v1.8.3

This release hardens gateway connections and certificate issuance. Release candidates remain hidden and require an explicit version selection.

### Security

- The agent rejects a server certificate that contains client authentication usage or RunOS agent extensions. Normal CA and hostname verification still apply.
- Registration and renewal generate an ECDSA P-256 private key locally. Compatible servers sign a certificate request without receiving that private key.
- Renewals include proof that the agent holds its current key. The agent validates the issued certificate before storing the new credentials.
- Older servers can return legacy credentials on a successful response. Errors never trigger that fallback. Clock-skew refusals receive one retry.

### Fixed

- A disconnected instruction stream permits reconnection while active operations finish. Queued operations stop, and old replies cannot enter a replacement stream.
- Active operations share the five-worker limit across reconnects. Upgrade progress remains bound to its original connection.
- Read-only control-plane calls retry temporary unavailability. Credential issuance and other mutations are not retried automatically.
- Daily log rotation no longer restarts the agent. The agent reopens its log file when it receives the reload signal and keeps its connection, so work in progress is not interrupted.
- A control-plane request that waits for a reply now fails as soon as its stream ends, so the agent reconnects without waiting for the request timeout.

### Changed

- Reconnects use exponential backoff with full jitter, capped at 30 seconds. A connection that remains up for 60 seconds resets the delay.
- Upgrade progress carries instruction correlation tags when the control plane requests them. Older control planes retain the existing progress format.
- Installation command fetches spread retries with bounded jitter while retaining a minimum recovery window for temporary control-plane outages.

## v1.8.2

One fix to how the agent replies to instructions, in support of node teardown
reporting on the control plane.

### Fixed

- **A new control-plane node can fetch its join certificates reliably.** The
  existing control plane now uses a private, short-lived copy of the cluster's
  kubeadm configuration with its stable certificate key when it uploads
  certificates for the join. A failed upload returns an error instead of an
  unusable join command with an empty certificate key.
- **Concurrent instruction replies no longer overwrite each other's correlation
  tags.** Two instructions handled at the same time could answer with each
  other's tag, so the control plane could read an acknowledgement for an
  uninstall it never sent, or miss the one it did. Each reply now carries the
  tag of the instruction it answers. Uninstall scheduling, its delay and
  ordering, the reboot, and every existing reply format are unchanged, and an
  acknowledgement still means the uninstall was scheduled, not that it ran.

## v1.8.1

Four fixes. One changes runtime behaviour on uninstall; the other three harden the
secret-scanning gate that guards this public repository.

### Fixed

- **Uninstall now removes the DNS link guard, so a rebuilt node starts clean.** The
  guard reinstated `wg0` after the uninstall had already torn it down, so the next
  install found the interface already present and failed. Uninstall now removes the
  helper script, both unit files and the resolver drop-in before it touches
  WireGuard, which is the order that leaves nothing behind to re-create it.
- **The leak gate now catches a RunOS personal access token**, and no longer skips a
  tracked file it cannot read. A file it could not decode was silently passed at
  every run point, so an unreadable file was indistinguishable from a clean one.
- **A token hidden by NUL padding is no longer invisible to the gate.**

## v1.8.0

Finalizes the v1.8.0 line (rc.1 through rc.34). This is the first node agent release since v1.7.2
and it is large: 69 commits. Most of it was measured on real hardware during the pre-production lab
campaign, not on a local cluster.

**Compatibility.** The heartbeat carries a new `rolesKnown` flag and an `unknown` status. Nodeward
must already understand both, so deploy nodeward before you advertise this version to a fleet. An
older nodeward reads the absence of `rolesKnown` as `true`, which is what earlier agents already
did, so an agent that predates this release is unaffected either way.

### Added

- **Interactive sessions, the agent half.** The agent holds a live two-way session and streams it to
  a far end, so a terminal works on a machine with no inbound path and no public DNS record. A
  session is not an instruction: session frames dispatch on the receiver goroutine and never enter
  the five-worker instruction pool, because one terminal would otherwise hold a worker for its whole
  life. Sessions are bounded at 16 and a further open is refused with a reason that names the limit,
  rather than queued into an apparent hang.
- **Control traffic takes priority over session data on the outbound stream.** Two classes only:
  control is everything the agent sends today, bulk is session data, and control never waits behind
  bulk. Bulk yields for at most 250 ms and then sends, because a console that never prints is as
  broken as one that starves the control plane.
- **Session output is split at 16 KiB.** Priority stops control traffic queueing behind bulk, but it
  cannot recall a send already in flight, so control latency was bounded by one output frame. Over a
  modelled 8 MB/s link a 512 KiB frame cost 70.3 ms of control p50 with a SINGLE session open. After
  the split, 2.0 ms. Ordinary terminal output is untouched; only a coalesced burst is divided.
- **A peer may carry the virtual machines it hosts.** A peer entry may include `extraAllowedIps`,
  the pool addresses of the machines that node hosts. Each one is folded into the peer's WireGuard
  allowed-ips, gets a kernel route under protocol 201, and is allowed through ufw. Every extra
  address is validated like the primary, because peer fields are untrusted input to a root exec.
- **Kernel routes for peers outside this node's overlay range, so cluster peering carries traffic.**
  wg0 comes up with the cluster's own /24 as its only route and `wg set` adds none, so a peer from a
  peered cluster was accepted by allowed-ips and then unreachable. The routes converge to exactly
  the peer set, and a withdrawn peer loses its route.
- **A peer may have no endpoint at all.** A node behind NAT with no inbound path has no endpoint
  anyone can dial, and such a peer used to be dropped from the peer set entirely, public key
  included. An empty endpoint now configures identity only. The NAT'd node dials out, the far side
  recognises the key, and WireGuard learns the endpoint from authenticated traffic.
- **A `multi-homed-endpoint` preflight advisory.** A host that holds its own routable address on one
  NIC and a private address on another is no longer told it is behind NAT. The advisory states the
  fact, names what declaring a private network buys, prints the commands, and stops. It blocks
  nothing, because this case is an optimisation and not a repair.

### Changed

- **The join-time range clash check moved to the control plane.** A machine checking itself can only
  ever refuse. The node now reports the networks it already holds as part of registering, excluding
  RunOS's own wg0, Cilium and CNI links. For a cluster's first node those networks DECIDE the
  overlay range, so the first machine can no longer collide with its own cluster at all. An older
  agent sends no networks and the control plane chooses blind, exactly as before.
- **The reserved-subnets check now guards the pod and service ranges.** A node in `172.25.0.0/16` or
  `10.96.0.0/12` used to pass preflight and then collide after install, when Cilium or kube-proxy
  claimed the same addresses. A LAN that merely CONTAINS a reserved range, such as a provider /8, is
  deliberately left alone, because longest-prefix match sends the traffic the right way.
- **`runos sync vpn` converges the peer set exactly**, like the stream path does. It was additive,
  so a node that fell back to manual sync kept retired peers and stale endpoints. It converges the
  peer ufw rules too.
- **The stale wg1 user VPN range check is gone from preflight.** User VPN addressing is
  account-scoped and pooled in conductor now, so the check moved to the control plane.

### Fixed

- **A transient timeout to nodeward was reported to the operator as a network compromise.** Measured
  twice on real hardware. Preflight treated every L1Sec handshake failure as evidence of
  interception, so an ordinary TCP i/o timeout blocked the install and told the operator to exempt
  seven hosts from TLS inspection. On a network with no proxy that advice cannot succeed, and the
  same install retried immediately with nothing changed passed. A transport failure is now
  classified separately from a certificate failure. Only an actual certificate or hostname mismatch
  still blocks and keeps the interception wording. Observed on a single-NIC machine, so this is not
  specific to multi-homed hosts.
- **Uninstall left the containerd image store on disk, so a reset never reclaimed it.** Measured on
  two lab machines: after a full cluster reset both nodes were bare by every other measure while
  their runtime data directories still held 7.2 GB and 3.0 GB. A freshly installed node started life
  with the previous cluster's image layers, so the cost compounded with every reset cycle. Uninstall
  now wipes the runtime data directories.
- **A peer on the same LAN was routed through the tunnel instead of over the wire.** Peer routes now
  skip any prefix already connected on another interface.
- **A peer declared to have no inbound path lost its live address on every peer sync.** WireGuard
  reports one endpoint field and never says whether the kernel got it from us or learned it from an
  inbound packet, so the convergence plan removed and re-added the peer to clear an address that was
  the whole point. Measured over 17.7 minutes on a test cluster: a node held no endpoint for its two
  peers in 23 of 62 samples, 37 percent of the time, each episode costing 30 to 70 seconds. The plan
  now reads each peer's last handshake and remembers what it last applied, so a declaration
  converges both ways and a roamed address is left alone.
- **A failed Kubernetes read no longer demotes the node in RunOS's records.** The heartbeat built
  `isCp`, `isWorker` and `status` from one kubectl read, and every one of them returned false when
  that read failed. Measured on a test cluster: one of three control planes was hard powered off and
  within two minutes RunOS marked both SURVIVORS not ready with `isCp=false`, refused VM deletes and
  broke kubectl on every node, while Kubernetes itself stayed healthy with etcd quorum. A control
  plane is now identified by its own static pod manifest first, reads its own API server before the
  proxied path, and carries its last known role when every read fails.
- **Two control planes may be started together on an empty cluster.** The first node used to be
  elected by counting ready control planes, so two machines that registered before either finished
  installing were both told they were first. Both ran `kubeadm init`, and RunOS reported one healthy
  two-node cluster that was two clusters with two CAs. Nodeward now hands the role to exactly one
  machine, and a node that cannot find a ready control plane waits for one rather than guessing.
- **A freshly installed node no longer finishes degraded.** `wg-quick@wg0` was left failed on every
  newly installed node until its first reboot. The unit's `ExecStart` is now guarded, and a node
  already in the fleet is repaired in place.
- **wg0 comes up at boot again.** The stock `wg-quick@.service` is ordered after `nss-lookup.target`,
  dnsmasq provides that target, and RunOS orders dnsmasq after wg0, which is an ordering cycle.
  systemd broke it by deleting wg0's start job, so a rebooted node ran about 105 seconds with no
  overlay. The agent now restores an instance unit with that dependency removed. A drop-in cannot do
  this, because systemd lets a drop-in add a dependency and never remove one.
- **The uninstall leaves the box bare.** Nine separate gaps closed across the release: the VM group
  pool bridges and their systemd-networkd units, the pool-egress NAT chain, the per-VM firewall
  chains, the assigned-address DNAT chain and its held addresses, the segment firewall and its boot
  unit, the firewall dispatch's shadow jump, and every `-N` shadow chain a failed mid-swap rebuild
  leaves behind. Held addresses are released BEFORE the DNAT chain is removed, because the other
  order leaves a window where the host answers ARP for a machine's public address while nothing
  forwards it.
- **The control-plane-driven uninstall really reboots the node.** The uninstall's own
  `systemctl stop runos` killed the agent before the reply was sent, so no reboot happened. Measured
  on a test cluster reset: every machine wiped, none rebooted. The handler now answers first and
  runs the uninstall and reboot in a transient unit that outlives the agent.
- **A script that finished right at its budget is no longer reported as a timeout.** `timedOut` came
  from the context alone, and the context always expires when a script runs to the end of its
  budget. Conductor reads `timedOut` and throws the verdict away, so a successful step read as a
  hung node.
- **`RUN_REMOTE_SCRIPT` reports stdout, stderr and the exit code separately.** Merging the streams
  corrupted any JSON verdict from a script that wrote a diagnostic to stderr, and discarding the
  exit code made a `set -e` abort read as success with an empty body. A run is now bounded by
  `timeoutSeconds`, killed by process group, and each stream is capped at 2 MiB with a marker naming
  how much was dropped.
- **Preflight egress verdicts are measured in the right order and say when they might be wrong.**
  DNS resolution is measured for every target before any probe, the nine targets are probed
  concurrently, and the summary names the `curl` cross-check and `--skip-check egress-endpoints` for
  the case where the same URL answers from the box and preflight is the thing that is wrong.
- **Preflight stopped blocking installs on a network that was fine.** Setting `DialContext` on a Go
  transport switches off the automatic HTTP/2 upgrade, so preflight spoke HTTP/1.1 while every other
  tool on the box spoke HTTP/2, and an empty reply surfaced as `EOF`. A single dropped connection no
  longer blocks an install on its own; a verdict that severe takes three attempts.
- **Preflight no longer blocks an install on an aligned supernet of a reserved range.** A route to
  `10.96.0.0/11` was reported as overlapping the service range `10.96.0.0/12`, although a /11 is
  less specific and loses longest-prefix match.
- **The slow-disk preflight warning states a consequence, not just a number.** The `etcd-fsync`
  warning reported a measurement and let the install continue, which is correct, and nothing told
  the operator what the number meant. A cluster measured on real hardware ran on one control plane
  and on two, then collapsed when a third joined and stayed collapsed, with etcd quorum at 0 of 3.
  The warning now names the added fsync work each control plane brings and the node-scoped action.
  It promises no outcome in either direction, because it measures one node. Still a warning, not a
  refusal, and the 10 ms threshold is unchanged.
- **The NAT-collision warning prints a remedy that works.** It told the operator to join THIS node
  to a declared network, and endpoint resolution hands out the private address only when BOTH peers
  hold a membership, so one membership changed nothing while every API call reported success.
  Confirmed on two lab nodes: WireGuard peered over the LAN address only after both nodes held a
  membership. The warning also called its commands "the runos CLI" while the `runos` on a node is
  the node agent, and it promised that you restart nothing while the installer runs the Kubernetes
  install straight after preflight.
- **Multus is recognised as RunOS's own CNI plugin, rather than by luck.** Recognition depended on
  the word `cilium` appearing in the file, which for Multus was an accident of its generated format.
  A change in that format would have made every node that had VM networking uninstallable by its own
  leftovers.
- **The peer set converges to exactly what was sent.** The update was additive and removed nothing,
  so a retired node kept a working key and a peer once given the wrong endpoint kept it forever.
  Failing to READ the current peers plans no removals, because treating that as "no peers" would
  tear down every working tunnel on the node.
- **An install that dies before it fetches its command list reports `INSTALL_ERROR`.** The node used
  to stay at `not_installed` with a dead installer, so the provisioning job waited out its whole
  readiness clock. A transient fetch failure is retried rather than treated as fatal.

### Removed

- **The cluster VIP.** Nothing ever connected to it. A search of every RunOS repo found no consumer,
  and the Kubernetes API endpoint is reached through DNS and a per-node haproxy instead. It was the
  only thing in the agent that assumed a node address begins `172.24`, and it carried a live defect:
  it pinned host `.254` while nodes are allocated 1 to 254 inclusive, so the 254th node in a cluster
  would have taken its address. All 254 host addresses are now usable.
- **The stale in-repo `node_agent_installer.sh` and `node_agent_updater.sh` copies.** Nothing read
  them, and they had drifted from the templates repo in both directions.

### Repository

- **A leak gate now blocks credentials and new internal identifiers from this public repo.** It runs
  on the staged diff at commit time, on the whole tracked tree on demand, and inside
  `scripts/release.sh`, where it cannot be skipped. A credential shape hard-fails always. An
  internal identifier ratchets against a baseline, so an existing finding passes and a new one
  fails. Existing identifiers were removed from the tree in the same change.

## v1.8.0-rc.34

### Fixed

- **The slow-disk preflight warning reported a measurement and no consequence** (FCR 147, measured
  on real hardware 2026-08-22). Preflight's `etcd-fsync` check warned:

  ```
  WARNING [etcd-fsync]: the disk backing /var/lib/etcd is slow
  (measured fsync p99 ~12 ms; etcd needs < 10 ms)
  ```

  RunOS then allowed the install, which is correct. Nothing told the operator what the number
  meant. The cluster ran on one control plane and on two. It collapsed when a third control plane
  joined and stayed collapsed: `etcd-status` read quorum 0/3, all three kube-apiservers exited on
  missed handler deadlines, and the API became unreachable. `etcd_disk_backend_commit_duration_seconds`
  averaged 12.7 ms on that storage, three nested guests on one SAS array. Nothing at collapse time
  named the disk, and the install warning had scrolled away forty minutes earlier.

  The warning now states the consequence and a node-scoped action: do not make this node a control
  plane while etcd's data directory stays on this storage. It names the added fsync work each
  control plane brings, the shared-backing-device condition that turns that work into latency, and
  the measured field numbers. It keeps the instability finding it always had, so a far-slower disk
  is not reassured. It promises no outcome in either direction: the check fires at any p99 above
  10 ms with no upper bound and measures one node, so the text reports what FCR 147 measured, says
  it cannot tell the operator how many control planes their cluster survives, and names each added
  control plane as a risk nobody has measured. The network-filesystem branch of the same check now
  carries the same consequence, and the measured p99 prints to one decimal place so a 10.4 ms
  reading no longer renders as "~10 ms" beside a body calling the disk unfit.

  Still a WARNING, not a refusal. The severity and the 10 ms threshold are unchanged.

- **A multi-homed node was told it was behind NAT, and that its tunnels would collide** (measured
  on RunOS dev 2026-08-24). Three cloud servers joined one cluster. Each held its OWN routable
  address on `eth0` plus a private address on a second NIC for a provider private network. All
  three were greeted with `this node is behind NAT (private ... vs public ...)` and a warning that
  their tunnels would collide. Both claims were false: the host holds the public address itself,
  and three DIFFERENT public addresses cannot collide as WireGuard endpoints. The operator read a
  security-flavoured alarm about a cluster that was working.

  The `nat-collision` check decided "behind NAT" by comparing the primary RFC1918 address to the
  externally observed one. It never asked whether this host holds that external address on one of
  its own interfaces. It now asks, and declines the case when the answer is yes.

  A second advisory check, **`multi-homed-endpoint`**, now owns that case. It states the fact, says
  RunOS hands peers the public address unless a declared network says otherwise, names what
  declaring a private network buys, prints `clusters networks create` and `clusters networks join`,
  and stops. It claims no collision and sends nobody back through an install, because this case is
  an optimisation and not a repair. Both names are advisory, neither blocks an install, and either
  can be silenced on its own with `--skip-check nat-collision` or `--skip-check
  multi-homed-endpoint` (or `RUNOS_PREFLIGHT_SKIP=<name>` in the installer's environment).

  Three faults found by an adversarial review of that split are fixed in the same change.

  The two checks probed the public IP INDEPENDENTLY, so one preflight run made two probes whose
  answers were not required to agree. Driven with two different answers, BOTH warnings printed one
  screen apart saying opposite things. Dual-WAN or failover egress, a rotating CGNAT pool, or a
  first-provider failure sending the second call to another provider all produce that, and the
  first provider asked is a dual-stack endpoint, so an IPv6-preferring host falls through to
  provider two routinely. The host facts are now gathered ONCE per preflight run and both branches
  read that one answer, so at most one of the two can speak. Removing the second probe also halves
  the cost: measured 2026-08-24, both checks end to end, 2.30 to 6.88 s before against 0.84 to
  2.46 s after, and with the uplink blackholed 30.02 s before against 15.01 s after (three
  providers at a 5 s budget each).

  The advisory's runbook was a silent no-op when followed literally. It printed only THIS node's
  join, and RunOS hands out the private address only when BOTH peers hold a membership in one
  network, so an operator who ran exactly the two printed commands got no change and both commands
  reported success. It now says that every node on that private network must join the SAME network,
  and it names where `<networkId>` and each node's `<nid>` come from.

  The advisory printed the wrong address on a host with virtual bridges. It read the first RFC1918
  address in interface-enumeration order, which on a host holding a Docker bridge address on
  `eth0`, a routable address on another NIC, a libvirt `virbr0` and the real private-network
  address on a fourth NIC is the Docker bridge. Proved on real Linux 2026-08-24. The advisory now
  reads only interfaces that could carry a real private network (container, hypervisor, CNI and
  RunOS links are excluded by name), prints a literal `--address` only when exactly ONE such
  interface holds a private address, and otherwise names the interfaces and lets the operator
  supply the address. A node with a public NIC plus `docker0` or `virbr0` and no real private
  network now gets no advisory at all. The `nat-collision` branch reads the same address it always
  did and is unchanged.

- **The NAT-collision preflight warning printed a remedy that did nothing when followed exactly**
  (FCR 148, F8). The warning fires when a node sits behind NAT, and it told the operator to declare
  a network and join THIS node to it. Endpoint resolution reads a self-join over
  `network_memberships`, so it hands out the private address only when BOTH peers hold a membership
  in one network. A membership on one node alone returned zero rows for both peers, every API call
  answered success, and the WireGuard tunnels kept colliding on the shared public IP. The warning
  now says that every node behind the NAT must join the SAME network, that one membership changes
  nothing, and it prints `runos clusters networks list --cid <cid> --json` so the operator can read
  the member set back. `--json` is required there, because the default table collapses the members
  column to `[N entries]` and hides the nids. Confirmed on two lab nodes 2026-08-23: WireGuard
  peered over the LAN address only after both nodes held a membership.

  The same warning also carried three smaller faults, now fixed. It called its commands "the runos
  CLI" while the `runos` on a node is the node agent, which answers
  `unknown command "clusters" for "runos"`; the text now names where each command runs and points
  at `sudo runos status` for this node's nid, because `runos nodes list` prints every node in the
  cluster and this warning only fires where several nodes share one NAT. It claimed the node "gets
  its nid only" at register; the nid is reserved when the join command is generated, and register
  creates the node ROW. It promised "you restart nothing" while the installer runs register and the
  Kubernetes install straight after preflight with no pause; the text now says the installer does
  not wait and scopes the no-restart claim to the peer push. Its recovery step names `sudo runos
  install`, the node-agent command, and warns against the two paths that look like recovery and are
  not: the installer script cannot be re-run on a registered node, because its registration token is
  single-use, and generating a fresh join command mints a NEW nid that leaves the membership on the
  old one and brings the collision back.

  Verified from source and by running the node agent, not on a live cluster: the printed RunOS CLI
  commands were checked against the conductor CLI manifest and the CLI flag builder, and were not
  executed against a control plane.

## v1.8.0-rc.33

### Fixed

- **A transient timeout to nodeward was reported to the operator as a network compromise**
  (measured twice on real hardware, 2026-08-23). Preflight's `nodeward-tls-pin` check treated every
  failure of the L1Sec handshake as evidence of interception, so an ordinary TCP i/o timeout
  produced:

  ```
  BLOCKED [nodeward-tls-pin]: Reached Nodeward on 9191 but the secure handshake FAILED:
  read tcp 198.51.100.132:60804->203.0.113.98:9191: i/o timeout
  ...indicates a TLS-intercepting proxy or a network MITM
  ```

  The install then stopped and told the operator to exempt seven hosts from TLS inspection. On a
  network with no proxy at all, that advice cannot succeed, and the real cause was a timeout that
  cleared on its own: the same install, retried immediately with nothing changed, passed preflight
  and completed.

  A transport failure is now classified separately from a certificate failure. A timeout, a reset
  and a refused connection are reported as a WARNING that says the handshake did not complete and
  suggests a retry. Only an actual certificate or hostname mismatch, which is what pinning exists to
  detect, still blocks the install and keeps the interception wording.

  Observed on a single-NIC machine, so this is not specific to multi-homed hosts.

- **Uninstall left the containerd image store on disk, so a reset never reclaimed it**
  (measured on both lab machines, 2026-08-23). After a full `clusters reset`, both nodes came back
  correctly bare by every other measure, with no `kubelet.conf` and no running containers, while
  `/var/lib/containerd` still held 7.2 GB on one machine and 3.0 GB on the other. Rebuilding a node
  did not reclaim it either: a freshly installed node started life with the previous cluster's image
  layers still on disk, so the cost compounded with every reset cycle.

  Uninstall now wipes the runtime data directories along with the rest of the node's state.

- **A peer on the same LAN was routed through the tunnel instead of over the wire.** Route planning
  did not exclude prefixes the node is already directly connected to, so a directly reachable
  neighbour could be sent through WireGuard, which is both slower and fragile. Peer routes now skip
  any prefix that is already connected on another interface, covering both a neighbour's address and
  the node's own pool address.

### Testing

- Session terminals are now measured per terminal, rather than only asserting that the node survives
  them.

## v1.8.0-rc.32

### Fixed

- **One terminal could hold the control plane for 70 ms at a time** (G31-F1, measured 2026-08-20).
  Session output frames were uncapped, so a frame's size decided how long the node's single send
  mutex was held, and every status reply, heartbeat and instruction response waited behind it.

  The egress priority added in rc.30 stops control traffic QUEUEING behind session data: a bulk
  sender yields while control is waiting. What it cannot do is recall a bulk send already in
  flight. So control latency was bounded by ONE output frame's transmit time, and that bound was
  whatever the far end happened to hand over.

  Measured against the real session machinery over a modelled 8 MB/s link, control p50:

  | output frame | idle | 1 session | 16 sessions |
  |---|---|---|---|
  | 16 KiB | 0.16 ms | 0.19 ms | 1.80 ms |
  | 512 KiB, before | 0.16 ms | **70.3 ms** | **70.4 ms** |
  | 512 KiB, after | 0.15 ms | 2.0 ms | 1.8 ms |
  | 1 MiB, after | 0.16 ms | 2.0 ms | 1.8 ms |

  **One session was enough**, which is the part that matters: this was not a many-terminals
  problem, it was a one-big-frame problem. Output is now split at 16 KiB, a typical PTY read, so
  ordinary terminal output is untouched and only a coalesced burst is divided. Splitting is safe on
  a byte stream: the far side reassembles by concatenation.

  The cap bounds the residual wait rather than removing it, and that is deliberate. Control still
  waits for at most one frame in flight, which is the price of leaving the send path simple instead
  of making it clever. The measurement now derives its own limit from the cap and the link speed,
  so a generous round number cannot hide the next regression: with the cap removed it reports the
  70 ms starvation and fails.

## v1.8.0-rc.31

### Added

- **Interactive sessions, the agent half** (goal 31). The agent can now hold a live two-way session
  and stream it to a far end, which is what lets a terminal work on a machine with no inbound path
  and no public DNS record. Nothing sends a session frame yet, so this release changes no behaviour
  on any node: it is shipped alone, and early, precisely so that anything it does disturb is
  attributable to it rather than to a bundle.

  **A SESSION IS NOT AN INSTRUCTION, and that is the design.** An instruction is request-and-reply
  and returns; a session is open for as long as somebody is typing. Handing one to the worker pool
  would hold one of five workers for the life of a terminal, so five open terminals would leave a
  node unable to apply a manifest, run a script or report its status. No value of `numWorkers`
  fixes that. Session frames are therefore dispatched on the RECEIVER goroutine, beside
  `HandleInstructionAsResponse` and before the pool, and never touch the instruction channel.

  **Bounded at 16 and refused rather than queued**, with a reason naming the limit. A queued
  terminal is a terminal that appears to hang. The slot is reserved before the far end is dialled,
  so two opens arriving together cannot both pass the check, and it is returned when a dial fails,
  or a node would lose a slot per failure and end up refusing everything while holding nothing.

  **The l2sec contract is unchanged**, deliberately. Session frames ride the `ToNodeAgent` message
  that already exists: `type` names the frame, `tag` carries the session id, `jsonB64` carries the
  payload. That proto is hand-synced between nodeward and this repo with no gate over it, and proto
  drift is the coordination hazard this goal names as its worst.

  Output leaves on `SendBulkToNodeward`, so a terminal printing flat out gives way to anything the
  node owes the control plane. The send is synchronous, so a far end producing faster than the
  stream drains is made to wait: that is the backpressure, and nothing is ever dropped, because a
  console that silently loses bytes is worse than one that stutters.

- **The web-terminal far end.** A plain websocket to a Service inside the cluster, dialled from the
  node so it resolves through the cluster's own DNS. Nothing about this path leaves the cluster.

  Built by reading the terminal server's own source rather than assuming it behaves like ttyd, and
  two details would have been wrong by assumption. The client must offer TWO subprotocols: the one
  carrying the pre-shared key, which the server deliberately never selects because a selection is
  echoed in a response header, and the plain one it does select. And a message over 1 MiB is
  DROPPED by the far end with only a server-side log line, so input is chunked here rather than
  handed over whole and lost silently.

  A resize is a JSON object carrying `cols` and `rows` and nothing else, because the far end tells
  a resize from input by parsing every message as JSON. A zero dimension is never sent, since a
  refused resize falls through that parser into the PTY. The key rides a header and never a query
  string, which is the far end's own rule: a token in a URL is written into the ingress access log,
  the browser's history and any `Referer` a page leaks.

## v1.8.0-rc.30

### Fixed

- **A freshly installed node no longer finishes DEGRADED** (G28-F2). `wg-quick@wg0` was left in the
  `failed` state on every newly installed node, so `systemctl is-system-running` reported
  `degraded` until that node's first reboot. Measured 2026-08-19 on three nodes; two others that
  had rebooted were clean, which is the tell. The install brought `wg0` up by hand and only
  ENABLED the unit, so systemd never started it; `dnsmasq` and `runos-clear-link-dns` both carry
  `Wants=wg-quick@wg0.service`, their starts pulled the unit, and its `ExecStart` ran against an
  interface that already existed, which `wg-quick` refuses.

  Two halves here, the third is in nodeward. The unit's `ExecStart` is now guarded, so a pull after
  the interface exists is a no-op instead of a failure; the boot path is unchanged, because at boot
  `wg0` does not exist and `wg-quick` brings it up exactly as before. And `EnsureWg0BootOrder` now
  repairs a node ALREADY in the fleet, which nothing re-installs: `reset-failed`, `daemon-reload`,
  then `start`. The reload is unconditional, because an earlier run may have written the guarded
  unit and had its own reload fail; without it the repair would start the stale unit systemd still
  holds and fail again, leaving the node degraded through every agent start.

- **Preflight no longer blocks an install on an aligned supernet of a reserved range.**
  `idRouteOverlap` documented an "at least as specific" rule and did not implement it: it compared
  only the destination's base address, so a route to `10.96.0.0/11` was reported as overlapping the
  service range `10.96.0.0/12` and BLOCKED the install, although a /11 is less specific and loses
  longest-prefix match against RunOS's own routes. That is the one destination in all of IPv4 that
  hits the case.

### Added

- **Control traffic gets priority over session data on the node's outbound stream** (goal 31,
  starvation design decision 3). Every message a node sends takes one mutex, so a terminal
  producing output as fast as it can would compete with every status reply the node owes the
  control plane. Two classes only: control is everything the agent sends today, bulk is session
  data, and control never waits behind bulk. Bulk yields for at most 250 ms and then sends, because
  a console that never prints is as broken as one that starves the control plane. `SendToNodeward`
  keeps exactly today's synchronous behaviour and only gains a counter around the lock wait.
  Nothing calls `SendBulkToNodeward` yet; the session handling that will is the next piece.

### Changed

- **A mutex parameter that guarded nothing is gone** (no behaviour change). `stream.go` created a
  local `streamMutex`, passed a pointer to every worker, and no worker ever used it: every response
  goes out through `SendToNodeward`, which takes the package-level mutex in `outbound.go`. The
  parameter read as the lock guarding the send path while the real one sat in another file, which
  is an expensive false lead when the send path's serialisation is the fact you are grounding.

- **The `nat-collision` warning names the remedy that actually works.** It offered only "a distinct
  routable IP, or a distinct inbound UDP 51820 port-forward per node", and never mentioned the
  declared-network model, which is what two RunOS nodes behind one public address actually use and
  what goal 28 proved twice on hardware. It now prints the commands, with the node's own private
  address filled in. Every printed command was run against the real CLI before shipping.
  `--no-public-ingress` is gated on the node having no inbound path at all, and the text says
  plainly that it also removes the node from the cluster's public DNS record.

## v1.8.0-rc.29

### Fixed

- **The uninstall removes the firewall dispatch's SHADOW jump too** (goal 30 unit-8 review). A
  rename that failed mid-swap leaves `-j RUNOS-VMFW-N` in FORWARD, and the chain's `-X` then
  refuses because it is still referenced, so an uninstalled node kept a live customer-firewall
  chain. Both jumps are removed now.

## v1.8.0-rc.28

### Fixed

- **The uninstall removes the per-VM firewall chains too** (goal 30, customer-firewall-rules).
  Conductor's 076-vm-group-bridge applier now also builds `RUNOS-VMFW` in filter FORWARD and one
  `RUNOS-VMFW-<vmid>-IN` / `-OUT` chain per machine that has rules; the uninstall removes the
  FORWARD jump, every one of those chains and their `-N` shadows, so a cluster reset still leaves
  the box bare.

## v1.8.0-rc.27

### Fixed

- **The uninstall releases held assigned addresses BEFORE it removes the DNAT chain** (goal 30
  unit-7 review). The other order left a window in which the host answered ARP for a VM's public
  address while nothing forwarded it, so the internet's packets for the guest landed on the host's
  own sshd. Test pins the order.

## v1.8.0-rc.26

### Fixed

- **The uninstall removes the assigned-address machinery too** (goal 30, associate-and-disassociate).
  Conductor's 076-vm-group-bridge applier now also writes a `RUNOS-VMGRP-DNAT` chain in nat
  PREROUTING (assigned address -> the VM's pool address) and, for on-link addresses, holds the
  address on the WAN interface, recording it in `/etc/runos/vm-group-firewall/.held-addresses`.
  The uninstall releases those addresses and removes the chain and its shadow with the other
  RUNOS-VMGRP chains, so a cluster reset still leaves the box bare.

## v1.8.0-rc.25

### Fixed

- **A transient error fetching the install command list is retried, not fatal** (goal 30, G30-F3
  review). Since rc.24 a fetch that fails reports `INSTALL_ERROR`, so a nodeward restart
  (`Unavailable`) or a slow call (`DeadlineExceeded`) must not reach that path when a retry would
  have carried it through. Both are now retried with the same backoff as the "not connected" case.

## v1.8.0-rc.24

### Fixed

- **An install that dies before it fetches its command list now reports `INSTALL_ERROR`** (goal 30,
  G30-F3). The command runner already reports it when a command fails, but a fetch that fails after
  its retries, or a wait for a control plane that gives up, happens before any command runs, so the
  node stayed at `not_installed` with a dead installer: the provisioning job upstream could not
  fast-fail on it and waited out its whole readiness clock, and a first-node claim held by such a
  node could not expire on failure. Best-effort; the install still exits non-zero with the same
  message either way.

## v1.8.0-rc.23

### Fixed

- **The uninstall removes the `-N` shadow firewall chains too** (goal 30 unit-2 review). The
  076-vm-group-bridge applier now rebuilds its chains under a `-N` shadow name and renames them into
  place atomically, so a reconcile never leaves a window with no metadata/anti-spoof/cross-pool
  drops. On a clean node the shadow is already renamed away, but a build that failed mid-swap leaves
  a `RUNOS-VMGRP-*-N` chain behind; the uninstall now flushes and removes those so a reset still
  leaves the box bare.

## v1.8.0-rc.22

### Fixed

- **The uninstall removes the pool-egress NAT chain it now installs** (goal 30,
  guest-egress-without-the-pod-nic). Conductor's 076-vm-group-bridge gained a `nat POSTROUTING`
  chain (`RUNOS-VMGRP-NAT`) that masquerades guest pool egress; the uninstall now tears it down with
  the other RUNOS-VMGRP chains, so a cluster reset leaves the box bare. Same rule, same shape as the
  mangle/filter chains: whatever RunOS installs on a node, its removal is written in the same change.

### Fixed

- **The first `GetInstallCommands` after a wait gets 90 seconds, not 30** (goal 30, G30-F1 review).
  When a second control plane waits for the first and the first turns ready, the very next call is the
  expensive one: nodeward fetches the join command from the just-ready control plane. A 30-second
  deadline there could fail the install on attempt 1 with a message claiming five attempts, on exactly
  the happy path the wait exists to serve.

## v1.8.0-rc.20

### Fixed

- **Two control planes may now be started together on an empty cluster** (goal 30, G30-F1, with
  nodeward 1.6.0-rc.35). Until now the first node was elected by counting READY control planes, so
  two machines that registered before either had finished installing were BOTH told they were first,
  both ran `kubeadm init`, and RunOS reported one healthy two-node cluster that was two clusters with
  two CAs (measured on a test cluster 2026-08-17). Nodeward now hands the role to exactly one machine. The agent's
  half: a node whose install finds no ready control plane to join WAITS for one, asking again every
  15 seconds for up to 30 minutes, when nodeward says so with a `FailedPrecondition` whose message
  starts `WAIT_FOR_CONTROL_PLANE:`; every other error keeps its old meaning. And reporting
  `INITIALIZING_NEW_CLUSTER`, seconds before `kubeadm init`, is now a question: if nodeward answers
  `FIRST_NODE_CLAIM_RELEASED` (the role went to another machine while this install looked dead) the
  install stops without initialising, and if nodeward cannot be reached for two minutes it also stops,
  because starting a cluster on a guess is the defect being removed. Re-running `sudo runos install`
  then joins the cluster the other machine built.

## v1.8.0-rc.19

### Fixed

- **The uninstall removes the VM group segment firewall it was leaving behind.** Conductor's
  076-vm-group-bridge installs a conf per group, an applier, a boot unit and iptables chains jumped
  to from mangle PREROUTING and filter INPUT on both address families. Measured 2026-08-17,
  immediately after that fence was written: a full cluster reset left the unit ENABLED, the applier
  in place and both chains installed on every host, on boxes the reset had otherwise returned to
  bare. Same shape as the rvg bridge gap (R4) two rounds earlier, found the same way. The chains go
  before the files, so a boot racing the uninstall cannot re-apply from a conf that is about to
  disappear, and every step names the RUNOS-VMGRP chains explicitly so a builtin can never be
  flushed. The FORWARD chain an earlier version of the fence used is torn down too, for nodes
  provisioned before the hook moved.

## v1.8.0-rc.18

### Fixed

- **The endpointless declaration converges BOTH ways again** (adversarial review of rc.17). The
  liveness rule in rc.17 could tell a working address from a dead one, which is what R8 needed, but
  it cannot tell an address WE configured from one the kernel learned by roaming. So a peer we had
  configured with a public endpoint, re-declared as having no inbound path while that tunnel was up,
  read live for ever and its endpoint was never cleared: the declaration converged one way and not
  back, which is the failure the whole file was written about. The agent now remembers what it last
  APPLIED per peer. A peer whose applied endpoint was non-empty and is now empty has had its
  declaration changed and clears at once; a peer that was already endpointless can only be holding a
  roamed address, and there liveness rules.
- **A stepped clock no longer wipes every roamed endpoint at once.** `wg` reports the handshake as
  wall clock and so does the agent, so an NTP step, a resumed machine or a box with a dead RTC moves
  one without the other. A negative age is now read as unmeasurable rather than as stale, and
  clearing a roamed endpoint takes TWO consecutive dead readings, so one bad sample cannot cost the
  30 to 70 second outage R8 was filed about.
- **An unparseable `wg show wg0 dump` is an error, not "this node has no peers".** An empty map plans
  no removals, so a format change would have silently retired the rule that a removed node's key
  stops working, with nothing to say so.
- The liveness window is now pinned by a test that states a literal 125 s age (just past WireGuard's
  120 s REKEY_AFTER_TIME). The rc.17 tests derived their input from the constant, so the suite stayed
  green with the window set to ten seconds. Its comment no longer claims our own
  persistent-keepalive refreshes the handshake: for an endpointless peer the far side is necessarily
  the initiator, so the refresh comes from there, and 180 s is justified by REJECT_AFTER_TIME.

## v1.8.0-rc.17

### Fixed

- **A peer declared to have no inbound path no longer loses its live address on every peer sync**
  (goal 19 prod-readiness round, finding R8). WireGuard reports one endpoint field and never says
  whether the kernel got it from us or learned it from an inbound packet. The convergence plan
  read that one field, saw an address on a peer that is supposed to have none, and removed and
  re-added the peer to clear it. For a NAT'd peer that address is the whole point: the peer dials
  out and the far side learns where from, so the rule fired on a WORKING session every single
  pass.
  - Measured on a test cluster on 2026-08-17, two home nodes declared `noPublicIngress` and a third
    node in Hetzner: over 17.7 minutes the third node held no endpoint for its two peers in 23 of
    62 samples (37 % of the time), across 6 and 7 separate wipe episodes. Each episode destroyed
    the session and took 30 to 70 seconds to re-learn the address from the far side's keepalive,
    and for that whole window the node could not START a conversation with either peer. Both peers
    were etcd members of the same control plane.
  - `PlanPeerConvergence` now also reads each peer's LAST HANDSHAKE, and clears an endpoint only
    when its session is not live. A peer that has never handshaken, or whose handshake is older
    than 180 s, is still cleared, so a node that genuinely moved behind NAT still converges; a
    keepalive-driven session (every peer carries `persistent-keepalive 5`) never approaches that
    age, so a roamed address is left alone.
  - `CurrentWgPeers` becomes `CurrentWgPeerStates` and reads `wg show wg0 dump` rather than
    `wg show wg0 endpoints`, because the endpoints view does not carry the handshake time.

## v1.8.0-rc.16

### Fixed

- **A failed Kubernetes read no longer demotes the node in RunOS's records** (goal 19 review,
  finding R6). The heartbeat built `isCp`, `isWorker` and `status` from `kubectl get node
  <hostname>` through the agent's own kube proxy. Every one of them returned `false` / `false` /
  `not_ready` when that read failed. Nodeward wrote those values, so its control-plane list
  emptied, every agent's proxy lost its backends, and the remaining nodes reported `false` in
  turn. Measured on a test cluster on 2026-08-16: one of three control planes was hard powered off
  and within two minutes RunOS marked both SURVIVORS `not_ready` with `isCp=false`, refused VM
  deletes, and broke kubectl through the proxy on every node, while Kubernetes itself stayed
  healthy with etcd quorum.
  - `IsCP()` now reads the LOCAL fact first: the node is a control plane if the kubeadm static pod
    manifest `/etc/kubernetes/manifests/kube-apiserver.yaml` exists. The label read is the
    fallback for a worker.
  - A control plane reads its OWN API server (`https://127.0.0.1:6443` with `admin.conf`) before
    the proxied path, so it still reports `ready` when the proxy has no targets.
  - When every read fails the agent carries the last known role and status instead of inventing
    a demotion, and reports `unknown` only when it has never read the node object.
  - The heartbeat carries a new `rolesKnown` flag. `false` means the roles are carried, and
    Nodeward refuses to write them. An older agent omits the field and Nodeward reads its absence
    as `true`, which is the behaviour those agents already had.

## v1.8.0-rc.15

### Fixed

- **A script that finished right at its budget is no longer reported as a timeout** (goal 19
  second review, finding 25). `timedOut` was taken from the context alone, and the context always
  expires when a script runs to the end of its budget, including when the script finished at that
  moment and exited 0. The kill of the process group also returned its raw `ESRCH` when the group
  had already gone, and `exec` replaces the process's own result with whatever `Cancel` returns,
  so a clean run reported `exitCode -1, timedOut true` with the good verdict sitting in `response`.
  Conductor reads `timedOut` and throws the verdict away, so a successful step read as a hung node.
  The kill now returns `os.ErrProcessDone` for an already-dead group, and `timedOut` needs a failed
  run as well as an expired deadline.
- **A script's captured output is capped at 2 MiB per stream**, with a marker naming how much was
  dropped. Both buffers grew without limit, so a script that dumped a log held all of it in the
  agent's memory and then built a reply past nodeward's 16 MB gRPC limit, which loses the whole
  reply, verdict included, rather than the excess.
- **The uninstall's VM group bridge loop runs under `timeout 30`** like every other step that talks
  to the kernel. An `ip` wedged on a stuck netlink socket would otherwise hold the whole uninstall
  open with no way out.

## v1.8.0-rc.14

### Fixed

- **`RUN_REMOTE_SCRIPT` reports stdout, stderr and the exit code separately** (goal 19 review,
  findings 2, 3 and 6). `CombinedOutput` merged the two streams, so any script that wrote a
  diagnostic to stderr corrupted its own JSON verdict, and the exit code was thrown away, so a
  `set -e` script that aborted before printing anything read as success with an empty body. The
  response keeps `response` as stdout alone for compatibility and adds `stderr`, `exitCode` and
  `timedOut`.
- **A script run is bounded and killed by process group.** The request carries `timeoutSeconds`
  (default 15 minutes, capped at 60); the run uses `exec.CommandContext` with `Setpgid` and a
  `kill(-pid)` cancel, so a hung script no longer holds one of the five instruction workers
  forever and a grandchild cannot keep the output pipes open.
- **The uninstall removes the VM group pool bridges.** Conductor's `076-vm-group-bridge` persists
  `/etc/systemd/network/90-rvg<gid>.netdev` and `.network`; nothing removed them, so a wiped node
  still carried the units and the live `rvg*` links with their gateway addresses (measured on a lab box
  after two full resets). Scoped to the `90-rvg` prefix and to `rvg*` links, so `wg0` and the
  cilium interfaces are never touched.

## v1.8.0-rc.13

### Fixed

- **The control-plane-driven uninstall (`nodes delete`) really reboots the node now.** rc.12 ran
  the uninstall inline and rebooted from a goroutine, but the uninstall's own `systemctl stop runos`
  killed the agent process first, so the reply was never sent and no reboot happened (goal 23
  review, 2026-08-16; measured on the reset of a test cluster: every machine wiped, none rebooted).
  The handler now answers at once and runs `runos uninstall --yes` followed by `systemctl reboot`
  in a transient systemd unit that outlives the agent.
- **`runos uninstall --yes` exits non-zero on a partial wipe** even though it reboots, so a script
  cannot read a half-wiped node as clean.
- The orphaned-shim kill after `kubeadm reset` matches only Kubernetes shims
  (`-namespace k8s.io`), not a Docker daemon sharing the box, and no longer kills its own shell.

## v1.8.0-rc.12

### Fixed

- **Preflight egress verdicts are measured in the right order and say when they might be wrong**
  (goal 23 review of F4 and F28). DNS resolution is measured for every target BEFORE any probe,
  so a resolver that was slow once and is now cached no longer reads as "resolved in 1ms then
  timed out connecting (firewall)". The nine targets are probed concurrently (a fully blocked host
  reports in seconds, not minutes). When the summary blames the allowlist it now also names the
  `curl` cross-check and `--skip-check egress-endpoints` (new flag, also `RUNOS_PREFLIGHT_SKIP`)
  for the case where the same URL answers from the box and preflight is the thing that is wrong.
  The HTTP/2 guard is a hermetic negotiation test, not a struct-field assertion. The resolver
  list also reads `resolved.conf.d/*.conf` and the runtime `resolv.conf`.
- **Uninstall no longer leaves a live API server behind on the failure path** (goal 23 F9
  follow-up). After `kubeadm reset`, orphaned pods and shims are stopped before containerd is;
  every timeout kills after TERM (`timeout -k`); the partial-uninstall path reboots with `--yes`;
  the control-plane-driven uninstall (nodes delete) logs its error and reboots instead of
  returning silently. The `wg-quick@wg0` instance unit and its drop-in are removed.

## v1.8.0-rc.11

### Added

- **Peers can carry the VMs they host** (goal 27, vm-group-range-routing). A peer entry may now
  include `extraAllowedIps`: the pool addresses of the virtual machines that node currently hosts.
  The agent folds each into the peer's WireGuard `allowed-ips`, adds a kernel route per address
  (protocol 201, converged exactly like the peer routes), and allows the VM group's /24 through
  ufw beside the peered cluster ranges. Every extra address is validated like the primary: peer
  fields are untrusted input to a root exec. An agent older than this release ignores the field;
  its own mesh is intact and only the VMs behind the peer are out of its reach.

## v1.8.0-rc.10

### Fixed

- **`runos sync vpn` converges the peer ufw rules too.** rc.9 added the peered-cluster ufw rules on
  the streamed peer set only, so the manual repair tool fixed the routes but not the firewall.
  Measured on a Hetzner node with ufw active, peered to another cluster: hand-deleting the rule cut
  the far cluster's DNS ("no servers could be reached"); `runos sync vpn` re-added the rule and the
  query answered again; revoking the peering removed the peer and the rule inside the push.

## v1.8.0-rc.9

### Changed

- **The stale wg1 user VPN range is no longer guarded at join** (goal 27, wg1-user-vpn-range-preflight).
  Preflight refused a host whose LAN overlapped the hardcoded `172.24.200.0/21`, which is stale now
  that user VPN addressing is account-scoped and pooled in conductor. The check moved to the control
  plane the same way the wg0 `172.24.0.0/16` check did: conductor refuses a VPN-server install onto a
  node whose reported networks overlap the account's real user VPN range. A machine on
  `172.24.200.0/24` now registers without a false refusal. The two Kubernetes ranges stay guarded.

### Fixed

- **A node with ufw active no longer drops a peered cluster's traffic** (goal 27, peering-loose-ends).
  The install-time ufw rules allow this node's own range and the legacy `172.24.0.0/16` only, so a
  peered cluster's globally-unique range was dropped even with the kernel route in place. On every
  `SET_VPN_PEERS` the agent now converges `ufw allow` rules for the /24 of each out-of-prefix peer,
  tagged with a marker comment and added and removed with the peering. A no-op when ufw is absent or
  inactive, and it never touches an operator's own rules.

### Removed

- **The stale `node_agent_installer.sh` and `node_agent_updater.sh` copies.** Nothing read them; the
  scripts a node actually runs are `templates/install.sh` and `templates/update.sh` in the templates
  repo, and the in-repo copies had drifted from them in both directions.

## v1.8.0-rc.8

### Fixed

- **wg0 comes up at boot again.** The stock `wg-quick@.service` is `After=nss-lookup.target`,
  dnsmasq provides that target, and RunOS orders dnsmasq after wg0 (it binds wg0's address). That
  is an ordering cycle, and systemd breaks it by deleting wg0's start job: measured on a Hetzner
  Ubuntu 24.04 node, "dnsmasq.service: Job wg-quick@wg0.service/start deleted to break ordering
  cycle", so a rebooted node ran about 105 seconds with no overlay until dnsmasq's start-pre timed
  out and its restart re-pulled the tunnel. The agent now restores nodeward's INSTANCE unit
  `/etc/systemd/system/wg-quick@wg0.service` on every start, byte-identical to what a fresh
  install writes: the stock template with nss-lookup.target removed, shadowing the template for
  wg0. A drop-in cannot do this, because systemd lets a drop-in add dependencies but never remove
  them (rc.7 tried that and it did not take, which is why rc.7 was never advertised beyond the
  minutes it took to measure). The old drop-in is removed with it. One read on a healthy node; a
  write plus `daemon-reload` on a node installed before the unit. wg0 never needed name
  resolution: every endpoint RunOS distributes is an address.

### Changed

- The "could not read wg0's own prefixes" message during install is now informational. The peer
  set can arrive before wg0 exists once per install; the next peer set converges the routes.

## v1.8.0-rc.7

Superseded by rc.8 within the hour: its drop-in reset of `After=` did not take effect, because
systemd does not let a drop-in remove a dependency. Do not advertise.

## v1.8.0-rc.6

### Added

- **Kernel routes for peers outside this node's own overlay range, so cluster peering can carry
  traffic.** wg0 comes up with the cluster's own /24 as its only route, and `wg set` adds no
  routes, so a peer from a PEERED cluster was accepted by WireGuard's allowed-ips and then
  unreachable: the kernel sent its traffic out the default gateway while the tunnel looked up.
  Every peer whose address is outside wg0's own prefixes now gets a /32 route on wg0, tagged with
  its own routing-protocol number (201) so it can be listed and removed without touching anything
  else, and the routes converge to exactly the peer set: a withdrawn peer loses its route. On a
  cluster with no peerings this is a no-op. The control plane withholds cross-cluster peers from
  any pair where either agent is below this version, because a route on one side alone is a
  tunnel that sends and cannot receive.

### Changed

- **`runos sync vpn` now converges the peer set exactly, like the agent stream does.** It was
  additive, so a node that fell back to manual sync kept retired peers and stale endpoints the
  stream path had already cleared. Both paths now plan the same removals and the same routes.

## v1.8.0-rc.5

### Changed

- **The join-time clash check moved to the control plane, and the range is now chosen to avoid the
  machine.** `runos preflight --cluster-cidr`, added one release ago in v1.8.0-rc.4, is REMOVED. It
  was the wrong shape: it carried a fact from the authority through the install command, and a
  machine checking itself can only ever refuse.

  The node now reports the networks it already has (`uc/hostnet`: every interface address and route
  destination, excluding RunOS's own wg0, Cilium and CNI links) as part of registering. The control
  plane does the rest. For a cluster's FIRST node those networks decide which overlay range is
  handed out, so the first machine in a cluster can no longer collide with its own cluster at all.
  For a later node they are compared against the range the cluster already holds, and a collision
  refuses the registration before anything is installed. See ADR-0003.

  RunOS's own interfaces are excluded deliberately. wg0 holds an address inside the cluster's
  overlay range, so reporting it would make every REINSTALL of an existing node look like a
  collision with its own cluster.

  Preflight keeps the two ranges that really are identical on every cluster, the Kubernetes pod
  range `172.25.0.0/16` and service range `10.96.0.0/12`, because checking those needs no facts
  from anywhere. It no longer guards `172.24.0.0/16`, which no cluster created since the address
  pool landed has used.

  An older agent sends no networks, and the control plane then chooses a range blind, exactly as
  before. Nothing that joins today stops joining.

## v1.8.0-rc.4

### Fixed

- **The join-time clash check guards the range the cluster actually holds.** Preflight refuses a
  node whose own LAN or routes collide with a range RunOS allocates from, because that collision
  surfaces only AFTER the install, as duplicate routes that break the node mesh, the CNI or
  service routing.

  The guarded list named `172.24.0.0/16`, which was right while every cluster overlay came out of
  that block. Ranges are drawn at random from the whole of RFC1918 since the address pool landed,
  so the constant was wrong in both directions at once. It refused a host on `172.24.x`, which the
  pool excludes and only legacy clusters use. And it could not refuse a host whose LAN is the
  range the cluster actually got, which is the collision the check exists to prevent.

  `runos preflight --cluster-cidr <cidr>` now takes the cluster's own range from the control
  plane and guards that instead. It is strictly narrower: a legacy cluster passes its
  `172.24.<octet>.0/24` and the rest of the /16, which belongs to other clusters, stops being
  this node's problem.

  Omitting the flag keeps the exact behaviour of every previous release, so a node that joins
  today cannot start failing. The installer probes for the flag before passing it, so a cluster
  pinned to an older agent is unaffected.

## v1.8.0-rc.3

### Fixed

- **Multus is recognised as RunOS's own CNI plugin, rather than by luck.** The `existing-k8s`
  preflight blocks an install when it finds a CNI config it does not recognise, and that block is
  deliberately EARLIER than the wipe that would have cleared it. So a config RunOS put there
  itself has to be recognised, or a node becomes uninstallable by its own leftovers.

  Recognition depended on the word `cilium` appearing somewhere in the file. For Multus that was
  luck: Multus in auto mode writes `00-multus.conf` by embedding the existing default CNI config
  as its delegate, and that embedded copy normally mentions Cilium. A change in Multus's generated
  format would have made every node that had VM networking uninstallable, and the failure would
  present as a refusal to start rather than as anything resembling a bug.

  Multus is now named outright, so recognition no longer depends on what a third-party binary
  happens to write. A planted foreign CNI config is still foreign, which is the case the block
  exists for.

## v1.8.0-rc.2

### Added

- **A peer may now have no endpoint.** Peer configuration required a valid endpoint IP and always
  emitted `endpoint <ip>:51820`. A node behind NAT with no inbound path has no endpoint anyone can
  dial, so such a peer was left out of the peer set ENTIRELY, its public key included. The far
  side had therefore never heard of it, and rejected its opening packet instead of authenticating
  it.

  An empty endpoint now configures identity only: the key and allowed IP are applied and no
  endpoint argument is emitted at all. The NAT'd node dials out, the far side recognises the key,
  and WireGuard learns the endpoint from the authenticated traffic. The existing 5 second
  keepalive is what then holds the NAT mapping open.

  This is not a relaxation of validation. A supplied endpoint is still checked exactly as before,
  so nothing untrusted reaches the command line either way.

### Fixed

- **The peer set now converges to exactly what was sent.** The update was purely additive: it
  configured the peers it was given and removed nothing. Two consequences, both permanent and
  both silent. A retired node stayed a peer, so a machine removed from the cluster kept a working
  key. And a peer once given the wrong endpoint kept it forever, because there was no way to say
  "no endpoint". A declaration you can toggle one way but not back is not a declaration.

  Clearing an endpoint is done by removing the peer and adding it back, because WireGuard has no
  command that unsets one: `wg set` can overwrite an endpoint, never remove it. A peer that is
  already endpointless is left alone rather than churned, so a live session is not dropped for
  nothing.

  Failing to read the current peers plans NO removals. Treating "could not read" as "no peers are
  configured" would tear down every working tunnel on the node, so the unknown case fails toward
  leaving things alone.

## v1.8.0-rc.1

### Removed

- **The cluster VIP is gone.** Nothing ever connected to it. The address was assigned to `wg0` on
  an elected node and failed over carefully between nodes, and a search of every RunOS repo found
  no consumer: conductor had no reference to it at all, and the place a cluster VIP would normally
  be used, the Kubernetes API endpoint, is reached through DNS and an haproxy on every node
  instead.

  Keeping it was not free, which is what decided it. It was the only thing in the agent that
  assumed a node's address begins `172.24`, and therefore the only reason changing a cluster's
  address range required a fleet update first. It also carried a live defect: the VIP pinned host
  `.254` while nodes are allocated `1..254` inclusive, so the 254th node in a cluster would have
  taken its address. Removing the feature makes that defect cease to exist, and all 254 host
  addresses are now genuinely usable.

  Gone with it: the VIP package, the assign and release instruction handlers, the holder query on
  connect, and the self-drop after repeated heartbeat failures. Nodeward answers "not the holder"
  to any agent that still asks, so a node running an older agent releases the address by itself
  rather than being left holding a stale one.

### Fixed

- **Preflight stopped blocking installs on a network that was fine.** The egress check built its
  own HTTP client, and setting `DialContext` on a Go transport switches OFF the automatic HTTP/2
  upgrade, so preflight spoke HTTP/1.1 while every other tool on the box spoke HTTP/2. GitHub
  drops HTTP/1.1 from some hosts and returns an empty reply, which Go surfaces as `EOF`, so the
  check reported

      BLOCKED [egress-endpoints]: Cannot reach required HTTPS endpoint(s) on 443:
        - github.com (the node binary release): Get "https://github.com/": EOF

  while `curl https://github.com/` on the same machine returned 200 five times out of five, and
  the remediation text told the operator to open a firewall that was already open. The client now
  sets `ForceAttemptHTTP2`, so it matches real egress behaviour, which is the only reason this
  client exists.

  A single dropped connection also used to block an install outright. These hosts demonstrably
  drop connections intermittently, so a verdict that severe now takes three attempts before it is
  believed. (Goal 23, F28.)

### Changed

- **A node whose LAN collides with the pod or service range is now refused at join.** The
  join-time conflict check guarded only the WireGuard overlay ranges, so a node sitting in
  `172.25.0.0/16` (pod) or `10.96.0.0/12` (service) passed preflight and then collided AFTER
  install, when Cilium or kube-proxy claimed the same addresses. Both ranges are hardcoded on
  every cluster and neither was guarded. Finding out after install costs a dirty machine and a
  manual clean; finding out at join costs a sentence. The check is renamed `reserved-subnets`
  because it no longer covers WireGuard alone.

  The message now names the range AND what uses it, built from the guarded list rather than
  written out in prose, so adding a range can never leave the message describing a set it no
  longer guards. The most specific range wins, so an address in the wg1 `/21` is reported as
  the `/21` rather than the `/16` that contains it, which used to send an operator to the
  wrong remedy.

  Two things are deliberately NOT reported. A LAN that merely CONTAINS a reserved range (a
  provider `/8`, which is routine) is left alone, because RunOS installs more specific routes
  and longest-prefix match sends the traffic the right way; flagging it would refuse nodes
  that work. And RunOS's own CNI interfaces are skipped alongside the WireGuard ones, because
  `cilium_host` holds a pod-range address that survives `kubeadm reset` until the node
  reboots, so counting it would block a re-install on state RunOS itself created.

  Verified on bare metal against a live cluster: a pod-range and a service-range interface are
  each blocked with the interface named, a `10.0.0.5/8` interface is not, and a running node
  whose `cilium_host` holds `172.25.0.203/32` reports no conflict.

- **The check says so when it could not read the host's addresses or routes.** Both readers
  failed open and silently, so a missing or too-old `ip` command produced a pass that read as
  "no conflict" and proved nothing.

## v1.7.2

### Fixed

- **Two control-plane nodes can join at the same time.** `kubeadm init phase upload-certs
  --upload-certs` generates a FRESH key on every call and re-encrypts the shared
  `kubeadm-certs` Secret with it, so a second control-plane join starting while the first
  was still downloading invalidated the key the first had been handed:

      error execution phase control-plane-prepare/download-certs: error downloading certs:
        error decoding secret data with provided key: cipher: message authentication failed

  Reproduced twice on bare metal, forty seconds apart on the second occasion. The cost was
  worse than one failed install: the failed attempt left the box dirty AND created a
  duplicate node record, so the retry was then blocked by preflight until the machine was
  cleaned by hand. The upload now passes an explicit `--certificate-key`, cached for an hour
  (well inside kubeadm's own two-hour expiry on the Secret), so two joins are handed the same
  key and the second upload re-encrypts with the key the first is already using. That removes
  the race rather than narrowing its window, which is all a check can do.

## v1.7.1

### Fixed

- **Preflight no longer calls a dead DNS resolver a firewall block.** On a node that had
  belonged to a RunOS cluster, the egress check reported eight endpoints as
  `timed out (likely firewall/proxy block)` and told the operator their allowlist was
  missing entries. Nothing was blocked: `curl https://github.com --resolve
  github.com:443:140.82.121.4` returned 200 in 0.070s and the same URL with DNS returned
  200 in 5.078s, because `/etc/systemd/resolved.conf` still carried the WireGuard address
  of a dnsmasq belonging to a deleted cluster. Every lookup waited out the dead server
  before falling back, and eight endpoints times five seconds blew the check's budget. The
  check now resolves each host first and MEASURES it, so it can tell a name that did not
  resolve from a resolver that is merely slow from a connection that really was blocked,
  and when DNS is the cause on every failing host it says so and points at the file on the
  machine rather than at a network team. RunOS writes that line itself and nothing removes
  it, so the operator most likely to meet this is the bare-metal customer reusing their own
  hardware.

- **Uninstall releases the CSI block mounts before `kubeadm reset`.** `kubeadm reset` cannot
  unmount the CSI volumeDevice bind mounts a virtual-machine disk leaves behind, so an
  uninstall failed on ANY node that had ever hosted a VM. Deterministic, measured on four
  hosts. The uninstall then correctly refused to reboot, and the node was left with
  kube-apiserver still LISTENING on 6443 and cilium-agent still running, because stopping
  containerd does not stop its reparented shim children. The kubelet is now stopped, DRBD
  devices are dropped and everything under `/var/lib/kubelet` is lazy-unmounted first.

- **Both remedies for a stuck port now say to reboot.** The `ports-free` preflight told the
  operator to run `sudo kubeadm reset -f`, which is the step that had already failed and
  which cannot kill an orphaned process or remove an interface a live cilium-agent
  recreates. The partial-uninstall remedy said to re-run the uninstall, which cannot clear
  it either. Only a reboot does, and neither message suggested one.

## v1.7.0

### Added

- Remote `RESTART_SERVICE` instruction. Nodeward (driven by the console/CLI) can
  restart the runos agent on a node. The handler acknowledges first, then
  schedules the restart as a detached transient systemd unit (`systemd-run`) so
  the ack flushes over the instruction stream before the process exits, and the
  unit comes back under `Restart=always`. Recovers a node whose VPN/network is
  stuck (e.g. after a wake-from-hibernate) without SSH.

### Fixed

- Wake-from-hibernate VPN recovery. The WireGuard peer sync now runs on every
  Nodeward (re)connect plus a slow periodic self-heal ticker, instead of a
  one-shot at startup. Previously a node that booted before its network was
  routable ran the startup sync too early, failed silently, and left its peer
  table empty/stale until a manual `systemctl restart runos`.
- systemd ordering: the unit now waits for `network-online.target` (was
  `network.target`), which fires before the NIC has a routable address. The
  updater migrates already-installed units.
- systemd start-rate limiting disabled (`StartLimitIntervalSec=0`) so an explicit
  or self-restart cannot trip `DefaultStartLimitBurst` and leave the unit failed
  ("start request repeated too quickly").

## v1.6.1

### Fixed
- **The apt-sources preflight check no longer hard-blocks an install on a
  transient mirror-probe timeout.** The mirror-root HEAD probe was a single
  6-second shot that also followed redirects, so on a fresh node whose
  networking was still converging (or whose mirror root 301s to a host apt
  never contacts, like security.ubuntu.com to www.ubuntu.com) it could time
  out and abort the install even though apt itself was healthy. The probe now
  treats any HTTP response (including a redirect, without following it) as
  proof of reachability and no longer blocks on its own: the real
  `apt-get update` (now run under its own generous 75s budget instead of the
  generic 8s exec cap) is the decider. Genuinely broken apt egress still
  blocks, now with accurate attribution listing the unreachable mirrors, and
  a probe blip that apt survives is logged as transient and the install
  proceeds.

## v1.6.0

`runos update` with no `--version` now updates to the version advertised by the
control plane. It resolves the exact tag conductor advertises for the node's
account (`GET {conductor}/{aid}/node-agent-version`) and installs that, verified
against the release `checksums.txt` exactly like an explicit `--version`. It is
never a floating "latest": if the advertised version cannot be resolved (no
conductor URL, network/HTTP error, empty or unparseable body) the update fails
closed rather than guessing.

Previously a bare `runos update` errored with "no target version was provided"
while the command's own help promised advertised-resolution it did not implement;
both are now fixed. Passing an explicit `runos update --version vX.Y.Z` is
unchanged. The conductor URL is taken from `client.server.conductor`, or derived
`get.` -> `api.` from the installer URL, so this works on existing node configs
that have no explicit conductor entry.

## v1.5.5

### Fixed
- **Deleting the control-plane node that holds etcd leadership no longer orphans its
  etcd member.** etcd refuses to cleanly remove the member that is the current raft
  leader, so the node-delete abandon phase's `member remove` silently no-op'd and left
  a permanent orphan voting member (quorum stayed inflated, so the cluster tolerated
  fewer real failures, and an operator had to remove the member by hand). Reproduced
  live 2/2 when deleting the leader, 0/2 on non-leaders. `RemoveEtcdMemberDirect` now
  detects when the target is the current leader and transfers raft leadership to a
  healthy, started, non-learner survivor first (`etcdctl move-leader`, directed at the
  leader's own client endpoint, since move-leader must hit the current leader), waits
  for leadership to settle off the target (~10s), then removes it against the local
  endpoint as before. If no eligible transferee exists or leadership does not move, it
  errors WITHOUT removing rather than orphaning, so the caller retries/aborts.
  Non-leader removals (live or already-dead) are unchanged.

### Removed
- **Removed the `REINSTALL_NODE` whole-node reinstall handler.** The whole-node
  reinstall feature was killed; its instruction handler and stream wiring are gone.

## v1.5.4

### Fixed
- **Preflight clock-skew now self-heals instead of blocking automated provisions.**
  A freshly-provisioned cloud node often boots before its clock is NTP-synced; the
  clock-skew preflight check then BLOCKED with "sudo timedatectl set-ntp true" — fine
  for a manual install, but a dead end for automated cloud provisioning (add-server)
  where there is no operator to run it (and no console feedback). The check now enables
  NTP (`timedatectl set-ntp true`) and waits up to ~45s for sync before re-checking,
  failing only if the clock genuinely will not sync (e.g. NTP egress on UDP 123 blocked).

## v1.5.3

### Fixed
- **`runos uninstall` is now idempotent — it no longer wedges on a half-uninstalled
  node.** Two load-bearing steps failed on *every* retry once their targets were
  already gone: `kubeadm reset` exited 127 when kubeadm was absent, and `purge
  packages` exited 100 ("Unable to locate package") once the Kubernetes apt repo had
  been removed by a prior partial run, so apt could no longer resolve the names. Both
  now treat "already removed" as success: kubeadm reset is guarded by `command -v
  kubeadm`, and the purge targets only the packages dpkg still tracks. The `rm -rf`
  wipes now stop kubelet/containerd first, lazy-unmount any live pod-volume mounts
  under `/var/lib/kubelet`, and assert the target is actually gone, so a busy mount or
  immutable file can no longer turn a re-runnable cleanup into a permanent "partial
  uninstall". Net effect: `runos uninstall` succeeds (and clears `/etc/runos`, then
  reboots) regardless of how partially-uninstalled the node already was.

## v1.5.2

### Fixed
- **`runos uninstall` now actually removes `/etc/runos` (the node's identity).**
  The full uninstall wiped Kubernetes, WireGuard, packages and network but LEFT
  `/etc/runos/config.yaml` (the NID) and the mTLS client cert + CA behind, even
  though the function's contract said a full uninstall "clears RunOS
  configuration and certificates" (it was never implemented). So an uninstalled
  node still looked registered, and the NEXT install was correctly BLOCKED by the
  `already-registered` preflight check. Uninstall now removes `/etc/runos`, so
  uninstall -> reinstall works without a manual `sudo rm -rf /etc/runos`.

## v1.5.1

### Fixed
- **`runos update` no longer pipes a remote script into root bash.** The
  self-update previously did `curl <installer>/update | sudo bash`, trusting an
  unverified remote script as root (a root-RCE vector if the installer host were
  compromised). It now, entirely in Go: downloads the exact release binary
  (`nodeagent-linux-<arch>`) from GitHub Releases, verifies its sha256 against
  the release's `checksums.txt`, and only on match atomically swaps
  `/usr/local/bin/runos` (temp file + rename) and restarts the service. Fails
  closed with a clear message + non-zero exit on any download/checksum/restart
  error.

## v1.5.0

Structured node logs. Install-command failures now send a stable machine error
code + plain-language cause + remedy as structured fields (not just free text)
to Nodeward, so the console node page renders an actionable Cause / Try / code
block and support can match on a stable code.

### Added
- `commons.classifyCommandFailure` returns a stable `code` (NA_APT_LOCK,
  NA_DISK_FULL, NA_NET_UNREACH, NA_PKG_NOTFOUND, NA_HELD_PKGS, NA_PERMISSION,
  NA_KUBEADM, NA_CONTAINERD, NA_REPO_GPG, NA_GENERIC) alongside the cause+remedy.
- `backend.AddNodelogStructured` sends `code`/`cause`/`remedy`/`docs_url` on the
  L2SEC `AddNodelogRequest` (new proto fields 20/25/30/35); the plain
  `AddNodelog` wrapper is unchanged for existing callers. Back-compatible.

## v1.4.0

CLI quality pass: every `runos` subcommand audited (132 findings) and brought to
an enterprise bar — correct exit codes, no panics, single clean failure block,
consistent stdout/stderr, optional `--json`, and TTY-aware color. Validated live
on registered + unregistered nodes.

### Added
- `--json` output for `status`, `version`, `logs` (raw JSONL), `etcd list`,
  `kubeproxy list`; `runos --version`/`-v`.
- TTY/`NO_COLOR`-aware coloring: piped/redirected/CI/systemd output is now plain
  text automatically (no raw ANSI escapes); interactive terminals keep color.
- `Args: cobra.NoArgs` on commands that take no positionals, so a stray argument
  errors with a non-zero exit instead of being silently ignored.

### Fixed
- **No more panics on recoverable conditions.** `backend.NodewardL2Sec()` returns
  cert/key/CA load errors instead of `panic()`, so `agent`/`test`/`status`/
  `certificate renew` on an unregistered or half-installed node give a clear
  message and a non-zero exit rather than a Go stack trace.
- **Correct exit codes.** `status`, `sync vpn`, `etcd list/remove`, `kubeproxy
  list/refresh`, `update`, `uninstall`, `certificate renew`, `test`, `agent` were
  `Run` (always exit 0); converted to `RunE` so a real failure exits non-zero
  (CI/`&&` gating now works).
- **One failure block, not three.** Root sets `SilenceUsage`/`SilenceErrors` and
  failures route through a single `roslog.Fail` block (no duplicate generic line,
  no cobra usage dump).
- **Real bugs:** `register --control-plane` was parsed but ignored; `status`
  wrote a remote nodelog on every read; `uninstall` reported success even when
  destructive steps failed; `setconfig` couldn't create config on a fresh node;
  `etcd remove` had an else/Help() control-flow bug; `update`/`kubeproxy` reported
  success on no-op. All fixed. Diagnostics now go to stderr, data to stdout.

## v1.3.0

Install-flow robustness, round 2: catch almost everything in preflight before
anything is installed, and make every message plain-language and actionable so a
failed install reads as an unmet prerequisite, not a broken product. Validated
live on Ubuntu 24.04 (healthy node passes clean; induced failures each block with
a clear message).

### Added
- **Preflight expanded to 44 checks** with a collect-all runner: it reports
  EVERY blocking issue in one pass (instead of fail-fast, one-per-rerun), while
  fatal prerequisites still stop early. New coverage for the realistic ways an
  install fails before installing: HTTP-proxy vs direct-gRPC egress, high-port
  (9191/9192) vs 443 egress, the full HTTPS endpoint set (Go net/http, not curl),
  DNS answer sanity; systemd-as-init, /proc+/sys mounted, cgroup v2 + controllers,
  REAL kernel-module load (not dry-run), writable sysctls, Linux capabilities,
  container/WSL detection; /var space+inodes, mount exec/ro flags, swap
  persistence in fstab, RAM pressure, entropy, etcd fsync, ulimits; existing-k8s
  leftovers, already-registered, install lock, immutable target paths, cloud-init
  completion, L1Sec CA validity, base tooling; hostname validity+persistence,
  machine-id, resolv.conf/nsswitch, wireguard subnet overlap; apt usability,
  firewall posture, rp_filter.
- **Support line on every failure** (`roslog.SupportLine`): preflight, register
  and install failures now end with how to reach support@runos.com if it looks
  like a RunOS bug rather than an environment issue.

### Fixed
- **`register` no longer panics** on a missing/corrupt/unpinned L1Sec CA or a
  dial failure — it prints a clear `FAILED:` block and exits non-zero.
- **Customer-facing install-failure messages are plain language.** A failed
  install command used to push a raw `Command failed:/Error:/Output:` blob to the
  node's console page; it now shows a classified cause + `Try:` remedy (apt/dpkg
  lock, no space, DNS/network, package-not-found, held packages, permission,
  kubeadm preflight, containerd/CRI, GPG/repo), with the full raw detail kept in
  /var/log/runos.log.

## v1.2.0

Manual-install robustness: defensive preflight, honest failure reporting, clear
actionable errors, and Ubuntu 26.04 support. Validated by real installs on
Ubuntu 24.04 and 26.04.

### Added
- **Ubuntu 26.04 support.** Preflight now admits 22.04/24.04/**26.04** (was a
  hard block on anything but 22.04/24.04). A unified `/etc/os-release` parser
  (ID + VERSION_ID) replaces the two divergent parsers; a genuinely-unsupported
  OS fails with a message naming the detected OS + the supported set. Validated:
  a full install on Ubuntu 26.04 reaches a Ready control-plane node (k8s 1.35.4,
  containerd 2.2.2).
- **Preflight checks** with clear remedies: not-root, CPU arch (amd64/arm64),
  swap enabled, required ports in use (6443/10250/2379/2380/6446 + udp
  51820/8472), clock/NTP skew, and Nodeward host:port reachability (classifies
  DNS-fail vs refused vs firewall). Cheap/local checks run before network ones.

### Fixed
- **Honest failure reporting (the "install said success but the node never came
  up" bug).** The on-node installer now checks the exit code of every step
  (register + install were previously unchecked) and only prints the success
  banner if all passed; otherwise it prints a `FAILED: <step>` block and exits
  non-zero. The `install`/`register` cobra commands now exit non-zero on failure
  (were exit 0), `log.Fatalf`/`panic` on recoverable errors are replaced with a
  structured `FAILED: <step> — Cause — Try` block, and gRPC registration errors
  map to actionable messages (bad/expired token, bad --aid, Nodeward
  unreachable).
- **Register flag validation:** empty/missing `--token`/`--aid`/`--server` are
  rejected up front (an empty `--server` no longer silently persists an empty
  Nodeward host).

## v1.1.1

### Fixed
- `uninstall` no longer stalls for minutes. All package removals are now a single
  non-interactive `apt-get` (was five separate, lock-contending invocations), and
  every potentially-blocking step (kubeadm reset, systemctl, netplan, apt) is
  bounded by `timeout` so a wedged step can't hang the whole uninstall. Also
  removes the previously-missed `wireguard-tools`. Measured ~12s end to end on a
  control-plane node (was minutes).

### Security
- `runos uninstall` now requires `--yes` (or an interactive "yes" confirmation)
  before it wipes Kubernetes/etcd and reboots, so a bare invocation can't destroy
  a node by accident. The nodeward `UNINSTALL_NODE` instruction path is
  unaffected.

## v1.1.0

Security hardening pass (file permissions, secret logging, instruction-handler
input validation, transport trust, and connection resilience). No on-wire
protocol change.

### Security
- The mTLS private key (`/etc/runos/mtls.key`) and the agent log
  (`/var/log/runos.log`) are now created `0600` (were world-readable `0644`).
  The key is also re-tightened to `0600` on every agent startup, so already
  deployed nodes are remediated on the next restart.
- Removed cleartext logging of certificate/key PEM material; command and script
  logging now redacts secret-bearing values (`PASSWORD=` / `TOKEN=` / ...).
- `RUN_REMOTE_SCRIPT` no longer builds `curl … | bash`: the script id/path is
  validated and the fetched script runs argv-style (no shell string).
- `RUN_WEB_REQUEST` blocks loopback / link-local / cloud-metadata targets
  (dialing the resolved IP to defeat DNS-rebinding) and ignores caller-supplied
  TLS-skip.
- `REINSTALL_NODE` writes its command to a root-only `0600` script rather than
  interpolating it into a systemd unit.
- `UPDATE_DNSMASQ` (directive allow/deny-list) and `INSTALL_HELM_CHART`
  (https-only, internal-IP block, name validation) now validate their inputs.
- The L1Sec public CA is verified against a pinned SHA256 (set at release;
  warn-only until set). TLS minimum version raised to 1.2.

### Changed
- The agent now reconnects in-process with capped exponential backoff instead of
  exiting on a transient stream/connection error and relying on a systemd
  restart, so network blips no longer cause full process restarts (and a re-run
  of VPN sync). Dial is bounded by a timeout.

## v1.0.0

First public release of the RunOS node agent.

- Source-available under the Elastic License 2.0.
- Published as attested `linux/amd64` + `linux/arm64` binaries on GitHub
  Releases, built by GitHub Actions on a `v*` tag with a keyless Sigstore
  build-provenance attestation and a `checksums.txt`. The installer downloads the
  exact release the control plane selects and verifies its checksum before
  installing.
- Pre-release tags (`-rc.N`) publish a hidden release candidate: pushed and
  pinnable by exact version, and excluded from the "Latest release" pointer.
- Verify a released binary with:
  `gh attestation verify nodeagent-linux-amd64 --repo runos-official/nodeagent`.

## v0.23.17

Baseline of the public release pipeline.

- Distribution moves to GitHub Releases: each `v*` tag publishes raw linux
  binaries `nodeagent-linux-amd64` and `nodeagent-linux-arm64` (built
  `CGO_ENABLED=0`, `-trimpath`, stripped) plus a `checksums.txt`. The on-node
  installer downloads the release asset directly, so a release is the deploy of
  the artifact.
- Build and version are now driven by the git tag: `version.Version` is injected
  at build time via `-ldflags` (it defaults to `dev` for local builds) instead
  of being hardcoded.
- Releases carry a keyless Sigstore build-provenance attestation bound to each
  binary's sha256, verifiable with
  `gh attestation verify nodeagent-linux-amd64 --repo runos-official/nodeagent`.
- Pre-release tags (`-rc.N`) publish a hidden release candidate: the binaries are
  pushed and pinnable by exact version, but the release is flagged a GitHub
  prerelease and excluded from the "Latest release" pointer, so the fleet keeps
  tracking the latest stable while testers opt in by pinning the exact version.
- `runos update` gains a `--version` flag to pin an exact release tag; without it,
  the agent updates to the advertised version as before.
- Rolling the live fleet stays gated downstream (foreman advertises
  `NODE_AGENT_VERSION`; a per-cluster pin is applied via conductor); publishing a
  release does not roll the fleet.
