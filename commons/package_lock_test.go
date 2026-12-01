package commons

import (
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// Lock refusal texts captured with no terminal while another process held the
// package locks: on a Debian 12 build host (apt 2.6.2, dpkg 1.21, a process
// holding the four locks with fcntl) and on an Ubuntu 24.04 host (apt 2.8.4,
// dpkg 1.22.6, an apt-get reinstall whose pre-invoke hook slept). The exit
// code of every apt command was 100; dpkg exited 2. The texts were the same on
// both hosts.
var capturedLockRefusals = map[string]string{
	"ubuntu 24.04 apt-get install, held by apt-get": "E: Could not get lock /var/lib/dpkg/lock-frontend. It is held by process 31995 (apt-get)\n" +
		"E: Unable to acquire the dpkg frontend lock (/var/lib/dpkg/lock-frontend), is another process using it?",
	"apt-get install, dpkg frontend lock": "E: Could not get lock /var/lib/dpkg/lock-frontend. It is held by process 512 (python3)\n" +
		"E: Unable to acquire the dpkg frontend lock (/var/lib/dpkg/lock-frontend), is another process using it?",
	"apt-get update, lists lock": "Reading package lists...\n" +
		"E: Could not get lock /var/lib/apt/lists/lock. It is held by process 512 (python3)\n" +
		"E: Unable to lock directory /var/lib/apt/lists/",
	"apt-mark hold, dpkg frontend lock": "dpkg: error: dpkg frontend lock was locked by another process with pid 512\n" +
		"Note: removing the lock file is always wrong, can damage the locked area\n" +
		"and the entire system. See <https://wiki.debian.org/Teams/Dpkg/FAQ#db-lock>.\n" +
		"E: Sub-process dpkg --set-selections returned an error code (2)\n" +
		"E: Executing dpkg failed. Are you root?",
}

// Lock refusal texts taken from the apt and dpkg sources of older releases,
// NOT captured on a node. apt before 1.9 printed the errno form; dpkg before
// 1.20 printed "is locked" for the frontend and the database locks.
var sourceLockRefusals = map[string]string{
	"apt 1.6 errno form":           "E: Could not get lock /var/lib/dpkg/lock-frontend - open (11: Resource temporarily unavailable)",
	"apt administration dir":       "E: Unable to lock the administration directory (/var/lib/dpkg/), is another process using it?",
	"apt download dir":             "E: Unable to lock the download directory",
	"dpkg 1.19 frontend":           "dpkg: error: dpkg frontend is locked by another process",
	"dpkg 1.19 status database":    "dpkg: error: dpkg status database is locked by another process",
	"dpkg 1.21 status database":    "dpkg: error: dpkg status database lock was locked by another process with pid 7",
	"upper case from a wrapper":    "E: COULD NOT GET LOCK /var/lib/dpkg/lock",
	"apt archives lock, apt 2.7.x": "E: Could not get lock /var/cache/apt/archives/lock. It is held by process 9 (apt-get)",
}

func TestIsPackageLockRefusalRecognisesEveryKnownText(t *testing.T) {
	for name, text := range capturedLockRefusals {
		if !IsPackageLockRefusal(text) {
			t.Errorf("captured refusal %q was not recognised", name)
		}
	}
	for name, text := range sourceLockRefusals {
		if !IsPackageLockRefusal(text) {
			t.Errorf("source refusal %q was not recognised", name)
		}
	}
}

// waitedThenFailed is the output of an apt-get on apt 2.8.4 (Ubuntu 24.04)
// that waited for the lock with DPkg::Lock::Timeout, got it, and then failed
// for another reason. apt 2.8.4 prints the wait line once a second even with
// no terminal (captured on an Ubuntu 24.04 host); apt 2.6.2 printed nothing.
const waitedThenFailed = "Waiting for cache lock: Could not get lock /var/lib/dpkg/lock-frontend. It is held by process 32524 (apt-get)...\n" +
	"Waiting for cache lock: Could not get lock /var/lib/dpkg/lock-frontend. It is held by process 32524 (apt-get)...\n" +
	"Reading package lists...\n" +
	"E: Version '1.35.9-*' for 'kubeadm' was not found"

// The wait lines of apt's own lock wait are not a refusal: the command got the
// lock. A failure after them is the command's own failure.
func TestIsPackageLockRefusalIgnoresAptsOwnWaitLines(t *testing.T) {
	if IsPackageLockRefusal(waitedThenFailed) {
		t.Error("an apt-get that waited, got the lock and then failed was read as a lock refusal")
	}
	// apt on a terminal ends the wait line with a carriage return instead.
	if IsPackageLockRefusal(strings.ReplaceAll(waitedThenFailed, "...\n", "...\r")) {
		t.Error("carriage-return wait lines were read as a lock refusal")
	}
	// A refusal after the wait lines (apt gave up at its own timeout) is still
	// a refusal.
	gaveUp := "Waiting for cache lock: Could not get lock /var/lib/dpkg/lock-frontend. It is held by process 9 (apt-get)...\n" +
		capturedLockRefusals["apt-get install, dpkg frontend lock"]
	if !IsPackageLockRefusal(gaveUp) {
		t.Error("apt's refusal after its own wait was not recognised")
	}
}

func TestPackageLockWaitReturnsAFailureAfterAptsOwnWaitAtOnce(t *testing.T) {
	clock := newFakeLockClock()
	var progress []progressCall
	runs := 0
	out, err := testLockWait(clock, freeProbe, &progress).Run(func() (string, error) {
		runs++
		return waitedThenFailed, exitStatus(t, 100)
	})
	if err == nil || errors.Is(err, ErrPackageLockTimeout) || runs != 1 || out != waitedThenFailed {
		t.Fatalf("Run = %v after %d runs; want the command's own failure after one run", err, runs)
	}
}

func TestIsPackageLockRefusalRejectsOrdinaryErrors(t *testing.T) {
	for _, text := range []string{
		"",
		"E: Unable to locate package kubeadm",
		"E: Version '1.35.9-*' for 'kubeadm' was not found",
		"E: Held packages were changed and -y was used without --allow-change-held-packages.",
		"E: Sub-process /usr/bin/dpkg returned an error code (1)",
		"W: Failed to fetch https://pkgs.k8s.io/core:/stable:/v1.35/deb/InRelease  Could not resolve 'pkgs.k8s.io'",
		"kubeadm set on hold.",
	} {
		if IsPackageLockRefusal(text) {
			t.Errorf("ordinary output %q was read as a lock refusal", text)
		}
	}
}

// fakeLockClock is a clock that moves only when the runner sleeps, so no test
// waits on a real clock.
type fakeLockClock struct {
	now    time.Time
	slept  time.Duration
	sleeps int
}

func newFakeLockClock() *fakeLockClock {
	return &fakeLockClock{now: time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC)}
}

