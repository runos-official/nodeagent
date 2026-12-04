package agentstream

import (
	"encoding/base64"
	"encoding/json"
	"os"
	"testing"
	"time"

	"github.com/runos-official/nodeagent/commons"
	pb "github.com/runos-official/nodeagent/l2sec"
)

// TestLiveUpgradePackageShellWaitsForAHeldLock runs one real apt-get command
// through the upgrade's package runner, with the real shell runner (and its
// 60 second silence rule), the real fcntl probe and the real clock. It is a
// manual check, not a unit test: it runs only when RUNOS_LIVE_PACKAGE_LOCK=1, as
// root, on a Debian or Ubuntu host where another process holds the package
// lock. Start the holder first, for example an apt-get whose pre-invoke hook
// sleeps.
//
// RUNOS_LIVE_LOCK_PACKAGE names an installed package (default bash); the
// command is an --only-upgrade install of it, which changes nothing when the
// package is current. RUNOS_LIVE_LOCK_BLIND_FIRST_PROBE=1 makes the first
// probe report the lock as free, so apt-get starts under the held lock, waits
// in silence and meets the silence rule; the runner must then see the held
// lock and wait.
func TestLiveUpgradePackageShellWaitsForAHeldLock(t *testing.T) {
	if os.Getenv("RUNOS_LIVE_PACKAGE_LOCK") != "1" {
		t.Skip("manual check: set RUNOS_LIVE_PACKAGE_LOCK=1 and hold the package lock")
	}
	pkg := os.Getenv("RUNOS_LIVE_LOCK_PACKAGE")
	if pkg == "" {
		pkg = "bash"
	}
	saved := saveUpgradeRunners()
	t.Cleanup(func() { restoreUpgradeRunners(saved) })
	upgradeRunShell = commons.ExecuteCommandGetResponse2
	upgradeNow = time.Now
	upgradeSleep = time.Sleep
	upgradeLockProbe = commons.PackageLockHeld
	if os.Getenv("RUNOS_LIVE_LOCK_BLIND_FIRST_PROBE") == "1" {
		first := true
		upgradeLockProbe = func() (bool, string, error) {
			if first {
				first = false
				return false, "", nil
			}
			return commons.PackageLockHeld()
		}
	}
	start := time.Now()
	progress := &ProgressTagger{send: func(msg *pb.FromNodeAgent) error {
		if msg.Type == UpgradeNodeK8sLogType {
			t.Logf("+%3.0fs upgrade log: %s", time.Since(start).Seconds(), decodeLogMessage(msg))
		}
		return nil
	}}
	held, lock, err := commons.PackageLockHeld()
	t.Logf("+%3.0fs probe before the command: held=%t lock=%q err=%v", time.Since(start).Seconds(), held, lock, err)

	out, err := upgradePackageShell(progress, commons.AptGetShell("install -y --only-upgrade "+shellQuote(pkg)))
	t.Logf("+%3.0fs command ended: err=%v\n%s", time.Since(start).Seconds(), err, tailOutput(out, 800))
	if err != nil {
		t.Fatalf("the package command failed: %v", err)
	}
}

func decodeLogMessage(msg *pb.FromNodeAgent) string {
	data, err := base64.StdEncoding.DecodeString(msg.JsonB64)
	if err != nil {
		return msg.JsonB64
	}
	var l upgradeNodeK8sLog
	if err := json.Unmarshal(data, &l); err != nil {
		return string(data)
	}
	return l.Message
}
