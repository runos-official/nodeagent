package maintenance

import (
	"bytes"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/runos-official/nodeagent/commons"
)

const (
	oldHAProxy = "2.8.5-1ubuntu3"
	newHAProxy = "2.8.30-0ubuntu0.24.04.2"
)

type fakeHAProxy struct {
	*fakePackageRunner
	// brokenWith names the installed version with which no API server answers.
	brokenWith string
	// halfInstalled makes a failed install leave the new version behind.
	halfInstalled bool
	// downFor is how many tries find no path, before it answers.
	downFor int
}

func (f *fakeHAProxy) installVersion(name, version string) error {
	if f.halfInstalled {
		f.installed[name] = version
	}
	return f.fakePackageRunner.installVersion(name, version)
}

func (f *fakeHAProxy) download(name, version string) error {
	f.calls = append(f.calls, "download:"+version)
	return f.fail["download:"+version]
}

func (f *fakeHAProxy) saveWayBack(name, version string) error {
	f.calls = append(f.calls, "save:"+version)
	return f.fail["save:"+version]
}

func (f *fakeHAProxy) restart() error {
	f.calls = append(f.calls, "restart:"+f.installed[haproxyPackage])
	return f.fail["restart:"+f.installed[haproxyPackage]]
}

func (f *fakeHAProxy) runsInstalled() error { return f.fail["runs"] }

func (f *fakeHAProxy) putBack(name, version string) error {
	f.calls = append(f.calls, "back:"+version)
	if err := f.fail["back"]; err != nil {
		return err
	}
	f.installed[name] = version
	return nil
}

func (f *fakeHAProxy) apiPath() error {
	f.calls = append(f.calls, "path")
	if f.downFor > 0 {
		f.downFor--
		return errors.New("connection refused")
	}
	if f.brokenWith == "always" || f.installed[haproxyPackage] == f.brokenWith {
		return errors.New("connection refused")
	}
	return nil
}

func newFakeHAProxy(t *testing.T) *fakeHAProxy {
	t.Helper()
	before, wait, poll, reload := apiPathWaitBefore, apiPathWait, apiPathPoll, reloadWait
	apiPathWaitBefore, apiPathWait, apiPathPoll, reloadWait = 50*time.Millisecond, 5*time.Millisecond, time.Millisecond, 5*time.Millisecond
	t.Cleanup(func() { apiPathWaitBefore, apiPathWait, apiPathPoll, reloadWait = before, wait, poll, reload })
	f := &fakeHAProxy{fakePackageRunner: newFakePackageRunner()}
	f.installed[haproxyPackage], f.candidate[haproxyPackage] = oldHAProxy, newHAProxy
	f.held[haproxyPackage] = true
	return f
}

// changed says whether a call changed the node. A download does not.
func (f *fakeHAProxy) changed() bool {
	return slices.ContainsFunc(f.calls, func(c string) bool {
		return strings.HasPrefix(c, "install:") || strings.HasPrefix(c, "unhold:") || strings.HasPrefix(c, "back:") || strings.HasPrefix(c, "restart:")
	})
}

func TestHAProxyMovesToTheNewUpstreamVersion(t *testing.T) {
	for _, held := range []bool{true, false} {
		f := newFakeHAProxy(t)
		f.held[haproxyPackage] = held
		report, err := runHAProxy(f, false)
		if err != nil || !report.Moved || report.Status != statusCompleted || !report.APIPathUp || report.RolledBack {
			t.Fatalf("report = %+v, error = %v", report, err)
		}
		install := slices.Index(f.calls, "install:haproxy="+newHAProxy)
		for _, before := range []string{"path", "save:" + oldHAProxy, "download:" + newHAProxy} {
			if at := slices.Index(f.calls, before); at < 0 || at > install {
				t.Errorf("%q does not come before the install: %q", before, f.calls)
			}
		}
		restart := slices.Index(f.calls, "restart:"+newHAProxy)
		if restart < install || !slices.Contains(f.calls[max(restart, 0):], "path") {
			t.Errorf("the path was not checked after a restart into the new version: %q", f.calls)
		}
		if f.held[haproxyPackage] != held {
			t.Errorf("the hold is %v after the update, want %v as before", f.held[haproxyPackage], held)
		}
	}
}