func (c *fakeLockClock) Now() time.Time { return c.now }

func (c *fakeLockClock) Sleep(d time.Duration) {
	c.now = c.now.Add(d)
	c.slept += d
	c.sleeps++
}

type progressCall struct {
	lock   string
	waited time.Duration
}

func testLockWait(clock *fakeLockClock, probe func() (bool, string, error), progress *[]progressCall) PackageLockWait {
	return PackageLockWait{
		Ceiling: PackageLockCeiling,
		Probe:   probe,
		Now:     clock.Now,
		Sleep:   clock.Sleep,
		Progress: func(lock string, waited time.Duration) {
			*progress = append(*progress, progressCall{lock, waited})
		},
	}
}

func freeProbe() (bool, string, error) { return false, "", nil }

// T1: the probe says held for a while; the command runs once the lock is free,
// and the progress function heard about the wait.
func TestPackageLockWaitRunsTheCommandOnceTheLockIsFree(t *testing.T) {
	clock := newFakeLockClock()
	start := clock.Now()
	probe := func() (bool, string, error) {
		if clock.Now().Sub(start) < 75*time.Second {
			return true, "/var/lib/dpkg/lock-frontend", nil
		}
		return false, "", nil
	}
	var progress []progressCall
	runs := 0
	out, err := testLockWait(clock, probe, &progress).Run(func() (string, error) {
		runs++
		if clock.Now().Sub(start) < 75*time.Second {
			t.Error("the command ran while the probe said the lock is held")
		}
		return "done", nil
	})
	if err != nil || out != "done" {
		t.Fatalf("Run = %q, %v; want done, nil", out, err)
	}
	if runs != 1 {
		t.Errorf("command ran %d times, want 1", runs)
	}
	if clock.slept < 75*time.Second || clock.slept > 80*time.Second {
		t.Errorf("waited %s, want 75s to 80s", clock.slept)
	}
	want := []progressCall{
		{"/var/lib/dpkg/lock-frontend", 0},
		{"/var/lib/dpkg/lock-frontend", 30 * time.Second},
		{"/var/lib/dpkg/lock-frontend", 60 * time.Second},
	}
	if fmt.Sprint(progress) != fmt.Sprint(want) {
		t.Errorf("progress = %v, want %v", progress, want)
	}
}

