package k8s

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// helmCluster puts a helm and a kubectl on PATH that keep one release in files.
// status holds its state, and started the time when its last operation began.
func helmCluster(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	helm := `#!/bin/sh
cd "` + dir + `"
echo "helm $*" >> calls
case $1 in
status)
  [ -f status ] || { echo "Error: release: not found" >&2; exit 1; }
  [ -f unreadable ] && { echo "Error: Kubernetes cluster unreachable" >&2; exit 1; }
  printf '{"name":"cert-manager","version":%s,"info":{"status":"%s","last_deployed":"%s"}}' "$(cat version)" "$(cat status)" "$(cat started)";;
upgrade)
  case "$(cat status 2>/dev/null)" in pending-*) echo "Error: UPGRADE FAILED: another operation (install/upgrade/rollback) is in progress" >&2; exit 1;; esac
  [ -f slow ] && { [ -d busy ] && { echo "two at once" >> calls; exit 1; }; mkdir busy; sleep 0.2; rmdir busy; }
  echo deployed > status; echo 'Release "cert-manager" has been upgraded';;
esac
`
	kubectl := `#!/bin/sh
cd "` + dir + `"
echo "kubectl $*" >> calls
[ -f finished ] && { echo deployed > status; exit 0; }
rm -f status
`
	for name, text := range map[string]string{"helm": helm, "kubectl": kubectl} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	helmReleases.Clear()
	oldPath, oldSleep, oldNow := KubectlPath, helmSleep, helmNow
	t.Cleanup(func() { KubectlPath, helmSleep, helmNow = oldPath, oldSleep, oldNow })
	KubectlPath = filepath.Join(dir, "kubectl")
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	return dir
}

func putFile(t *testing.T, dir, name, text string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

func calls(t *testing.T, dir string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, "calls"))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func pendingSince(t *testing.T, dir, status string, age time.Duration) {
	t.Helper()
	putFile(t, dir, "status", status)
	putFile(t, dir, "version", "3")
	putFile(t, dir, "started", time.Now().Add(-age).Format(time.RFC3339Nano))
}

func installCertManager() (string, error) {
	return InstallHelmChart("oci://charts.example.test", "", "cert-manager", "cert-manager", "cert-manager", "", "")
}

