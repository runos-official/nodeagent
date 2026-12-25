package commons

import "strings"

// RunosPackage is one package the RunOS node install puts on a node and that
// RunOS owns: it holds the package, moves it, or removes it on a node delete.
//
// ONE DECLARATION, because four hand-maintained lists of the same set had
// drifted (FCR 933). The hold loop, the unhold loop, the Kubernetes upgrade's
// move list and the uninstall purge list are all derived from this table, so a
// name can no longer be in one and missing from another. The defect that proves
// why: the purge list omitted cri-tools while the unhold loop released it, so a
// node delete released the hold and left cri-tools installed.
type RunosPackage struct {
	// Name is the Debian package name.
	Name string

	// Held says RunOS holds this package, so a RunOS operation that moves or
	// removes it must release the hold first.
	//
	// It does NOT mean the hold is already set on every node. Measured on
	// 2026-11-08 on two Ubuntu 24.04 nodes, one control plane and one worker: a
	// node install holds the Kubernetes trio only, a node that has taken a RunOS
	// Kubernetes upgrade also holds the three UpgradeMoved packages, and
	// haproxy, dnsmasq and wireguard-tools are held on neither, because the
	// install-hold half that sets them is reverted. The unhold and purge loops
	// must still cover all of them: a loop sized to what one node happens to
	// hold would leave another node's holds in place.
	Held bool

	// Kubernetes says this package moves only through an explicit Kubernetes
	// upgrade, never through a maintenance run.
	Kubernetes bool

	// UpgradeMoved says the Kubernetes node upgrade may move this package, so
	// that upgrade releases its hold and sets it again afterwards.
	UpgradeMoved bool
}

// RunosPackages is the authoritative set. Every list below derives from it.
//
// The set is the ten names that the node agent already treats as RunOS-owned.
// The Nodeward install command builder has 28 unique apt package specifications.
// Eight specifications are rows in this table. Kubernetes installs a ninth row,
// kubernetes-cni, as a dependency. The tenth row, wireguard, is absent.
//
// containerd installs runc as a dependency. runc is no command specification and
// no row, so RunOS does not hold it. RunOS excludes it from automatic installs,
// and a maintenance run moves it only when the package list names it.
//
// The other 20 command specifications are deliberately not in this table:
// apt-transport-https, ca-certificates, curl, gpg, etcd-client, jq, htop,
// net-tools, tcpdump, mtr-tiny, dnsutils, iotop, nethogs, ncdu, strace, lsof,
// vim-tiny, bpftrace, kubectx and linux-headers-$(uname -r). Purging
// ca-certificates, curl or gpg would break TLS and apt on the node. Widening the
// purge set to the whole install list would be a worse defect. Whether
// etcd-client, kernel headers and the operator tools should be RunOS-owned is a
// separate decision.
var RunosPackages = []RunosPackage{
	// The Kubernetes trio. The node install holds these, and only an explicit
	// Kubernetes upgrade moves them.
	{Name: "kubelet", Held: true, Kubernetes: true},
	{Name: "kubeadm", Held: true, Kubernetes: true},
	{Name: "kubectl", Held: true, Kubernetes: true},

	// The runtime packages a Kubernetes node upgrade may move: containerd goes
	// to the version the matrix names, and kubeadm and kubelet pull in a newer
	// cri-tools and kubernetes-cni when their minimum changes.
	{Name: "containerd", Held: true, UpgradeMoved: true},
	{Name: "cri-tools", Held: true, UpgradeMoved: true},
	{Name: "kubernetes-cni", Held: true, UpgradeMoved: true},

	// The node service packages. A Kubernetes upgrade never moves these; a
	// controlled maintenance run takes their security revisions.
	{Name: "haproxy", Held: true},
	{Name: "dnsmasq", Held: true},
	{Name: "wireguard-tools", Held: true},

	// Purge-only. The current install puts wireguard-tools on a node and NOT
	// wireguard, measured on 2026-11-08 on an Ubuntu 24.04 control plane and
	// worker, so RunOS never holds wireguard. The name stays in the purge set
	// because an older installer may have placed it on an existing node, and
	// dropping the name would leave that package behind on exactly the nodes
	// that have it.
	{Name: "wireguard"},
}

