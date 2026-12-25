package maintenance

import (
	"bytes"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/runos-official/nodeagent/commons"
)

// The maintenance packages command must wait for a package lock that an
// unattended run holds, for at most the ceiling (ruling R10, header H8).

// lockRefusal is what apt-mark printed on the build host while another process
// held the dpkg frontend lock.
const lockRefusal = "dpkg: error: dpkg frontend lock was locked by another process with pid 4242\n" +
	"E: Sub-process dpkg --set-selections returned an error code (2)\n" +
	"E: Executing dpkg failed. Are you root?"

type execCall struct {
	env  []string
	name string
	args []string
}

// fakeExec records each command and answers from respond.
type fakeExec struct {
	calls   []execCall
	respond func(call execCall, n int) (string, error)
}

func (f *fakeExec) run(env []string, name string, args ...string) (string, error) {
	call := execCall{env: env, name: name, args: args}
	f.calls = append(f.calls, call)
	return f.respond(call, len(f.calls))
}

type fakeClock struct{ now time.Time }

func (c *fakeClock) Now() time.Time        { return c.now }
func (c *fakeClock) Sleep(d time.Duration) { c.now = c.now.Add(d) }

// testSystemRunner is the real systemPackageRunner with a fake executor, a
// fake clock and a probe that says the locks are free.
func testSystemRunner(exec *fakeExec, stderr *bytes.Buffer) (systemPackageRunner, *fakeClock) {
	clock := &fakeClock{now: time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC)}
	r := newSystemPackageRunner(stderr)
	r.exec = exec.run
	r.lockWait.Now = clock.Now
	r.lockWait.Sleep = clock.Sleep
	r.lockWait.Probe = func() (bool, string, error) { return false, "", nil }
	return r, clock
}

// T7, criterion 2: the maintenance install carries the lock timeout option,
// the non-interactive front end and the needrestart list mode.
func TestSystemRunnerInstallCarriesTheLockOptions(t *testing.T) {
	exec := &fakeExec{respond: func(execCall, int) (string, error) { return "", nil }}
	r, _ := testSystemRunner(exec, &bytes.Buffer{})
	if err := r.installVersion("containerd", "1.7.28-0ubuntu1~24.04.2"); err != nil {
		t.Fatal(err)
	}
	if len(exec.calls) != 1 {
		t.Fatalf("calls = %+v, want one", exec.calls)
	}
	call := exec.calls[0]
	if call.name != "apt-get" {
		t.Fatalf("name = %q, want apt-get", call.name)
	}
	if want := []string{"-o", "DPkg::Lock::Timeout=600", "install", "--yes", "--only-upgrade", "--no-remove",
		"containerd=1.7.28-0ubuntu1~24.04.2"}; !slices.Equal(call.args, want) {
		t.Errorf("args = %q, want %q", call.args, want)
	}
	for _, v := range []string{"DEBIAN_FRONTEND=noninteractive", "NEEDRESTART_MODE=l", "LC_ALL=C"} {
		if !slices.Contains(call.env, v) {
			t.Errorf("env lacks %s: %q", v, call.env)
		}
	}
}

// T10: a lock refusal on the unhold is retried, and the command then goes on.
func TestSystemRunnerSetHoldWaitsForTheLock(t *testing.T) {
	exec := &fakeExec{respond: func(_ execCall, n int) (string, error) {
		if n <= 2 {
			return lockRefusal, errors.New("exit status 100")
		}
		return "Canceled hold on containerd.", nil
	}}
	var stderr bytes.Buffer
	r, _ := testSystemRunner(exec, &stderr)
	if err := r.setHold("containerd", false); err != nil {
		t.Fatalf("setHold = %v, want success after the lock came free", err)
	}
	if len(exec.calls) != 3 {
		t.Errorf("apt-mark ran %d times, want 3", len(exec.calls))
	}
	if !strings.Contains(stderr.String(), "Waiting for the package lock") {
		t.Errorf("stderr = %q, want a wait line", stderr.String())
	}
}

// T10: the probe says held. The command prints a wait line when it starts to
// wait and one each 30 seconds, and runs apt-mark once the lock is free.
func TestSystemRunnerPrintsWaitLinesWhileTheProbeSaysHeld(t *testing.T) {
	exec := &fakeExec{respond: func(execCall, int) (string, error) { return "", nil }}
	var stderr bytes.Buffer
	r, clock := testSystemRunner(exec, &stderr)
	start := clock.now
	r.lockWait.Probe = func() (bool, string, error) {
		return clock.now.Sub(start) < 65*time.Second, "/var/lib/dpkg/lock-frontend", nil
	}
	if err := r.setHold("containerd", true); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(stderr.String()), "\n")
	if len(lines) != 3 || !strings.Contains(lines[0], "/var/lib/dpkg/lock-frontend") {
		t.Errorf("stderr lines = %q, want 3 wait lines that name the lock", lines)
	}
	if len(exec.calls) != 1 {
		t.Errorf("apt-mark ran %d times, want 1", len(exec.calls))
	}
}

