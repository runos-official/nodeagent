package commons

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

const frontendLock = "/var/lib/dpkg/lock-frontend"

// uninstallTestWait is the lock wait of the uninstall on a fake clock. The lock
// is held until updateEnds.
func uninstallTestWait(clock *fakeLockClock, updateEnds time.Duration) PackageLockWait {
	start := clock.Now()
	wait := uninstallPackageLockWait()
	wait.Now, wait.Sleep, wait.Progress = clock.Now, clock.Sleep, nil
	wait.Probe = func() (bool, string, error) {
		if clock.Now().Sub(start) < updateEnds {
			return true, frontendLock, nil
		}
		return false, "", nil
	}
	return wait
}

// FCR 4063: a node delete during an automatic update left Kubernetes on the
// machine. Neither the holds nor the packages can change while the update holds
// the package lock, so no command may run before it ends.
func TestUninstallWaitsForALongUpdateBeforeItTouchesAPackage(t *testing.T) {
	for _, updateEnds := range []time.Duration{0, 3 * time.Minute, 29 * time.Minute} {
		clock := newFakeLockClock()
		start := clock.Now()
		var commands []string
		err := purgeRunosPackages(uninstallTestWait(clock, updateEnds), func(command string) (string, error) {
			if waited := clock.Now().Sub(start); waited < updateEnds {
				t.Errorf("an update of %s: a command ran after %s: %q", updateEnds, waited, command)
			}
			commands = append(commands, command)
			return "", nil
		})
		if err != nil {
			t.Errorf("an update of %s: %v", updateEnds, err)
		}
		all := strings.Join(commands, "\n")
		unhold, purge := strings.Index(all, "apt-mark unhold"), strings.Index(all, "remove --purge")
		if unhold < 0 || purge < 0 || unhold > purge {
			t.Errorf("an update of %s: want the holds released and then the purge, got %q", updateEnds, all)
		}
	}
}

// An update that never ends stops neither the uninstall nor the reboot. The
// error names the lock and the time, because the summary of the uninstall shows it.
func TestUninstallGivesUpOnThePackagesAtItsCeiling(t *testing.T) {
	clock := newFakeLockClock()
	err := purgeRunosPackages(uninstallTestWait(clock, 24*time.Hour), func(command string) (string, error) {
		t.Errorf("a command ran while the update held the lock: %q", command)
		return "", nil
	})
	if !errors.Is(err, ErrPackageLockTimeout) || !strings.Contains(err.Error(), frontendLock) || !strings.Contains(err.Error(), "30m0s") {
		t.Fatalf("err = %v, want a package lock timeout that names the lock and 30m0s", err)
	}
	if clock.slept < 30*time.Minute || clock.slept > 31*time.Minute {
		t.Errorf("waited %s, want 30 minutes", clock.slept)
	}
}

// lockHolder is the process that holds the lock of uninstallTestWait.
func lockHolder(wait PackageLockWait) func() (int, string, error) {
	return func() (int, string, error) {
		if held, lock, _ := wait.Probe(); held {
			return 512, lock, nil
		}
		return 0, "", nil
	}
}

func noProcessRuns(int) bool { return false }

// The wait before the network reset and the wait of the purge share one ceiling,
// and a lock that is free again is used, also after the first wait gave up.
func TestTheTwoWaitsOfTheUninstallShareOneCeiling(t *testing.T) {
	never := func(string) (string, error) { t.Error("a command ran while the update held the lock"); return "", nil }

	clock := newFakeLockClock()
	wait := uninstallTestWait(clock, 24*time.Hour)
	if err := waitForPackageUpdate(&wait, lockHolder(wait), noProcessRuns); !errors.Is(err, ErrPackageLockTimeout) || !strings.Contains(err.Error(), "30m0s") {
		t.Errorf("first wait: %v, want a timeout after 30m0s", err)
	}
	if err := purgeRunosPackages(wait, never); !errors.Is(err, ErrPackageLockTimeout) {
		t.Errorf("purge: %v, want a timeout", err)
	}
	if clock.slept > 31*time.Minute {
		t.Errorf("waited %s in all, want 30 minutes", clock.slept)
	}

	clock = newFakeLockClock()
	wait = uninstallTestWait(clock, 10*time.Minute)
	if err := waitForPackageUpdate(&wait, lockHolder(wait), noProcessRuns); err != nil {
		t.Errorf("an update of 10 minutes: %v", err)
	}
	if want := 20 * time.Minute; wait.Ceiling != want {
		t.Errorf("%s are left for the purge, want %s", wait.Ceiling, want)
	}

	ran := false
	wait.Ceiling = 0
	if err := purgeRunosPackages(wait, func(string) (string, error) { ran = true; return "", nil }); err != nil || !ran {
		t.Errorf("the lock is free and no time is left: err = %v, ran = %v, want the purge", err, ran)
	}
}

