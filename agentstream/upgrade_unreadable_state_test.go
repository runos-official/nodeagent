package agentstream

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/runos-official/nodeagent/commons"
)

// requireRefusedUnchanged checks that the upgrade stopped at step with nothing
// changed, and that the message holds every part of want.
func requireRefusedUnchanged(t *testing.T, rec *upgradeRecorder, got upgradeNodeK8sResponse, step string, want ...string) {
	t.Helper()
	if got.Success || got.FailedStep != step || got.ChangesMade {
		t.Fatalf("result = %+v, want a failure at %s with nothing changed", got, step)
	}
	for _, part := range append(want, "stops before any change", "start the upgrade again") {
		if !strings.Contains(got.Message, part) {
			t.Errorf("message lacks %q: %s", part, got.Message)
		}
	}
	for _, c := range rec.commands {
		if isPackageCommand(c) || strings.HasPrefix(c, "argv: mkdir") || strings.HasPrefix(c, "write:") {
			t.Errorf("the refused upgrade ran %q", c)
		}
	}
}

// FCR 3051: a manifest that cannot be read is no evidence of a worker. Before,
// the upgrade went on without the etcd snapshot.
func TestUpgradeRefusesWhenTheAPIServerManifestCannotBeRead(t *testing.T) {
	rec := &upgradeRecorder{target: "1.35.9"}
	rec.install(t)
	// A path below a file gives an error other than "does not exist", also for root.
	upgradeAPIServerManifest = filepath.Join(rec.root, "etc/kubernetes/manifests/etcd.yaml/kube-apiserver.yaml")
	got := runUpgrade(t, validUpgradeRequest())
	requireRefusedUnchanged(t, rec, got, "snapshot", upgradeAPIServerManifest, "not a directory")
}

// FCR 3051: kubeadm moves the old manifest away before it puts the new one in
// place, so an interrupted upgrade can leave a control plane without it.
func TestUpgradeRefusesAControlPlaneWithoutItsAPIServerManifest(t *testing.T) {
	for name, evidence := range map[string]string{
		"the etcd manifest is there":  "manifests/etcd.yaml",
		"only the scheduler is there": "manifests/kube-scheduler.yaml",
		"only the key is there":       "pki/apiserver.key",
	} {
		t.Run(name, func(t *testing.T) {
			rec := &upgradeRecorder{target: "1.35.9"}
			rec.install(t)
			kubernetes := filepath.Join(rec.root, "etc/kubernetes")
			for _, manifest := range []string{"kube-apiserver.yaml", "etcd.yaml"} {
				if err := os.Remove(filepath.Join(kubernetes, "manifests", manifest)); err != nil {
					t.Fatal(err)
				}
			}
			file := filepath.Join(kubernetes, evidence)
			backup := filepath.Join(kubernetes, "tmp", "kubeadm-backup-manifests-2026-12-01-10-00-00")
			for _, dir := range []string{filepath.Dir(file), backup} {
				if err := os.MkdirAll(dir, 0o755); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
				t.Fatal(err)
			}
			seedSnapshot(t, rec, seededFacts("1.35.9", true, false), "snapshot of the first attempt")

			got := runUpgrade(t, validUpgradeRequest())
			requireRefusedUnchanged(t, rec, got, "snapshot", file, upgradeAPIServerManifest, backup)
			if kept := string(readFile(t, rec.snapshotFile())); kept != "snapshot of the first attempt" {
				t.Errorf("the snapshot changed to %q", kept)
			}
		})
	}
}

// A file that a worker also has says nothing about its role.
func TestUpgradeOfAWorkerGoesOnBesideItsOwnFiles(t *testing.T) {
	rec := &upgradeRecorder{target: "1.35.9", worker: true}
	rec.install(t)
	for _, file := range []string{"kubelet.conf", "pki/ca.crt"} {
		path := filepath.Join(rec.root, "etc/kubernetes", file)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	req := validUpgradeRequest()
	req.IsFirstCp = false
	if got := runUpgrade(t, req); !got.Success || got.PreUpgradeSnapshot != nil {
		t.Fatalf("result = %+v, want a worker upgrade without a snapshot", got)
	}
}

// FCR 3039: with a package database that cannot be read, no hold can be set or
// checked, so the upgrade does not start.
func TestUpgradeRefusesWhenThePackageDatabaseCannotBeRead(t *testing.T) {
	rec := &upgradeRecorder{target: "1.35.9"}
	rec.install(t)
	injectOn(rec, "argv: dpkg-query", "dpkg-query: error: parsing file '/var/lib/dpkg/updates/0001'", errors.New("exit status 2"), -1)
	got := runUpgrade(t, validUpgradeRequest())
	requireRefusedUnchanged(t, rec, got, "preflight", "parsing file", "dpkg --audit")
}

// FCR 3039: the database becomes unreadable after the packages were released.
// The deferred hold can then not be set, and the reply must say so.
func TestUpgradeSaysMayBeUnheldWhenThePackageStateCannotBeRead(t *testing.T) {
	rec := &upgradeRecorder{target: "1.35.9"}
	rec.install(t)
	states := map[string]string{}
	for _, name := range append(append([]string{}, commons.UpgradeMovedPackages...), commons.KubernetesHeldPackages...) {
		states[name] = "installed"
	}
	readable, _ := fakeDpkgShell(t, states)
	unreadable := brokenDpkgShell(t)
	install := commons.AptGetShell("install -y 'kubelet=1.35.9-*' 'kubectl=1.35.9-*'")
	routeAptMarkToShell(rec, func(command string) (string, error) {
		if indexOf(rec.commands, install) >= 0 {
			return unreadable(command)
		}
		return readable(command)
	}, install)
	got := runUpgrade(t, validUpgradeRequest())
	if got.Success || !strings.Contains(got.Message, "kubeadm, kubelet and kubectl may be unheld") ||
		!strings.Contains(got.Message, "dpkg-query cannot read the state of") {
		t.Errorf("result = %+v, want a failure that says the packages may be unheld", got)
	}
}

// brokenDpkgShell runs commands with a dpkg-query that cannot read its database.
func brokenDpkgShell(t *testing.T) func(string) (string, error) {
	t.Helper()
	run, heldFile := fakeDpkgShell(t, nil)
	script := "#!/bin/sh\necho \"dpkg-query: error: parsing file '/var/lib/dpkg/updates/0001'\" >&2\nexit 2\n"
	if err := os.WriteFile(filepath.Join(filepath.Dir(heldFile), "dpkg-query"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return run
}
