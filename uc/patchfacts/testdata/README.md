# Where these fixtures come from

Every fixture here is real command output. A fixture somebody invents tests the
author's expectation and nothing else, so the provenance of each file is
recorded below, and so is every change made to the captured bytes.

## Captured on a running RunOS node, Ubuntu 24.04.4, a control plane

Read only, on 2026-11-08. The node held the three Kubernetes packages, had its
automatic package units masked, carried no pending reboot, and its package
metadata was about six days old.

| File | Command |
| --- | --- |
| `apt_get_s_upgrade.txt` | `apt-get -s -o Debug::NoLocking=true upgrade` |
| `apt_get_s_upgrade_ignore_hold_inst_lines.txt` | the same call with `--ignore-hold`, kept to the `Inst` lines and the two summary lines. It is here to show what an upgrade list looks like when it DOES carry a held package, which the plain call never prints. |
| `apt_cache_policy_indexes.txt` | `apt-cache policy` |
| `apt_cache_policy_packages.txt` | `apt-cache policy <the 87 waiting package names>` |
| `apt_mark_showhold_kube_trio.txt` | `apt-mark showhold` |
| `dpkg_query_held_versions_kube_trio.txt` | `dpkg-query -W -f='${Package} ${Version} ${db:Status-Status}\n' kubeadm kubectl kubelet` |
| `dpkg_query_kernels_generic.txt` | `dpkg-query -W -f='${Package} ${Version} ${db:Status-Status}\n' 'linux-image-*'` |
| `apt_config_periodic_ubuntu_default.txt` | `apt-config dump APT::Periodic` |
| `apt_history.log` | `/var/log/apt/history.log` |
| `systemctl_show_masked_units.txt` | `systemctl show --property=Id,LoadState,UnitFileState,ActiveState` for each of the five automatic package units |

## Captured on a second running RunOS node, Ubuntu 24.04.5, a control plane

Read only, on 2026-11-08. That node held six packages, not three, and its kernel
meta package is `linux-image-virtual` rather than `linux-image-generic`.

| File | Command |
| --- | --- |
| `apt_mark_showhold_six_packages.txt` | `apt-mark showhold` |
| `dpkg_query_held_versions_six_packages.txt` | `dpkg-query -W -f=...` for those six names |
| `dpkg_query_kernels_virtual.txt` | `dpkg-query -W -f=... 'linux-image-*'` |
| `systemctl_show_not_masked_units.txt` | `systemctl show ...` for three units on that node that are NOT masked. It is the captured value vocabulary of a loaded and enabled unit, which no RunOS node's automatic units show, because RunOS masks them. |

## Two changes to the captured bytes, both to keep an identifier out of a public repo

1. `apt_history.log`: the `Requested-By:` line named the operator's account. The
   name is replaced with `operator`. The line is kept, because the parser has to
   tolerate it.
2. The regional Ubuntu mirror host in the apt output is replaced with
   `archive.ubuntu.com`, the same way in every file. The describe text is an
   opaque key that the index map and the version table are joined on, so the
   rewrite changes no behaviour under test, as long as it stays consistent.

Nothing else was edited.

## Measured in a Debian 12 container, apt 2.6.2, on 2026-12-01

| File | What it is |
| --- | --- |
| `apt_periodic_cases.txt` | 50 cases. Each case gives the apt drop-ins, the real `apt-config dump APT::Periodic` output for them, and two decisions of apt's own periodic script in dash: one with no upgrade stamp, one with an upgrade stamp 30 days old. The decisions come from the script's own lines: the `APT::Periodic::Enable` check and the `check_stamp` function, cut from `/usr/lib/apt/apt.systemd.daily` with no edit. `aborted` means dash ended the script with an error before it reached unattended-upgrade. The 2.7.14 script of Ubuntu 24.04 is byte-identical to the 2.6.2 script (compared with diff against the upstream tag). Some values hold a tab, a carriage return, a form feed or a vertical tab on purpose. |

## Captured in a Debian 12 container, unattended-upgrades 2.9.1+nmu3, on 2026-12-01

Ubuntu 24.04 ships unattended-upgrades 2.9.1+nmu4ubuntu1. Its program,
`/usr/bin/unattended-upgrade`, is byte-identical to the program of Debian's
2.9.1+nmu3 (compared with diff after unpacking both packages). The log format,
the messages and the logrotate file below are therefore those of Ubuntu 24.04.
The origins named in the "Allowed origins" lines are Debian's.

