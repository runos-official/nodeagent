package commons

import (
	"errors"
	"os/exec"
	"testing"
)

// The texts apt prints when it cannot use the lock file, with no other process
// involved (apt-pkg/deb/debsystem.cc and fileutl.cc).
var lockFaults = map[string]string{
	"read-only or no permission": "E: Could not open lock file /var/lib/dpkg/lock-frontend - open (13: Permission denied)\n" +
		"E: Unable to acquire the dpkg frontend lock (/var/lib/dpkg/lock-frontend), are you root?",
	"no permission, the other summary": "E: Could not open lock file /var/lib/dpkg/lock-frontend - open (13: Permission denied)\n" +
		"E: Unable to acquire the dpkg frontend lock (/var/lib/dpkg/lock-frontend), is another process using it?",
	"administration directory": "E: Unable to lock the administration directory (/var/lib/dpkg/), are you root?",
}

// FCR 3036: a lock file that apt cannot open is an ordinary failure. No wait
// helps, and the text of apt names the reason.
func TestALockFileThatCannotBeUsedIsNoHeldLock(t *testing.T) {
	exit100 := exec.Command("sh", "-c", "exit 100").Run()
	for name, text := range lockFaults {
		t.Run(name, func(t *testing.T) {
			if IsPackageLockRefusal(text) {
				t.Errorf("IsPackageLockRefusal(%q) = true", text)
			}
			clock := newFakeLockClock()
			w := NewPackageLockWait(nil)
			w.Now, w.Sleep = clock.Now, clock.Sleep
			runs := 0
			// Another process takes an unrelated lock while the command runs.
			w.Probe = func() (bool, string, error) { return runs > 0, "/var/lib/apt/lists/lock", nil }
			out, err := w.Run(func() (string, error) { runs++; return text, exit100 })
			if errors.Is(err, ErrPackageLockTimeout) || err != exit100 || out != text {
				t.Errorf("Run = %q, %v; want the failure of the command", out, err)
			}
			if runs != 1 || clock.sleeps != 0 {
				t.Errorf("%d runs and %d waits, want one run and no wait", runs, clock.sleeps)
			}
		})
	}
}