func TestHAProxyIsNotTouchedWhenACheckFails(t *testing.T) {
	for _, c := range []struct {
		name, reason string
		fails        bool
		arrange      func(*fakeHAProxy)
	}{
		{"not installed", reasonNotInstalled, false, func(f *fakeHAProxy) { delete(f.installed, haproxyPackage) }},
		{"no candidate", reasonNoCandidate, false, func(f *fakeHAProxy) { delete(f.candidate, haproxyPackage) }},
		{"up to date", reasonUpToDate, false, func(f *fakeHAProxy) { f.installed[haproxyPackage] = newHAProxy }},
		{"installed but never started", reasonOldProgram, true, func(f *fakeHAProxy) {
			f.installed[haproxyPackage], f.fail["runs"] = newHAProxy, errors.New("old")
		}},
		{"another release line", reasonOtherReleaseLine, false, func(f *fakeHAProxy) { f.candidate[haproxyPackage] = "3.0.1-1" }},
		{"older candidate", reasonOtherReleaseLine, false, func(f *fakeHAProxy) { f.candidate[haproxyPackage] = "2.8.4-1" }},
		{"unreadable version", reasonUnreadableVersion, true, func(f *fakeHAProxy) { f.candidate[haproxyPackage] = "unknown" }},
		{"unreadable hold", reasonHoldUnreadable, true, func(f *fakeHAProxy) { f.fail["held:"+haproxyPackage] = errors.New("no") }},
		{"path is down already", reasonAPIPathDown, true, func(f *fakeHAProxy) { f.brokenWith = "always" }},
		{"no way back", reasonNoWayBack, true, func(f *fakeHAProxy) { f.fail["save:"+oldHAProxy] = errors.New("no") }},
		{"new version not there", reasonDownloadFailed, true, func(f *fakeHAProxy) { f.fail["download:"+newHAProxy] = errors.New("no") }},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newFakeHAProxy(t)
			c.arrange(f)
			report, err := runHAProxy(f, false)
			if report.Reason != c.reason || (err != nil) != c.fails || (report.Status == statusFailed) != c.fails || report.Moved {
				t.Errorf("report = %+v, error = %v", report, err)
			}
			if f.changed() {
				t.Errorf("the node was changed: %q", f.calls)
			}
		})
	}
	f := newFakeHAProxy(t)
	if report, err := runHAProxy(f, true); err != nil || report.Reason != reasonDryRun || f.changed() || slices.Contains(f.calls, "save:"+oldHAProxy) {
		t.Errorf("a dry run gives %+v, %v, calls %q", report, err, f.calls)
	}
}

func TestHAProxyGoesBackWhenTheNewVersionDoesNotWork(t *testing.T) {
	for _, c := range []struct {
		name, reason string
		back         bool
		arrange      func(*fakeHAProxy)
	}{
		// The old program can run on after the install, so the path stays up.
		{"new version does not start", reasonRestartFailed, true, func(f *fakeHAProxy) {
			f.fail["restart:"+newHAProxy] = errors.New("exit status 1")
		}},
		{"path lost", reasonPathLost, true, func(f *fakeHAProxy) { f.brokenWith = newHAProxy }},
		{"install failed half way", reasonInstallFailed, true, func(f *fakeHAProxy) {
			f.fail["install:"+haproxyPackage], f.halfInstalled = errors.New("exit status 100"), true
		}},
		{"the way back fails too", reasonPathLost, false, func(f *fakeHAProxy) {
			f.brokenWith, f.fail["back"] = newHAProxy, errors.New("no")
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newFakeHAProxy(t)
			c.arrange(f)
			report, err := runHAProxy(f, false)
			if err == nil || report.Status != statusFailed || report.Reason != c.reason || report.Moved || report.RolledBack != c.back || report.APIPathUp != c.back {
				t.Errorf("report = %+v, error = %v", report, err)
			}
			if !slices.Contains(f.calls, "back:"+oldHAProxy) || !f.held[haproxyPackage] {
				t.Errorf("no way back, or the hold is gone: %q", f.calls)
			}
			if c.back && (f.installed[haproxyPackage] != oldHAProxy || !slices.Contains(f.calls, "restart:"+oldHAProxy)) {
				t.Errorf("installed is %s, calls %q", f.installed[haproxyPackage], f.calls)
			}
		})
	}
}