// The derived lists. Every one is built from RunosPackages at package init, so
// adding or removing a row updates all of them together.
var (
	// KubernetesHeldPackages are the packages that move only through an explicit
	// Kubernetes upgrade.
	KubernetesHeldPackages = namesWhere(func(p RunosPackage) bool { return p.Kubernetes })

	// UpgradeMovedPackages are the held packages the Kubernetes node upgrade can
	// move, so it releases their holds and sets them again afterwards.
	UpgradeMovedPackages = namesWhere(func(p RunosPackage) bool { return p.UpgradeMoved })

	// RuntimeHeldPackages are the held runtime and node service packages, which
	// is every held package besides the Kubernetes trio.
	RuntimeHeldPackages = namesWhere(func(p RunosPackage) bool { return p.Held && !p.Kubernetes })

	// HeldPackages is every package RunOS holds. A RunOS operation that moves or
	// removes one of these must release its hold first, so the uninstall releases
	// all of them and the purge set covers all of them.
	HeldPackages = namesWhere(func(p RunosPackage) bool { return p.Held })

	// PurgePackages is every declared package, held or not. It is a superset of
	// HeldPackages BY CONSTRUCTION, which is the property the uninstall needs: a
	// name the unhold loop releases and the purge does not name is left
	// installed on the node.
	PurgePackages = namesWhere(func(RunosPackage) bool { return true })
)

func namesWhere(keep func(RunosPackage) bool) []string {
	out := make([]string, 0, len(RunosPackages))
	for _, p := range RunosPackages {
		if keep(p) {
			out = append(out, p.Name)
		}
	}
	return out
}

// AptMarkPresentCommand returns a shell command that runs
// `apt-mark <action> <pkg>` for each package that dpkg has on the node, and
// skips the ones it has not. action is "hold" or "unhold". The package names
// are constants of this package, never request values.
//
// "Has" means any dpkg status other than not-installed and config-files:
// installed, and also half-installed, unpacked, half-configured,
// triggers-awaited and triggers-pending. A failed install leaves a package in
// one of those partial states, and that is exactly when the hold must come back
// (finding 2128). A name that dpkg does not have, or has only as left-over
// configuration, is skipped: apt-mark hold on it would leave a stale
// selection, and unhold on an unknown name fails.
//
// dpkg-query exits 1 for a name it does not have. Any other failure means that
// the package state cannot be read, which is no evidence of an absent package:
// the command then prints the text of dpkg-query and exits 1 (FCR 3039).
//
// The command stops at the first apt-mark failure and exits with apt-mark's own
// code: apt exits 100 on a lock refusal, and the package lock wait reads exit
// 100 under a held lock as a lock wait, also when the refusal text is
// translated.
//
// A hold reads the selections back with apt-mark showhold. A package that dpkg
// has and that is not held afterwards makes the command print
// "<pkg> is not held after apt-mark hold" and exit 1.
func AptMarkPresentCommand(action string, pkgs []string) string {
	list := strings.Join(pkgs, " ")
	// The second call is only for its text: the first one keeps warnings out of
	// the status.
	skipAbsent := `s=$(dpkg-query -W -f='${db:Status-Status}' "$p" 2>/dev/null); rc=$?; ` +
		`[ "$rc" -le 1 ] || { dpkg-query -W "$p" >/dev/null; ` +
		`echo "dpkg-query cannot read the state of $p (exit $rc)" >&2; exit 1; }; ` +
		`case "$s" in ""|not-installed|config-files) continue;; esac; `
	cmd := "for p in " + list + "; do " + skipAbsent + "apt-mark " + action + ` "$p" || exit; done`
	if action == "hold" {
		cmd += "; held=$(apt-mark showhold) || exit; for p in " + list + "; do " + skipAbsent +
			`printf '%s\n' "$held" | grep -qxF "$p" || { echo "$p is not held after apt-mark hold" >&2; exit 1; }; done`
	}
	return cmd
}
