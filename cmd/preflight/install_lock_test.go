package preflight

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/runos-official/nodeagent/uc/installstate"
)

// The check tests the lock that a real install holds, and creates nothing
// (FCR 3106).
func TestCheckInstallLockSeesARunningInstall(t *testing.T) {
	dir := t.TempDir()
	store := installstate.Store{LockPath: filepath.Join(dir, "node-install.lock"), IncompletePath: filepath.Join(dir, "incomplete")}
	original := stInstallState
	stInstallState = store
	t.Cleanup(func() { stInstallState = original })

	if err := checkInstallLock(); err != nil {
		t.Fatalf("with no install: %v", err)
	}
	if _, err := os.Stat(store.LockPath); !os.IsNotExist(err) {
		t.Fatalf("the check created the lock file: %v", err)
	}

	session, err := store.Begin(context.Background(), func(context.Context) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	err = checkInstallLock()
	if err == nil || !strings.Contains(err.Error(), "already running") {
		t.Fatalf("during an install: %v, want a refusal", err)
	}
	if strings.Contains(err.Error(), "rm -f") {
		t.Errorf("the refusal tells the user to remove a lock file, which does not release the lock: %v", err)
	}
	session.End()
	if err := checkInstallLock(); err != nil {
		t.Fatalf("after the install: %v", err)
	}
}
