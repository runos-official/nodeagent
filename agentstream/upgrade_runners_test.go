package agentstream

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type savedUpgradeRunners struct {
	shell        func(string) (string, error)
	argv         func(string, ...string) (string, error)
	etcdctl      func(time.Duration, ...string) (string, error)
	streamArgv   func(func(string), string, ...string) (string, error)
	writeFile    func(string, []byte, os.FileMode) error
	writeAtomic  func(string, []byte, os.FileMode) error
	hostname     func() (string, error)
	lockProbe    func() (bool, string, error)
	now          func() time.Time
	sleep        func(time.Duration)
	freeBytes    func(string) (uint64, error)
	snapshotDir  string
	kubeadmTmp   string
	apiManifest  string
	etcdManifest string
	outcomeDir   string
	lockPath     string
	lockWait     time.Duration
	newRunID     func() string
	rename       func(string, string) error
}

func saveUpgradeRunners() savedUpgradeRunners {
	return savedUpgradeRunners{upgradeRunShell, upgradeRunArgv, upgradeRunEtcdctl, upgradeStreamArgv,
		upgradeWriteFile, upgradeWriteAtomic, upgradeHostname, upgradeLockProbe, upgradeNow, upgradeSleep,
		upgradeFreeBytes, upgradeSnapshotDir, upgradeKubeadmTmpDir, upgradeAPIServerManifest, upgradeEtcdManifest,
		upgradeOutcomeDir, upgradeLockPath, upgradeLockWait, upgradeNewRunID, atomicRename}
}

func restoreUpgradeRunners(s savedUpgradeRunners) {
	upgradeRunShell, upgradeRunArgv, upgradeRunEtcdctl, upgradeStreamArgv = s.shell, s.argv, s.etcdctl, s.streamArgv
	upgradeWriteFile, upgradeWriteAtomic, upgradeHostname = s.writeFile, s.writeAtomic, s.hostname
	upgradeLockProbe, upgradeNow, upgradeSleep, upgradeFreeBytes = s.lockProbe, s.now, s.sleep, s.freeBytes
	upgradeSnapshotDir, upgradeKubeadmTmpDir = s.snapshotDir, s.kubeadmTmp
	upgradeAPIServerManifest, upgradeEtcdManifest = s.apiManifest, s.etcdManifest
	upgradeOutcomeDir, upgradeLockPath, upgradeLockWait = s.outcomeDir, s.lockPath, s.lockWait
	upgradeNewRunID, atomicRename = s.newRunID, s.rename
}

// The answers of a healthy etcd member, in the JSON form etcdctl prints with
// --write-out=json (etcdctl/ctlv3/command/printer_json.go).
const (
	fakeEndpointStatus = `[{"Endpoint":"https://127.0.0.1:2379","Status":{"header":{"cluster_id":11,"member_id":22,` +
		`"revision":1000,"raft_term":3},"version":"3.5.21","dbSize":4194304,"leader":22,"raftIndex":1200,` +
		`"raftTerm":3,"raftAppliedIndex":1200,"dbSizeInUse":2097152}}]`
	fakeSnapshotStatus = `{"hash":3456789012,"revision":1005,"totalKey":812,"totalSize":4190208}`
)