func TestHAProxyThatDidNotChangeIsNotPutBack(t *testing.T) {
	f := newFakeHAProxy(t)
	f.fail["install:"+haproxyPackage] = errors.New("lock held")
	report, err := runHAProxy(f, false)
	if err == nil || report.Reason != reasonNothingChanged || !report.APIPathUp || slices.Contains(f.calls, "back:"+oldHAProxy) {
		t.Errorf("report = %+v, error = %v, calls %q", report, err, f.calls)
	}
}

func TestHAProxyThatIsUpdatedButNotHeldSaysSo(t *testing.T) {
	f := newFakeHAProxy(t)
	f.fail["hold:"+haproxyPackage] = errors.New("lock held")
	report, err := runHAProxy(f, false)
	if err == nil || report.Status != statusFailed || report.Reason != reasonHoldFailed || !report.Moved || !report.APIPathUp {
		t.Errorf("report = %+v, error = %v", report, err)
	}
}

func TestHAProxyUpdateWaitsForAPathThatIsAwayForAMoment(t *testing.T) {
	f := newFakeHAProxy(t)
	f.downFor = 3
	if report, err := runHAProxy(f, false); err != nil || !report.Moved {
		t.Errorf("report = %+v, error = %v", report, err)
	}
}

func TestHAProxyWaitsForTheLockOnlyWhileThereIsTimeLeft(t *testing.T) {
	r := newHAProxySystemRunner(io.Discard)
	if got := r.beforeChange().lockWait.Ceiling; got <= 0 || got > haproxyLockBudget {
		t.Errorf("a new run may wait %s", got)
	}
	r.started = time.Now().Add(-haproxyLockBudget)
	if got := r.beforeChange().lockWait.Ceiling; got != 0 {
		t.Errorf("a run without time left may still wait %s", got)
	}
	if got := r.lockWait.Ceiling; got != commons.PackageLockCeiling {
		t.Errorf("the way back may wait %s", got)
	}
}

func TestHAProxyCommandReportsJSON(t *testing.T) {
	f := newFakeHAProxy(t)
	cmd := newHAProxyCmd(f)
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetArgs([]string{"--json"})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	var got haproxyReport
	if err := json.Unmarshal(out.Bytes(), &got); err != nil || !got.Moved || got.CandidateVersion != newHAProxy {
		t.Fatalf("output %q, error %v", out.String(), err)
	}
}