// T10: past the ceiling setHold and installVersion return the typed timeout.
func TestSystemRunnerReturnsTheLockTimeoutPastTheCeiling(t *testing.T) {
	exec := &fakeExec{respond: func(execCall, int) (string, error) { return lockRefusal, errors.New("exit status 100") }}
	r, _ := testSystemRunner(exec, &bytes.Buffer{})
	if err := r.setHold("containerd", false); !errors.Is(err, commons.ErrPackageLockTimeout) {
		t.Errorf("setHold = %v, want ErrPackageLockTimeout", err)
	}
	if err := r.installVersion("containerd", "1.7.28-0ubuntu1~24.04.2"); !errors.Is(err, commons.ErrPackageLockTimeout) {
		t.Errorf("installVersion = %v, want ErrPackageLockTimeout", err)
	}
}

// The reads take no lock, so they do not wait.
func TestSystemRunnerReadsDoNotWait(t *testing.T) {
	exec := &fakeExec{respond: func(execCall, int) (string, error) { return "", nil }}
	r, clock := testSystemRunner(exec, &bytes.Buffer{})
	start := clock.now
	r.lockWait.Probe = func() (bool, string, error) { return true, "/var/lib/dpkg/lock-frontend", nil }
	_, _ = r.isHeld("containerd")
	_, _, _ = r.candidateVersion("containerd")
	if clock.now != start {
		t.Errorf("a read waited %s for the lock", clock.now.Sub(start))
	}
}

func lockTimeout() error {
	return &commons.PackageLockTimeoutError{Lock: "/var/lib/dpkg/lock-frontend", Waited: commons.PackageLockCeiling}
}

// T10: a lock timeout on the unhold gives the lock-timeout reason, a failed
// status and a hold attempt after it.
func TestRunPackagesReportsALockTimeoutOnTheUnhold(t *testing.T) {
	runner := newFakePackageRunner()
	runner.installed["containerd"] = "1.7.24-1ubuntu1"
	runner.candidate["containerd"] = "1.7.24-1ubuntu2"
	runner.held["containerd"] = true
	runner.fail["unhold:containerd"] = lockTimeout()

	report, err := runPackages(runner, []string{"containerd"}, false)
	if !errors.Is(err, commons.ErrPackageLockTimeout) {
		t.Errorf("err = %v, want ErrPackageLockTimeout", err)
	}
	if report.Status != statusFailed {
		t.Errorf("status = %q, want %q", report.Status, statusFailed)
	}
	got := report.Packages[0]
	if got.Reason != "lock-timeout" || got.Moved || !got.HeldAfter {
		t.Errorf("result = %+v, want lock-timeout, not moved, held", got)
	}
	unhold := slices.Index(runner.calls, "unhold:containerd")
	hold := slices.Index(runner.calls, "hold:containerd")
	if unhold < 0 || hold < unhold {
		t.Errorf("calls = %q, want a hold attempt after the unhold", runner.calls)
	}
	if slices.ContainsFunc(runner.calls, func(c string) bool { return strings.HasPrefix(c, "install:") }) {
		t.Errorf("calls = %q, want no install after a lock timeout", runner.calls)
	}
}

// T10: a lock timeout on the install gives the same reason and status.
func TestRunPackagesReportsALockTimeoutOnTheInstall(t *testing.T) {
	runner := newFakePackageRunner()
	runner.installed["containerd"] = "1.7.24-1ubuntu1"
	runner.candidate["containerd"] = "1.7.24-1ubuntu2"
	runner.held["containerd"] = true
	runner.fail["install:containerd"] = lockTimeout()

	report, err := runPackages(runner, []string{"containerd"}, false)
	if !errors.Is(err, commons.ErrPackageLockTimeout) || report.Status != statusFailed {
		t.Errorf("err %v, status %q; want the lock timeout and failed", err, report.Status)
	}
	if got := report.Packages[0]; got.Reason != "lock-timeout" || !got.HeldAfter {
		t.Errorf("result = %+v, want lock-timeout and held", got)
	}
}

// FCR 3037: a timeout of the final hold has the same reason. The package moved,
// and the report says that it is not held.
func TestRunPackagesReportsALockTimeoutOnTheFinalHold(t *testing.T) {
	for name, installErr := range map[string]error{"after a move": nil, "after a failed install": errors.New("E: broken")} {
		t.Run(name, func(t *testing.T) {
			runner := newFakePackageRunner()
			runner.installed["containerd"] = "1.7.24-1ubuntu1"
			runner.candidate["containerd"] = "1.7.24-1ubuntu2"
			runner.held["containerd"] = true
			runner.fail["hold:containerd"] = lockTimeout()
			if installErr != nil {
				runner.fail["install:containerd"] = installErr
			}

			report, err := runPackages(runner, []string{"containerd"}, false)
			if !errors.Is(err, commons.ErrPackageLockTimeout) || report.Status != statusFailed {
				t.Errorf("err %v, status %q; want the lock timeout and failed", err, report.Status)
			}
			want := reasonLockTimeout
			if installErr != nil {
				want = reasonInstallFailed // the earlier reason stays
			}
			got := report.Packages[0]
			if got.Reason != want || got.Moved != (installErr == nil) || got.HeldAfter {
				t.Errorf("result = %+v, want reason %s, not held", got, want)
			}
		})
	}
}