// T2: the command itself reports the lock twice (another process took the
// lock after the probe), then succeeds.
func TestPackageLockWaitRetriesARefusalThenReturnsTheSuccess(t *testing.T) {
	clock := newFakeLockClock()
	var progress []progressCall
	runs := 0
	out, err := testLockWait(clock, freeProbe, &progress).Run(func() (string, error) {
		runs++
		if runs <= 2 {
			return capturedLockRefusals["apt-get install, dpkg frontend lock"], exitStatus(t, 100)
		}
		return "Setting up kubeadm", nil
	})
	if err != nil || out != "Setting up kubeadm" {
		t.Fatalf("Run = %q, %v; want the success", out, err)
	}
	if runs != 3 {
		t.Errorf("command ran %d times, want 3", runs)
	}
	if len(progress) == 0 || progress[0].lock != "/var/lib/dpkg/lock-frontend" {
		t.Errorf("progress = %v, want a wait line that names the lock from the refusal", progress)
	}
}

// T3: the lock never comes free. The runner gives up at the ceiling with the
// typed timeout error, and never runs the command.
func TestPackageLockWaitGivesUpAtTheCeiling(t *testing.T) {
	clock := newFakeLockClock()
	probe := func() (bool, string, error) { return true, "/var/lib/apt/lists/lock", nil }
	var progress []progressCall
	runs := 0
	_, err := testLockWait(clock, probe, &progress).Run(func() (string, error) {
		runs++
		return "", nil
	})
	if !errors.Is(err, ErrPackageLockTimeout) {
		t.Fatalf("err = %v, want ErrPackageLockTimeout", err)
	}
	var lockErr *PackageLockTimeoutError
	if !errors.As(err, &lockErr) || lockErr.Lock != "/var/lib/apt/lists/lock" {
		t.Fatalf("err = %#v, want a PackageLockTimeoutError for the lists lock", err)
	}
	if !strings.HasPrefix(err.Error(), "package lock timeout: ") || !strings.Contains(err.Error(), "/var/lib/apt/lists/lock") {
		t.Errorf("err text = %q, want the prefix and the lock path", err.Error())
	}
	if runs != 0 {
		t.Errorf("command ran %d times while the lock was held, want 0", runs)
	}
	if clock.slept < PackageLockCeiling || clock.slept > PackageLockCeiling+PackageLockPollInterval {
		t.Errorf("waited %s, want the ceiling %s", clock.slept, PackageLockCeiling)
	}
	if len(progress) != int(PackageLockCeiling/PackageLockProgressInterval) {
		t.Errorf("progress lines = %d, want one each %s", len(progress), PackageLockProgressInterval)
	}
}

// T3, the refusal path: the probe sees nothing, but the command keeps
// refusing. The runner stops at the ceiling and keeps the last output.
func TestPackageLockWaitGivesUpAtTheCeilingOnRepeatedRefusals(t *testing.T) {
	clock := newFakeLockClock()
	var progress []progressCall
	runs := 0
	refusal := capturedLockRefusals["apt-mark hold, dpkg frontend lock"]
	out, err := testLockWait(clock, freeProbe, &progress).Run(func() (string, error) {
		runs++
		return refusal, exitStatus(t, 100)
	})
	if !errors.Is(err, ErrPackageLockTimeout) {
		t.Fatalf("err = %v, want ErrPackageLockTimeout", err)
	}
	if out != refusal {
		t.Errorf("out = %q, want the last refusal", out)
	}
	if max := int(PackageLockCeiling/PackageLockPollInterval) + 1; runs > max {
		t.Errorf("command ran %d times, want at most %d", runs, max)
	}
}

// T4: a failure that is not about the lock returns at once.
func TestPackageLockWaitReturnsAnOrdinaryFailureAtOnce(t *testing.T) {
	clock := newFakeLockClock()
	var progress []progressCall
	runs := 0
	out, err := testLockWait(clock, freeProbe, &progress).Run(func() (string, error) {
		runs++
		return "E: Unable to locate package kubeadm", exitStatus(t, 100)
	})
	if err == nil || errors.Is(err, ErrPackageLockTimeout) {
		t.Fatalf("err = %v, want the command's own error", err)
	}
	if out != "E: Unable to locate package kubeadm" || runs != 1 || clock.sleeps != 0 {
		t.Errorf("out %q, runs %d, sleeps %d; want the output, one run, no sleep", out, runs, clock.sleeps)
	}
}