| File | What it is |
| --- | --- |
| `unattended_upgrades.log` | `/var/log/unattended-upgrades/unattended-upgrades.log` after eight real runs of the real program, in this order: a dry run with 29 waiting security updates (lines 1-11); a run while another process held `/var/lib/dpkg/lock-frontend` (12-15); a run whose dpkg step failed, forced with a `DPkg::Pre-Invoke {"/bin/false";}` drop-in (16-55); an invocation while another process held the program's own shutdown lock (56); a `--download-only` run (57-62); a run that installed the 29 updates (63-71); two runs that found nothing to install (72-78, 79-85). The tests cut the file at these run boundaries. The file names no host, address or account, and nothing was edited. |
| `unattended_upgrades_overlap.log` | ten lines of the same log file from one more pair of real runs. Run A installed one package (`patch`, downgraded beforehand so that a security update was waiting) behind a `DPkg::Pre-Invoke {"/bin/sleep 12";}` drop-in. A second invocation started while A held the program's lock, and its refusal (`Lock file is already taken, exiting`) sits between A's lines. A then succeeded. Nothing was edited. |
| `unattended_upgrades_en_then_de.log` | lines 79-92 of the same log file: a real English run that found nothing to install, followed by the real `LANGUAGE=de` run. Nothing was edited. |
| `unattended_upgrades_de.log` | the same log file after one more real run with `LANGUAGE=de`, kept to the seven lines of that run. The run found nothing to install. Every message the program translates is in German, so the reader finds no start line it knows. Nothing was edited. |

What the program source says about the log, read from 2.9.1:

- `logging.basicConfig(format='%(asctime)s %(levelname)s %(message)s')`: a local
  time with milliseconds after a comma, then the level, then the message. A
  message with a line break continues on lines with no time.
- The program logs no end line for a run. A run starts with `Starting
  unattended upgrades script`. Its outcome lines are `All upgrades installed`,
  `No packages found that can be upgraded unattended and no pending
  auto-removals`, any ERROR or CRITICAL line, and the WARNING `Package <name>
  has conffile prompt and needs to be upgraded manually`, which the program
  counts as an unsuccessful run.
- `Lock file is already taken, exiting` comes from a new invocation before any
  start line.
- A dry run logs `Option --dry-run given, *not* performing real actions` and
  then also `All upgrades installed`.
- `Lock file is already taken, exiting` comes from a second invocation. The
  program takes this lock in `main()` before `run()` logs the start line, and
  holds it for the whole run, so the refusal can sit inside the lines of the
  run that holds the lock.
- The messages are translated with gettext. `Lock file is already taken,
  exiting`, the dry-run line and `Skipping update check: today is ...` are not.
- These messages are the same in 2.8ubuntu1 (Ubuntu 22.04) and 2.12ubuntu9
  (Ubuntu 26.04). `uc/patchfacts/unattended_messages.go` lists every message
  that the three versions log at INFO or above, extracted from the three
  program files with Python's ast module.
- `/etc/logrotate.d/unattended-upgrades`: monthly, rotate 6, compress, no
  delaycompress. The newest rotated file is `unattended-upgrades.log.1.gz`. The
  tests build their rotated files with gzip from cuts of the captured log.

## Not captured

| File | What it is |
| --- | --- |
| `contractd_apt_mark_showhold.txt` | the hold list of the objective's Contract D, written in `apt-mark showhold`'s own format. No node holds that whole set yet, so it could not be captured. It is what a node will report once the install holds come back, and it is the fixture that proves a held security update drops out of the count. |
| `degraded_node_record.json` | not an input. It is the record the collector produces for a degraded node, kept as the shared fixture that the store, the carrier and the read endpoint of this objective all use. Since v1.10.0 it carries all eight K1 fields. Regenerate it with `UPDATE_GOLDEN=1 go test ./uc/patchfacts/`. |
| `runos_managed_node_record.json` | not an input. It is the record the collector produces for the captured node with its automatic units enabled and three RunOS policy files in place, each with a valid ownership line over a small invented body. The apt policy body starts with the kernel exclusion declaration `true`. The node also carries the captured unattended-upgrades log and a state file that says `enabled_outside_runos` before the install. It pins the JSON of a `runos_managed` node with every K1 field set. Regenerate it with `UPDATE_GOLDEN=1 go test ./uc/patchfacts/`. |
| the PCI device trees | not captured. No capture read `/sys`. Each test device carries the class and vendor values that the public PCI ID list names for that part. The captured node gets a host bridge and a network device, the tree of a node with no GPU. |
| the source-only log cases in `k1_fields_test.go` | not captured. Each message is copied from the 2.9.1 program source; the lines around it are built for the test. The conffile prompt and a traceback are among them. |
| `lock_held_slow_pass_record.json` | not an input. It is the shared record for a slow pass that skips refresh because a package lock is held. The readable metadata age and count remain values, without a field error. Since v1.10.0 it carries the same eight K1 fields. Regenerate it with `UPDATE_GOLDEN=1 go test ./uc/patchfacts/`. |