func TestHAProxyAptCallsKeepTheAgentConfiguration(t *testing.T) {
	var calls []string
	base := systemPackageRunner{exec: func(_ []string, name string, args ...string) (string, error) {
		calls = append(calls, name+" "+strings.Join(args, " "))
		return "", nil
	}}
	base.lockWait.Now, base.lockWait.Sleep = time.Now, time.Sleep
	base.lockWait.Probe = func() (bool, string, error) { return false, "", nil }
	base.lockWait.Ceiling = time.Second
	r := haproxySystemRunner{base, io.Discard, time.Now()}
	origCache, origBack := packageCache, wayBackDir
	packageCache, wayBackDir = t.TempDir(), filepath.Join(t.TempDir(), "previous")
	t.Cleanup(func() { packageCache, wayBackDir = origCache, origBack })

	// apt-get answers success for a version that no source has any more.
	if err := errors.Join(os.MkdirAll(wayBackDir, 0o755), os.WriteFile(filepath.Join(wayBackDir, "haproxy_2.8.4_amd64.deb"), nil, 0o600)); err != nil {
		t.Fatal(err)
	}
	if err := r.saveWayBack(haproxyPackage, oldHAProxy); err == nil {
		t.Error("a download that left no file counts as done")
	}
	if err := r.putBack(haproxyPackage, oldHAProxy); err == nil {
		t.Error("a version without a file was put back")
	}
	if _, err := packageFile(wayBackDir, haproxyPackage, "2.8.4"); err != nil {
		t.Errorf("a run that stopped early removed the older way back: %v", err)
	}
	name := haproxyPackage + "_" + oldHAProxy + "_amd64.deb"
	if err := os.WriteFile(filepath.Join(packageCache, name), []byte("package"), 0o600); err != nil {
		t.Fatal(err)
	}
	calls = nil
	if err := r.saveWayBack(haproxyPackage, oldHAProxy); err != nil {
		t.Fatal(err)
	}
	// apt-get autoclean removes the file from the package cache.
	if err := os.Remove(filepath.Join(packageCache, name)); err != nil {
		t.Fatal(err)
	}
	if err := r.saveWayBack(haproxyPackage, oldHAProxy); err != nil {
		t.Errorf("the kept file of the installed version was not accepted: %v", err)
	}
	calls = calls[:1]
	if err := errors.Join(r.installVersion(haproxyPackage, newHAProxy), r.restart(), r.putBack(haproxyPackage, oldHAProxy)); err != nil {
		t.Fatal(err)
	}
	kept, err := os.ReadDir(wayBackDir)
	if err != nil || len(kept) != 1 || kept[0].Name() != name {
		t.Errorf("kept files %v, error %v", kept, err)
	}
	apt := slices.DeleteFunc(slices.Clone(calls), func(c string) bool { return !strings.HasPrefix(c, "apt-get ") })
	other := slices.DeleteFunc(slices.Clone(calls), func(c string) bool { return strings.HasPrefix(c, "apt-get ") })
	if want := []string{"systemctl reset-failed haproxy", "systemctl restart haproxy", "systemctl reset-failed haproxy"}; !slices.Equal(other, want) {
		t.Errorf("systemctl calls %q, want %q", other, want)
	}
	if len(apt) != 3 {
		t.Fatalf("apt-get calls %q, want 3", apt)
	}
	for i, want := range []string{"--download-only", "--only-upgrade", "--allow-downgrades"} {
		if !strings.Contains(apt[i], "--force-confold") || !strings.Contains(apt[i], "--no-remove") || !strings.Contains(apt[i], want) {
			t.Errorf("call %d is %q, want %s and the configuration kept", i, apt[i], want)
		}
	}
	if !strings.HasSuffix(apt[2], " "+filepath.Join(wayBackDir, name)) {
		t.Errorf("the way back is %q, want the kept file", apt[2])
	}
	if strings.Contains(apt[1], "--allow-downgrades") {
		t.Errorf("the update can go down: %q", apt[1])
	}
}

func TestHAProxySeesThatTheOldProgramStillRuns(t *testing.T) {
	orig := procDir
	procDir = t.TempDir()
	t.Cleanup(func() { procDir = orig })
	pid := "0"
	r := haproxySystemRunner{systemPackageRunner{exec: func(_ []string, _ string, _ ...string) (string, error) { return pid, nil }}, io.Discard, time.Now()}
	if err := r.runsInstalled(); err != nil {
		t.Errorf("a stopped haproxy gives %v", err)
	}
	for p, program := range map[string]string{"41": "/usr/sbin/haproxy", "42": "/usr/sbin/haproxy (deleted)"} {
		if err := errors.Join(os.Mkdir(filepath.Join(procDir, p), 0o755), os.Symlink(program, filepath.Join(procDir, p, "exe"))); err != nil {
			t.Fatal(err)
		}
	}
	for p, old := range map[string]bool{"41": false, "42": true, "43": true} {
		pid = p
		if err := r.runsInstalled(); (err != nil) != old {
			t.Errorf("process %s gives %v", p, err)
		}
	}
}

func TestAPIPathProbeChecksTheClusterCertificate(t *testing.T) {
	server := httptest.NewTLSServer(nil)
	defer server.Close()
	addr := server.Listener.Addr().String()
	ca := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})
	// The test certificate does not name "kubernetes", so another service on the port is refused.
	if err := probeAPIPath(addr, ca); err == nil || !strings.Contains(err.Error(), apiServerName) {
		t.Errorf("a server with another name gives %v", err)
	}
	if err := probeAPIPath(addr, []byte("nothing")); err == nil {
		t.Error("a CA file without a certificate was accepted")
	}
	server.Close()
	if err := probeAPIPath(addr, ca); err == nil {
		t.Error("a closed port was accepted")
	}
}