// An update releases the lock between two packages. The uninstall must not take that
// for the end and cut the network of the update. A process that holds the lock no
// more and does not end stops neither the uninstall nor the purge.
func TestUninstallWaitsForTheProcessOfTheUpdateAndNotForTheLock(t *testing.T) {
	clock := newFakeLockClock()
	start := clock.Now()
	wait := uninstallTestWait(clock, 7*time.Second)
	runsFor := func(d time.Duration) func(int) bool {
		return func(pid int) bool { return pid == 512 && clock.Now().Sub(start) < d }
	}
	if err := waitForPackageUpdate(&wait, lockHolder(wait), runsFor(4*time.Minute)); err != nil {
		t.Errorf("an update that ended: %v", err)
	}
	if clock.slept < 4*time.Minute || clock.slept > 5*time.Minute {
		t.Errorf("waited %s, want the end of the process after 4 minutes", clock.slept)
	}

	clock = newFakeLockClock()
	start = clock.Now()
	wait = uninstallTestWait(clock, 7*time.Second)
	if err := waitForPackageUpdate(&wait, lockHolder(wait), runsFor(24*time.Hour)); !errors.Is(err, ErrPackageLockTimeout) {
		t.Errorf("a process that does not end: %v, want a timeout", err)
	}
	if clock.slept > 31*time.Minute {
		t.Errorf("waited %s, want 30 minutes", clock.slept)
	}
	ran := false
	if err := purgeRunosPackages(wait, func(string) (string, error) { ran = true; return "", nil }); err != nil || !ran {
		t.Errorf("the lock is free: err = %v, ran = %v, want the purge", err, ran)
	}
}

// Uninstall changes the machine, so no test can run it. This reads its order: the
// long wait comes before anything that the network or DNS of the machine needs, and
// the purge comes after it.
func TestUninstallWaitsForTheUpdateBeforeItTouchesTheNetwork(t *testing.T) {
	src, err := os.ReadFile("uninstall.go")
	if err != nil {
		t.Fatal(err)
	}
	_, body, found := strings.Cut(string(src), "\nfunc Uninstall(full bool) error {")
	if !found {
		t.Fatal("func Uninstall is not in uninstall.go")
	}
	last := -1
	for _, step := range []string{"wipe /var/lib/etcd", "waitForPackageUpdate(&packageLock,", "Removing DNS link guard", "ip link delete wg0", "systemctl stop dnsmasq", "iptables -F", "purgeRunosPackages(packageLock,", "systemctl stop runos"} {
		at := strings.Index(body, step)
		if at <= last {
			t.Errorf("%q is missing or too early in Uninstall", step)
		}
		last = at
	}
}

// An update can take the lock between the look at the lock and apt-mark. The
// holds then stay and apt-get refuses the held packages, which reads as an
// ordinary failure. The holds and the purge must both run again.
func TestUninstallReleasesTheHoldsAgainWhenAnUpdateTookTheLock(t *testing.T) {
	refused := capturedLockRefusals["apt-mark hold, dpkg frontend lock"] +
		"\nE: Held packages were changed and -y was used without --allow-change-held-packages."
	clock := newFakeLockClock()
	attempts, unholds := 0, 0
	err := purgeRunosPackages(uninstallTestWait(clock, 0), func(command string) (string, error) {
		if strings.Contains(command, "apt-mark unhold") {
			unholds++
		}
		if !strings.Contains(command, "remove --purge") {
			return "", nil
		}
		attempts++
		if attempts == 1 {
			return refused, errors.New("exit status 100")
		}
		return "", nil
	})
	if err != nil || attempts != 2 || unholds != 2 {
		t.Errorf("err = %v, %d purges, %d releases of the holds; want nil, 2, 2", err, attempts, unholds)
	}
}