func TestHelmInstallWaitsForAnOperationThatStillRuns(t *testing.T) {
	dir := helmCluster(t)
	pendingSince(t, dir, "pending-install", 30*time.Second)
	sleeps := 0
	helmSleep = func(time.Duration) {
		if sleeps++; sleeps == 3 {
			putFile(t, dir, "status", "deployed")
		}
	}
	if out, err := installCertManager(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	if sleeps != 3 || strings.Contains(calls(t, dir), "kubectl") {
		t.Fatalf("sleeps %d, calls:\n%s", sleeps, calls(t, dir))
	}
}

func TestHelmInstallClearsALockThatNobodyHoldsAnyMore(t *testing.T) {
	for _, status := range []string{"pending-install", "pending-upgrade", "pending-rollback"} {
		dir := helmCluster(t)
		pendingSince(t, dir, status, helmLockStale+time.Minute)
		helmSleep = func(time.Duration) { t.Fatal("waits for an old lock") }
		if out, err := installCertManager(); err != nil {
			t.Fatalf("%s: %v: %s", status, err, out)
		}
		// Only the revision that is still pending goes, never one that ended in the meantime.
		want := "kubectl delete secrets -n cert-manager -l owner=helm,name=cert-manager,version=3,status=" + status
		if !strings.Contains(calls(t, dir), want) {
			t.Fatalf("no %q in:\n%s", want, calls(t, dir))
		}
	}
}

func TestHelmInstallDoesNotTrustAClockThatIsAhead(t *testing.T) {
	dir := helmCluster(t)
	pendingSince(t, dir, "pending-upgrade", -time.Hour)
	advance := fakeHelmClock()
	if _, err := installCertManager(); err == nil {
		t.Fatal("the lock went at the first look")
	}
	advance(helmLockStale)
	if out, err := installCertManager(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	if !strings.Contains(calls(t, dir), "kubectl delete secrets") {
		t.Fatalf("calls:\n%s", calls(t, dir))
	}
}

// fakeHelmClock lets the time go on only by the waits, and by what the test adds.
func fakeHelmClock() func(time.Duration) {
	now := time.Now()
	helmNow = func() time.Time { return now }
	helmSleep = func(d time.Duration) { now = now.Add(d) }
	return func(d time.Duration) { now = now.Add(d) }
}

// The caller gives an install 150 seconds or more in all, and three tries. The
// helm of the first try was killed at once.
func TestHelmInstallAfterAKilledHelmSaysWhenATryHelps(t *testing.T) {
	dir := helmCluster(t)
	pendingSince(t, dir, "pending-install", 0)
	advance := fakeHelmClock()
	start := helmNow()
	for try := 1; try <= 3; try++ {
		before := helmNow()
		_, err := installCertManager()
		if err == nil {
			t.Fatalf("try %d cleared a young lock", try)
		}
		if took := helmNow().Sub(before); took > 90*time.Second {
			t.Fatalf("try %d held its worker for %s", try, took)
		}
		for _, want := range []string{"cert-manager", "pending-install", "revision 3", start.Add(helmLockStale).UTC().Format("2006-01-02T15:04")} {
			if !strings.Contains(err.Error(), want) {
				t.Fatalf("no %q in: %v", want, err)
			}
		}
		advance(2 * time.Second)
	}
	if strings.Contains(calls(t, dir), "kubectl") || strings.Contains(calls(t, dir), "helm upgrade") {
		t.Fatalf("calls:\n%s", calls(t, dir))
	}
	advance(helmLockStale)
	before := helmNow()
	if out, err := installCertManager(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	if helmNow() != before {
		t.Fatal("the try after the time in the error waited")
	}
}

func TestHelmInstallDoesNotWaitLongForAnOperationOfThisAgent(t *testing.T) {
	dir := helmCluster(t)
	fakeHelmClock()
	before := helmNow()
	_, err := withHelmRelease("cert-manager", "cert-manager", func(*helmRelease, time.Time) (string, error) {
		return installCertManager()
	})
	if err == nil || !strings.Contains(err.Error(), "release cert-manager is busy") {
		t.Fatalf("got %v", err)
	}
	if took := helmNow().Sub(before); took > 90*time.Second {
		t.Fatalf("waited %s", took)
	}
	if _, err := os.Stat(filepath.Join(dir, "calls")); err == nil {
		t.Fatalf("calls:\n%s", calls(t, dir))
	}
	if out, err := installCertManager(); err != nil {
		t.Fatalf("the slot stays held: %v: %s", err, out)
	}
}

func TestHelmInstallGoesOnWithoutALock(t *testing.T) {
	for name, set := range map[string]func(dir string){
		"no release":  func(string) {},
		"deployed":    func(dir string) { pendingSince(t, dir, "deployed", time.Hour) },
		"failed":      func(dir string) { pendingSince(t, dir, "failed", time.Hour) },
		"no answer":   func(dir string) { pendingSince(t, dir, "deployed", time.Hour); putFile(t, dir, "unreadable", "") },
		"uninstalled": func(dir string) { pendingSince(t, dir, "uninstalled", time.Hour) },
	} {
		dir := helmCluster(t)
		set(dir)
		helmSleep = func(time.Duration) { t.Fatalf("%s: waits", name) }
		if out, err := installCertManager(); err != nil {
			t.Fatalf("%s: %v: %s", name, err, out)
		}
		if strings.Contains(calls(t, dir), "kubectl") {
			t.Fatalf("%s: calls:\n%s", name, calls(t, dir))
		}
	}
}

func TestTwoInstallsOfOneReleaseRunOneAfterTheOther(t *testing.T) {
	dir := helmCluster(t)
	putFile(t, dir, "slow", "")
	var wg sync.WaitGroup
	errs := make([]error, 4)
	for i := range errs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			out, err := installCertManager()
			if err != nil {
				errs[i] = fmt.Errorf("%w: %s", err, out)
			}
		}()
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			t.Error(err)
		}
	}
	if strings.Contains(calls(t, dir), "two at once") {
		t.Fatalf("calls:\n%s", calls(t, dir))
	}
}
