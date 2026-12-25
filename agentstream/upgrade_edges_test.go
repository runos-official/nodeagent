package agentstream

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// FCR 3134: a manifest backup that another run wrote while this one waited for
// the lock is not of this run.
func TestAWaitingUpgradeDoesNotClaimTheBackupOfTheRunBefore(t *testing.T) {
	rec := &upgradeRecorder{target: "1.35.9"}
	rec.install(t)
	release := holdLock(t, rec.lockFile())
	timer := time.AfterFunc(500*time.Millisecond, func() {
		if err := os.MkdirAll(filepath.Join(upgradeKubeadmTmpDir, "kubeadm-backup-manifests-2026-12-01-08-00-01"), 0o700); err != nil {
			t.Error(err)
		}
		// Clear of the coarse clock of the file system.
		time.Sleep(200 * time.Millisecond)
		release()
	})
	defer timer.Stop()
	got := runUpgrade(t, validUpgradeRequest())
	if !got.Success {
		t.Fatalf("result = %+v", got)
	}
	if got.KubeadmBackupDir != "" {
		t.Errorf("kubeadmBackupDir = %q, want none: this run wrote no backup", got.KubeadmBackupDir)
	}
}

// damage changes one byte of the checksum at the end of a snapshot file.
func damage(t *testing.T, path string) {
	t.Helper()
	b := readFile(t, path)
	b[len(b)-1] ^= 1
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
}

// FCR 3050: a snapshot whose checksum does not fit cannot be restored, so the
// upgrade stops before any change. The status read alone does not see it.
func TestUpgradeStopsOnASnapshotThatCannotBeRestored(t *testing.T) {
	check := func(t *testing.T, rec *upgradeRecorder) string {
		t.Helper()
		got := runUpgrade(t, validUpgradeRequest())
		if got.Success || got.FailedStep != "snapshot" || got.ChangesMade || !strings.Contains(got.Message, "checksum") {
			t.Fatalf("result = %+v, want failedStep snapshot with nothing changed, and the checksum named", got)
		}
		for _, c := range rec.commands {
			if isPackageCommand(c) {
				t.Errorf("%q ran", c)
			}
		}
		return got.Message
	}
	t.Run("the kept snapshot", func(t *testing.T) {
		rec := &upgradeRecorder{target: "1.35.9"}
		rec.install(t)
		seedSnapshot(t, rec, seededFacts("1.35.9", true, false), "first attempt")
		damage(t, rec.snapshotFile())
		// Every later try meets the same file, so the message names the way out.
		if msg := check(t, rec); !strings.Contains(msg, "Remove it and pre-upgrade.json") {
			t.Errorf("message = %q, want what to do", msg)
		}
	})
	t.Run("the kept snapshot was cut", func(t *testing.T) {
		rec := &upgradeRecorder{target: "1.35.9"}
		rec.install(t)
		seedSnapshot(t, rec, seededFacts("1.35.9", true, false), "first attempt")
		if err := os.Truncate(rec.snapshotFile(), 512); err != nil {
			t.Fatal(err)
		}
		check(t, rec)
	})
	t.Run("the new snapshot", func(t *testing.T) {
		rec := &upgradeRecorder{target: "1.35.9"}
		rec.install(t)
		seedSnapshot(t, rec, seededFacts("1.35.4", true, true), "earlier snapshot")
		etcdctl := upgradeRunEtcdctl
		upgradeRunEtcdctl = func(limit time.Duration, args ...string) (string, error) {
			out, err := etcdctl(limit, args...)
			if err == nil && args[len(args)-2] == "save" {
				damage(t, args[len(args)-1])
			}
			return out, err
		}
		check(t, rec)
		if b := readFile(t, rec.snapshotFile()); string(b) != etcdFile("earlier snapshot") {
			t.Error("the earlier snapshot changed")
		}
	})
}