// installUpgradeRecorder records shell commands as "sh: <command>" and direct
// commands as "argv: <name> <arg> ...", with each argument in brackets. A facts
// write is recorded as "facts: reached=<bool> completed=<bool>". The node is a
// control plane with a local etcd unless r.worker is set. Every path the
// upgrade reads or writes is under r.root.
func installUpgradeRecorder(r *upgradeRecorder) {
	argv := func(name string, args ...string) string {
		parts := []string{"argv:", name}
		for _, a := range args {
			parts = append(parts, "["+a+"]")
		}
		return strings.Join(parts, " ")
	}
	runArgv := func(name string, args ...string) (string, error) {
		out, err := r.record(argv(name, args...))
		if err == nil && name == "etcdctl" {
			for i, a := range args {
				if a == "save" && i+1 < len(args) {
					r.saves++
					if werr := os.WriteFile(args[i+1], []byte(etcdFile(fmt.Sprintf("etcd snapshot %d", r.saves))), 0o600); werr != nil {
						return werr.Error(), werr
					}
				}
			}
		}
		return out, err
	}
	upgradeRunShell = func(c string) (string, error) { return r.record("sh: " + c) }
	upgradeRunArgv = runArgv
	upgradeRunEtcdctl = func(_ time.Duration, args ...string) (string, error) { return runArgv("etcdctl", args...) }
	upgradeStreamArgv = func(_ func(string), name string, args ...string) (string, error) {
		return r.record(argv(name, args...))
	}
	upgradeWriteFile = func(path string, data []byte, _ os.FileMode) error {
		r.files[path] = string(data)
		_, err := r.record("write: " + path)
		return err
	}
	realAtomic := writeFileAtomic
	upgradeWriteAtomic = func(path string, data []byte, mode os.FileMode) error {
		if filepath.Base(path) == preUpgradeFactsName {
			var f preUpgradeFacts
			_ = json.Unmarshal(data, &f)
			if _, err := r.record(fmt.Sprintf("facts: reached=%t completed=%t", f.ReachedKubeadmUpgrade, f.UpgradeCompleted)); err != nil {
				return err
			}
		}
		return realAtomic(path, data, mode)
	}
	upgradeHostname = func() (string, error) { return "node-a", nil }
	// The package locks of the test host are free, whatever the host runs.
	upgradeLockProbe = func() (bool, string, error) { return false, "", nil }
	upgradeFreeBytes = func(string) (uint64, error) {
		if r.freeBytes != 0 {
			return r.freeBytes, nil
		}
		return 100 << 30, nil
	}
	upgradeSnapshotDir = filepath.Join(r.root, "var/lib/runos/etcd-snapshots")
	upgradeKubeadmTmpDir = filepath.Join(r.root, "etc/kubernetes/tmp")
	upgradeAPIServerManifest = filepath.Join(r.root, "etc/kubernetes/manifests/kube-apiserver.yaml")
	upgradeEtcdManifest = filepath.Join(r.root, "etc/kubernetes/manifests/etcd.yaml")
	upgradeOutcomeDir = filepath.Join(r.root, "var/lib/runos/k8s-upgrade")
	upgradeLockPath = filepath.Join(r.root, "run/runos/k8s-upgrade.lock")
}

// etcdFile gives a snapshot file with content as its database: whole pages, and
// their SHA-256 at the end, as etcd writes it.
func etcdFile(content string) string {
	db := content + strings.Repeat("\x00", (512-len(content)%512)%512)
	sum := sha256.Sum256([]byte(db))
	return db + string(sum[:])
}

// prepareUpgradeRoot creates the node files of the recorder: the static pod
// manifests of a control plane with a local etcd, unless r.worker is set.
func prepareUpgradeRoot(t *testing.T, r *upgradeRecorder) {
	t.Helper()
	if r.worker {
		return
	}
	dir := filepath.Join(r.root, "etc/kubernetes/manifests")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"kube-apiserver.yaml", "etcd.yaml"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("kind: Pod\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// outcomeFile is the upgrade outcome record under the recorder root.
func (r *upgradeRecorder) outcomeFile() string {
	return filepath.Join(r.root, "var/lib/runos/k8s-upgrade", upgradeOutcomeName)
}

// lockFile is the upgrade lock file under the recorder root.
func (r *upgradeRecorder) lockFile() string {
	return filepath.Join(r.root, "run/runos/k8s-upgrade.lock")
}

// snapshotFile and factsFile are the final snapshot paths under the recorder root.
func (r *upgradeRecorder) snapshotFile() string {
	return filepath.Join(r.root, "var/lib/runos/etcd-snapshots", preUpgradeSnapshotName)
}

func (r *upgradeRecorder) factsFile() string {
	return filepath.Join(r.root, "var/lib/runos/etcd-snapshots", preUpgradeFactsName)
}
