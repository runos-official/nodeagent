package agentstream

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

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
			if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
				t.Fatal(err)
			}
			// Without a controller manager no version is known, so no folder is named.
			backup := kubeadmBackup(t, rec, 1, "1.35.4")
			if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
				t.Fatal(err)
			}
			seedSnapshot(t, rec, seededFacts("1.35.9", true, false), "snapshot of the first attempt")

			got := runUpgrade(t, validUpgradeRequest())
			requireRefusedUnchanged(t, rec, got, "snapshot", file, upgradeAPIServerManifest,
				"the version that the API server of this node ran last", "return the node to the previous version")
			if strings.Contains(got.Message, filepath.Dir(backup)) {
				t.Errorf("the message names a backup of an unknown version: %s", got.Message)
			}
			if kept := string(readFile(t, rec.snapshotFile())); kept != etcdFile("snapshot of the first attempt") {
				t.Errorf("the snapshot changed to %q", kept)
			}
		})
	}
}

func writeComponentManifest(t *testing.T, path, component, version string) {
	t.Helper()
	text := "spec:\n  containers:\n  - name: " + component + "\n    image: registry.k8s.io/" + component + ":v" + version + "\n"
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

// kubeadmBackup makes the backup folder of day with an API server manifest of
// version, or without one when version is empty, and returns the manifest path.
func kubeadmBackup(t *testing.T, rec *upgradeRecorder, day int, version string) string {
	t.Helper()
	dir := filepath.Join(rec.root, "etc/kubernetes/tmp", fmt.Sprintf("kubeadm-backup-manifests-2026-12-%02d-10-00-00", day))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "kube-apiserver.yaml")
	if version != "" {
		writeComponentManifest(t, path, "kube-apiserver", version)
	}
	at := time.Date(2026, 12, day, 10, 0, 0, 0, time.UTC)
	if err := os.Chtimes(dir, at, at); err != nil {
		t.Fatal(err)
	}
	return path
}

// kubeadm keeps a backup folder after a finished upgrade too, and a folder can
// lack the manifest. The repair names only a manifest of the version that the
// controller manager has (1.35.6). The kubelet of the recorder is behind it, at
// 1.35.4, as after an upgrade whose kubelet package step failed.
func TestUpgradeNamesOnlyAManifestBackupOfTheLastVersion(t *testing.T) {
	for name, tc := range map[string]struct {
		versions []string // the folders, the oldest first
		want     int      // the index of the folder to name, or -1
	}{
		"the newest folder has no such file":  {[]string{"1.35.6", ""}, 0},
		"the newest folder has an older one":  {[]string{"1.35.6", "1.34.9"}, 0},
		"the newest of two that fit":          {[]string{"1.35.6", "1.35.6"}, 1},
		"one folder has the kubelet version":  {[]string{"1.35.4", "1.35.6"}, 1},
		"only the kubelet version is there":   {[]string{"1.35.4"}, -1},
		"a longer version is another version": {[]string{"1.35.60"}, -1},
		"no folder":                           {nil, -1},
	} {
		t.Run(name, func(t *testing.T) {
			rec := &upgradeRecorder{target: "1.35.9"}
			rec.install(t)
			if err := os.Remove(upgradeAPIServerManifest); err != nil {
				t.Fatal(err)
			}
			writeComponentManifest(t, filepath.Join(filepath.Dir(upgradeAPIServerManifest), "kube-controller-manager.yaml"),
				"kube-controller-manager", "1.35.6")
			var paths []string
			for i, version := range tc.versions {
				paths = append(paths, kubeadmBackup(t, rec, i+1, version))
			}
			got := runUpgrade(t, validUpgradeRequest())
			requireRefusedUnchanged(t, rec, got, "snapshot", "the version of the controller manager of this node (1.35.6)")
			for i, path := range paths {
				if named := strings.Contains(got.Message, filepath.Dir(path)); named != (i == tc.want) {
					t.Errorf("folder %d named = %t, want %t: %s", i, named, i == tc.want, got.Message)
				}
			}
			if tc.want < 0 && !strings.Contains(got.Message, "Restore a manifest whose kube-apiserver image has") {
				t.Errorf("the message does not say which manifest to restore: %s", got.Message)
			}
		})
	}
}

// RunOS says that this is the first control plane, and no file agrees: without a
// snapshot, "kubeadm upgrade apply" must not run.
func TestUpgradeRefusesAFirstControlPlaneWithoutItsFiles(t *testing.T) {
	rec := &upgradeRecorder{target: "1.35.9", worker: true}
	rec.install(t)
	got := runUpgrade(t, validUpgradeRequest())
	requireRefusedUnchanged(t, rec, got, "snapshot", "the first control plane", upgradeAPIServerManifest)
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
	requireRefusedUnchanged(t, rec, got, "preflight", "parsing file", "/var/lib/dpkg/status-old")
}

// A package run beside the upgrade can make one read fail.
func TestUpgradeReadsThePackageDatabaseASecondTime(t *testing.T) {
	rec := &upgradeRecorder{target: "1.35.9"}
	rec.install(t)
	injectOn(rec, "argv: dpkg-query", "dpkg-query: error", errors.New("exit status 2"), 1)
	if got := runUpgrade(t, validUpgradeRequest()); !got.Success {
		t.Fatalf("result = %+v, want a success after the second read", got)
	}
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