// Any other failure of the purge is returned at once.
func TestUninstallReturnsAnOrdinaryPurgeFailureAtOnce(t *testing.T) {
	clock := newFakeLockClock()
	broken := errors.New("exit status 1")
	err := purgeRunosPackages(uninstallTestWait(clock, 0), func(command string) (string, error) {
		if strings.Contains(command, "remove --purge") {
			return "E: Sub-process /usr/bin/dpkg returned an error code (1)", broken
		}
		return "", nil
	})
	if !errors.Is(err, broken) || clock.sleeps != 0 {
		t.Errorf("err = %v after %d waits, want the error of the purge at once", err, clock.sleeps)
	}
}

// The unhold loop stays best effort, but the text of a lock refusal must reach
// the caller, or the case above can not be seen on a real node.
func TestUnholdCommandKeepsTheTextOfALockRefusal(t *testing.T) {
	dir := t.TempDir()
	aptMark := "#!/bin/sh\necho 'dpkg: error: dpkg frontend lock was locked by another process with pid 512' >&2\nexit 100\n"
	if err := os.WriteFile(filepath.Join(dir, "apt-mark"), []byte(aptMark), 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("/bin/sh", "-c", unholdRunosPackagesCommand())
	cmd.Env = append(os.Environ(), "PATH="+dir+":"+os.Getenv("PATH"))
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Errorf("the unhold loop must exit 0, got %v", err)
	}
	if !IsPackageLockRefusal(string(out)) {
		t.Errorf("the lock refusal of apt-mark is lost: %q", out)
	}
}

// The holder is read from the kernel, with a real lock of another process.
func TestPackageLockHolderNamesTheProcess(t *testing.T) {
	dir := t.TempDir()
	free, held := filepath.Join(dir, "free"), filepath.Join(dir, "held")
	for _, path := range []string{free, held} {
		if err := os.WriteFile(path, nil, 0o640); err != nil {
			t.Fatal(err)
		}
	}
	paths := []string{filepath.Join(dir, "absent"), free, held}
	if pid, lock, err := packageLockHolder(paths); pid != 0 || lock != "" || err != nil {
		t.Fatalf("no lock is held: got pid %d, lock %q, err %v", pid, lock, err)
	}

	child := exec.Command(os.Args[0], "-test.run=^TestHelperHoldsAPackageLock$")
	child.Env = append(os.Environ(), "COMMONS_LOCK_PATH="+held)
	stdin, err := child.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := child.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = stdin.Close(); _ = child.Wait() }()
	if line, err := bufio.NewReader(stdout).ReadString('\n'); err != nil || line != "locked\n" {
		t.Fatalf("the child did not take the lock: %q, %v", line, err)
	}
	if pid, lock, err := packageLockHolder(paths); pid != child.Process.Pid || lock != held || err != nil {
		t.Errorf("got pid %d, lock %q, err %v; want pid %d, lock %q", pid, lock, err, child.Process.Pid, held)
	}
}

// TestHelperHoldsAPackageLock is not a test. It is the child process of
// TestPackageLockHolderNamesTheProcess, and it holds the lock until its input closes.
func TestHelperHoldsAPackageLock(t *testing.T) {
	path := os.Getenv("COMMONS_LOCK_PATH")
	if path == "" {
		t.Skip("not the lock-holding child process")
	}
	f, err := os.OpenFile(path, os.O_RDWR, 0o640)
	if err != nil {
		t.Fatal(err)
	}
	lk := syscall.Flock_t{Type: syscall.F_WRLCK}
	if err := syscall.FcntlFlock(f.Fd(), syscall.F_SETLK, &lk); err != nil {
		t.Fatal(err)
	}
	fmt.Print("locked\n")
	_, _ = io.Copy(io.Discard, os.Stdin)
}

func TestProcessRunsSeesTheEndOfAProcess(t *testing.T) {
	if !ProcessRuns(os.Getpid()) {
		t.Error("this process reads as ended")
	}
	ended := exec.Command("true")
	if err := ended.Run(); err != nil {
		t.Fatal(err)
	}
	if ProcessRuns(ended.Process.Pid) {
		t.Error("an ended process reads as running")
	}
}