// T4: a hang kill with a free lock is an ordinary failure.
func TestPackageLockWaitReturnsAHangWithAFreeLockAtOnce(t *testing.T) {
	clock := newFakeLockClock()
	var progress []progressCall
	runs := 0
	_, err := testLockWait(clock, freeProbe, &progress).Run(func() (string, error) {
		runs++
		return "", fmt.Errorf("%w (no output for 1m0s)", ErrCommandHung)
	})
	if !errors.Is(err, ErrCommandHung) || runs != 1 {
		t.Fatalf("err %v, runs %d; want the hang error after one run", err, runs)
	}
}

// T4: a hang kill while the probe says held is a lock wait. apt-get prints
// nothing while it waits for the dpkg lock with no terminal (captured on the
// build host), so the 60 second silence rule kills it.
func TestPackageLockWaitTreatsAHangUnderAHeldLockAsAWait(t *testing.T) {
	clock := newFakeLockClock()
	runs := 0
	// The lock is held when the hang is seen, and free after one wait step.
	probe := func() (bool, string, error) {
		return runs == 1 && clock.slept == 0, "/var/lib/dpkg/lock-frontend", nil
	}
	var progress []progressCall
	out, err := testLockWait(clock, probe, &progress).Run(func() (string, error) {
		runs++
		if runs == 1 {
			return "", fmt.Errorf("%w (no output for 1m0s)", ErrCommandHung)
		}
		return "ok", nil
	})
	if err != nil || out != "ok" || runs != 2 {
		t.Fatalf("Run = %q, %v after %d runs; want ok after 2", out, err, runs)
	}
	if len(progress) == 0 {
		t.Error("the wait after the hang sent no progress line")
	}
}

// T4: exit code 100 with a held probe is a lock wait even when the text is
// unknown (a future apt wording).
func TestPackageLockWaitTreatsExit100UnderAHeldLockAsAWait(t *testing.T) {
	clock := newFakeLockClock()
	runs := 0
	probe := func() (bool, string, error) {
		return runs == 1 && clock.slept == 0, "/var/lib/dpkg/lock", nil
	}
	var progress []progressCall
	out, err := testLockWait(clock, probe, &progress).Run(func() (string, error) {
		runs++
		if runs == 1 {
			return "E: some future wording", exitStatus(t, 100)
		}
		return "ok", nil
	})
	if err != nil || out != "ok" || runs != 2 {
		t.Fatalf("Run = %q, %v after %d runs; want ok after 2", out, err, runs)
	}
}

// A probe that cannot read the locks does not block the command: the runner
// runs it and relies on the refusal test.
func TestPackageLockWaitRunsTheCommandWhenTheProbeFails(t *testing.T) {
	clock := newFakeLockClock()
	probe := func() (bool, string, error) { return false, "", errors.New("permission denied") }
	var progress []progressCall
	out, err := testLockWait(clock, probe, &progress).Run(func() (string, error) { return "ok", nil })
	if err != nil || out != "ok" {
		t.Fatalf("Run = %q, %v; want ok", out, err)
	}
}

// The apt-get command line carries the lock timeout, the non-interactive front
// end and the needrestart list mode.
func TestAptGetCommandLines(t *testing.T) {
	if got, want := AptGetLockTimeoutOption, "DPkg::Lock::Timeout=600"; got != want {
		t.Errorf("AptGetLockTimeoutOption = %q, want %q", got, want)
	}
	shell := AptGetShell("install -y 'kubeadm=1.35.9-*'")
	want := "DEBIAN_FRONTEND=noninteractive NEEDRESTART_MODE=l apt-get -o DPkg::Lock::Timeout=600 install -y 'kubeadm=1.35.9-*'"
	if shell != want {
		t.Errorf("AptGetShell = %q, want %q", shell, want)
	}
	args := AptGetArgs("install", "--yes", "x=1")
	if strings.Join(args, " ") != "-o DPkg::Lock::Timeout=600 install --yes x=1" {
		t.Errorf("AptGetArgs = %q", args)
	}
	if strings.Join(AptGetEnv, " ") != "DEBIAN_FRONTEND=noninteractive NEEDRESTART_MODE=l" {
		t.Errorf("AptGetEnv = %q", AptGetEnv)
	}
}

// exitStatus returns a real *exec.ExitError with the given code.
func exitStatus(t *testing.T, code int) error {
	t.Helper()
	err := exec.Command("/bin/sh", "-c", fmt.Sprintf("exit %d", code)).Run()
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) || exitErr.ExitCode() != code {
		t.Fatalf("could not make an exit status %d: %v", code, err)
	}
	return err
}
