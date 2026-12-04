package autosecurity

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/runos-official/nodeagent/uc/patchfacts"
)

var policyPaths = []string{patchfacts.PathRunOSUnattendedUpgrades, patchfacts.PathRunOSAutoUpgrades, patchfacts.PathRunOSNeedrestart}

const (
	maskCall   = "run systemctl mask apt-daily.timer apt-daily.service apt-daily-upgrade.timer apt-daily-upgrade.service unattended-upgrades.service"
	stopCall   = "run systemctl stop apt-daily.timer apt-daily-upgrade.timer"
	unmaskCall = "run systemctl unmask apt-daily.timer apt-daily.service apt-daily-upgrade.timer apt-daily-upgrade.service unattended-upgrades.service"
	enableCall = "run systemctl enable --now apt-daily.timer apt-daily-upgrade.timer"
	dumpCall   = "run apt-config dump Unattended-Upgrade APT::Periodic"
	readCall   = "run apt-config dump APT::Periodic"
)

func apply(t *testing.T, f *fakeNode, req Request) Reply {
	t.Helper()
	return f.node().Apply(context.Background(), req)
}

func wantResult(t *testing.T, r Reply, result, code string) {
	t.Helper()
	if r.Result != result {
		t.Fatalf("result = %q (reason %q), want %q", r.Result, r.Reason, result)
	}
	if code == "" {
		return
	}
	if !strings.HasPrefix(r.Reason, code+": ") {
		t.Fatalf("reason = %q, want it to start with %q", r.Reason, code+": ")
	}
}

// T1. On, from masked: exactly the three RunOS files are written; the mask
// comes before the first write; the apt-config check comes after the writes
// and before the unmask; the last call is the classifier read.
func TestOnFromMaskedWritesThreeFilesThenUnmasks(t *testing.T) {
	f := newMaskedNode(t)
	r := apply(t, f, Request{Enabled: true})
	wantResult(t, r, ResultApplied, "")
	if r.AutomaticUpdateUnitState != patchfacts.UnitStateRunOSManaged {
		t.Errorf("state = %q, want runos_managed", r.AutomaticUpdateUnitState)
	}
	if r.KernelPackagesExcluded == nil || *r.KernelPackagesExcluded {
		t.Errorf("kernelPackagesExcluded = %v, want false for a node with no GPU", r.KernelPackagesExcluded)
	}

	var written []string
	for _, c := range f.calls {
		if p, ok := strings.CutPrefix(c, "write "); ok {
			written = append(written, p)
		}
	}
	slices.Sort(written)
	want := slices.Clone(policyPaths)
	slices.Sort(want)
	if !slices.Equal(written, want) {
		t.Errorf("written = %v, want exactly %v", written, want)
	}

	mask, firstWrite, dump := f.index(maskCall), f.index("write "), f.index(dumpCall)
	lastWrite := -1
	for i, c := range f.calls {
		if strings.HasPrefix(c, "write ") {
			lastWrite = i
		}
	}
	unmask, enable := f.index(unmaskCall), f.index(enableCall)
	if f.index(stopCall) < 0 || f.index(stopCall) > mask {
		t.Errorf("the timers are not stopped before the mask: %v", f.calls)
	}
	if !(mask >= 0 && mask < firstWrite) {
		t.Errorf("the mask (%d) does not come before the first write (%d): %v", mask, firstWrite, f.calls)
	}
	if !(dump > lastWrite && dump < unmask) {
		t.Errorf("the apt-config check (%d) is not between the last write (%d) and the unmask (%d): %v", dump, lastWrite, unmask, f.calls)
	}
	if !(unmask < enable) {
		t.Errorf("the unmask (%d) does not come before the enable (%d): %v", unmask, enable, f.calls)
	}
	var lastRun string
	for _, c := range f.calls {
		if strings.HasPrefix(c, "run ") {
			lastRun = c
		}
	}
	if lastRun != readCall {
		t.Errorf("the last command is %q, want the classifier read %q", lastRun, readCall)
	}
	for _, c := range f.calls {
		if strings.HasPrefix(c, "run systemctl stop") && strings.Contains(c, ".service") {
			t.Errorf("on stopped a service: %q", c)
		}
	}
}

// T2. Off, from runos_managed: the mask comes before the first removal;
// exactly the three paths are removed; no stop call names a service.
func TestOffFromManagedMasksThenRemoves(t *testing.T) {
	f := newManagedNode(t, false, false)
	r := apply(t, f, Request{Enabled: false})
	wantResult(t, r, ResultApplied, "")
	if r.AutomaticUpdateUnitState != patchfacts.UnitStateMasked {
		t.Errorf("state = %q, want masked", r.AutomaticUpdateUnitState)
	}
	if r.KernelPackagesExcluded != nil {
		t.Errorf("kernelPackagesExcluded = %v, want null with no policy file", *r.KernelPackagesExcluded)
	}
	mask, firstRemove := f.index(maskCall), f.index("remove ")
	if !(mask >= 0 && mask < firstRemove) {
		t.Errorf("the mask (%d) does not come before the first removal (%d): %v", mask, firstRemove, f.calls)
	}
	var removed []string
	for _, c := range f.calls {
		if p, ok := strings.CutPrefix(c, "remove "); ok {
			removed = append(removed, p)
		}
	}
	slices.Sort(removed)
	want := slices.Clone(policyPaths)
	slices.Sort(want)
	if !slices.Equal(removed, want) {
		t.Errorf("removed = %v, want exactly %v", removed, want)
	}
	for _, c := range f.calls {
		if strings.HasPrefix(c, "run systemctl stop") && strings.Contains(c, ".service") {
			t.Errorf("off stopped a service: %q", c)
		}
	}
	for _, p := range []string{"/etc/apt/apt.conf.d/20auto-upgrades", "/etc/apt/apt.conf.d/50unattended-upgrades", "/etc/apt/apt.conf.d/10periodic"} {
		if string(f.files[p]) != stockAptConf[p] {
			t.Errorf("off changed the Ubuntu file %s", p)
		}
	}
}

// T3. A hand-set node is refused for on and for off, with zero writes and
// zero unit calls.
func TestHandSetNodeIsRefused(t *testing.T) {
	for _, enabled := range []bool{true, false} {
		f := newHandSetNode(t)
		r := apply(t, f, Request{Enabled: enabled})
		wantResult(t, r, ResultRefused, "")
		if r.AutomaticUpdateUnitState != patchfacts.UnitStateEnabledOutsideRunOS {
			t.Errorf("enabled=%t: state = %q, want enabled_outside_runos", enabled, r.AutomaticUpdateUnitState)
		}
		if got := f.changes(); len(got) != 0 {
			t.Errorf("enabled=%t: the refusal changed the node: %v", enabled, got)
		}
	}
}

// T4. A failure after the file write leaves the five units masked and reports
// failed with the named code.
func TestFailureAfterWriteLeavesUnitsMasked(t *testing.T) {
	cases := []struct {
		name  string
		setup func(f *fakeNode)
		code  string
	}{{
		name: "a later apt file of the node owner adds an origin",
		setup: func(f *fakeNode) {
			f.files["/etc/apt/apt.conf.d/60owner"] = []byte("Unattended-Upgrade::Allowed-Origins {\n\t\"${distro_id}:${distro_codename}-updates\";\n};\n")
		},
		code: ReasonEffectiveConfigMismatch,
	}, {
		name:  "the effective configuration cannot be read",
		setup: func(f *fakeNode) { f.fail["apt-config dump Unattended-Upgrade"] = errors.New("exit status 100") },
		code:  ReasonEffectiveConfigMismatch,
	}, {
		name:  "the unmask fails",
		setup: func(f *fakeNode) { f.fail["systemctl unmask"] = errors.New("exit status 1") },
		code:  ReasonUnitChangeFailed,
	}, {
		name:  "the timer enable fails",
		setup: func(f *fakeNode) { f.fail["systemctl enable"] = errors.New("exit status 1") },
		code:  ReasonUnitChangeFailed,
	}, {
		name:  "the read-back differs",
		setup: func(f *fakeNode) { f.unitStateAfterEnable = "disabled" },
		code:  ReasonReadbackMismatch,
	}, {
		name:  "a file write fails",
		setup: func(f *fakeNode) { f.failWrite[patchfacts.PathRunOSNeedrestart] = errors.New("read-only file system") },
		code:  ReasonWriteFailed,
	}}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newMaskedNode(t)
			tc.setup(f)
			r := apply(t, f, Request{Enabled: true})
			wantResult(t, r, ResultFailed, tc.code)
			if !f.unitsMasked() {
				t.Errorf("the units are not all masked after the failure: %+v", f.units)
			}
			if r.AutomaticUpdateUnitState != patchfacts.UnitStateMasked {
				t.Errorf("state = %q, want masked", r.AutomaticUpdateUnitState)
			}
		})
	}
}

// T4, from a managed node: a failed rewrite also ends masked.
func TestFailedRewriteOfManagedNodeEndsMasked(t *testing.T) {
	f := newManagedNode(t, false, false)
	f.fail["systemctl unmask"] = errors.New("exit status 1")
	r := apply(t, f, Request{Enabled: true})
	wantResult(t, r, ResultFailed, ReasonUnitChangeFailed)
	if !f.unitsMasked() {
		t.Errorf("the units are not all masked: %+v", f.units)
	}
}

// No change while an automatic install runs, in either direction. A masked
// unit loads as /dev/null, so systemd gives a running oneshot install the
// default 90 second start timeout and kills it (measured on a lab node:
// TimeoutStartUSec=infinity unmasked, 1min 30s masked, and a run masked
// 2 seconds after its start got SIGTERM at 91 seconds, during dpkg).
// Removing the needrestart drop-in during a run would also let the rest of
// the run restart the RunOS services.
func TestNoChangeWhileAnInstallRuns(t *testing.T) {
	for _, active := range []string{"active", "activating"} {
		for _, enabled := range []bool{true, false} {
			f := newManagedNode(t, false, false)
			f.units["apt-daily-upgrade.service"].active = active
			r := apply(t, f, Request{Enabled: enabled})
			wantResult(t, r, ResultFailed, ReasonInstallRunning)
			if got := f.changes(); len(got) != 0 {
				t.Errorf("%s enabled=%t: the node changed during a run: %v", active, enabled, got)
			}
			if r.AutomaticUpdateUnitState != patchfacts.UnitStateRunOSManaged {
				t.Errorf("%s enabled=%t: state = %q, want runos_managed", active, enabled, r.AutomaticUpdateUnitState)
			}
		}
	}
	// After the run, off goes through.
	f := newManagedNode(t, false, false)
	f.units["apt-daily-upgrade.service"].active = "inactive"
	wantResult(t, apply(t, f, Request{Enabled: false}), ResultApplied, "")
}

// A run that starts between the check and the mask is never left masked: the
// agent unmasks the unit at once, so the run keeps its unbounded timeout.
func TestMaskNeverLeavesARunningInstallMasked(t *testing.T) {
	for _, enabled := range []bool{true, false} {
		f := newManagedNode(t, false, false)
		f.after = map[string]func(){stopCall: func() { f.units["apt-daily-upgrade.service"].active = "active" }}
		r := apply(t, f, Request{Enabled: enabled})
		wantResult(t, r, ResultFailed, ReasonInstallRunning)
		u := f.units["apt-daily-upgrade.service"]
		if u.load == "masked" {
			t.Errorf("enabled=%t: the running install is left masked: %+v", enabled, u)
		}
		if u.active != "active" {
			t.Errorf("enabled=%t: the running install was stopped: %+v", enabled, u)
		}
		if f.index("write ") >= 0 || f.index("remove ") >= 0 {
			t.Errorf("enabled=%t: a file changed: %v", enabled, f.calls)
		}
	}
}

// The re-mask after a failure skips a running install too.
func TestRemaskSkipsARunningInstall(t *testing.T) {
	f := newMaskedNode(t)
	f.unitStateAfterEnable = "disabled"
	// The timer enable starts a missed run at once (Persistent=true).
	f.after = map[string]func(){enableCall: func() { f.units["apt-daily-upgrade.service"].active = "active" }}
	r := apply(t, f, Request{Enabled: true})
	wantResult(t, r, ResultFailed, ReasonReadbackMismatch)
	if !strings.Contains(r.Reason, "apt-daily-upgrade.service") {
		t.Errorf("reason %q does not say that the running install stays unmasked", r.Reason)
	}
	if f.units["apt-daily-upgrade.service"].load == "masked" {
		t.Error("the re-mask masked a running install")
	}
	for _, name := range []string{"apt-daily.timer", "apt-daily.service", "apt-daily-upgrade.timer", "unattended-upgrades.service"} {
		if f.units[name].load != "masked" {
			t.Errorf("%s is not masked after the failure", name)
		}
	}
}

// A mask failure on off removes nothing.
func TestOffMaskFailureRemovesNothing(t *testing.T) {
	f := newManagedNode(t, false, false)
	f.fail["systemctl mask"] = errors.New("exit status 1")
	r := apply(t, f, Request{Enabled: false})
	wantResult(t, r, ResultFailed, ReasonMaskFailed)
	if f.index("remove ") >= 0 {
		t.Errorf("off removed a file after a failed mask: %v", f.calls)
	}
}

// T5. The gate table: one row per cell. An unmarked file is never replaced or
// removed.
func TestGateTable(t *testing.T) {
	valid := func(p string) patchfacts.PolicyFileStatus {
		return patchfacts.PolicyFileStatus{Path: p, Kind: patchfacts.PolicyFileValid}
	}
	absent := func(p string) patchfacts.PolicyFileStatus {
		return patchfacts.PolicyFileStatus{Path: p, Kind: patchfacts.PolicyFileAbsent}
	}
	allAbsent := []patchfacts.PolicyFileStatus{absent(policyPaths[0]), absent(policyPaths[1]), absent(policyPaths[2])}
	allValid := []patchfacts.PolicyFileStatus{valid(policyPaths[0]), valid(policyPaths[1]), valid(policyPaths[2])}
	unmarked := []patchfacts.PolicyFileStatus{{Path: policyPaths[0], Kind: patchfacts.PolicyFileUnmarked, Detail: "no ownership line"}, absent(policyPaths[1]), absent(policyPaths[2])}
	unreadable := []patchfacts.PolicyFileStatus{{Path: policyPaths[0], Kind: patchfacts.PolicyFileUnreadable, Detail: "permission denied"}, absent(policyPaths[1]), absent(policyPaths[2])}
	modified := []patchfacts.PolicyFileStatus{{Path: policyPaths[0], Kind: patchfacts.PolicyFileModified}, valid(policyPaths[1]), valid(policyPaths[2])}

	rows := []struct {
		name   string
		r      patchfacts.AutomaticUpdates
		result string
		code   string
	}{
		{"enabled outside RunOS", patchfacts.AutomaticUpdates{State: patchfacts.UnitStateEnabledOutsideRunOS, UnitsRead: true, Files: allAbsent}, ResultRefused, ""},
		{"unknown, an unmarked file", patchfacts.AutomaticUpdates{State: patchfacts.UnitStateUnknown, UnitsRead: true, Files: unmarked}, ResultFailed, ReasonUnmarkedFile},
		{"masked, an unmarked file", patchfacts.AutomaticUpdates{State: patchfacts.UnitStateMasked, UnitsRead: true, Files: unmarked}, ResultFailed, ReasonUnmarkedFile},
		{"unknown, no RunOS file", patchfacts.AutomaticUpdates{State: patchfacts.UnitStateUnknown, Reason: "units_install_nothing: x", UnitsRead: true, Files: allAbsent}, ResultFailed, ReasonStateUnknown},
		{"unknown, the unit read failed", patchfacts.AutomaticUpdates{State: patchfacts.UnitStateUnknown, Reason: "systemctl show failed", UnitsRead: false, Files: allAbsent}, ResultFailed, ReasonStateUnreadable},
		{"unknown, a file read failed", patchfacts.AutomaticUpdates{State: patchfacts.UnitStateUnknown, UnitsRead: true, Files: unreadable}, ResultFailed, ReasonStateUnreadable},
		{"masked", patchfacts.AutomaticUpdates{State: patchfacts.UnitStateMasked, UnitsRead: true, Files: allAbsent}, "", ""},
		{"runos_managed", patchfacts.AutomaticUpdates{State: patchfacts.UnitStateRunOSManaged, UnitsRead: true, Files: allValid}, "", ""},
		{"unknown with RunOS files", patchfacts.AutomaticUpdates{State: patchfacts.UnitStateUnknown, UnitsRead: true, Files: modified}, "", ""},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			result, reason := gate(row.r)
			if result != row.result {
				t.Fatalf("result = %q (%q), want %q", result, reason, row.result)
			}
			if row.code != "" && !strings.HasPrefix(reason, row.code+": ") {
				t.Errorf("reason = %q, want code %q", reason, row.code)
			}
			if row.result == "" && reason != "" {
				t.Errorf("a passing gate gave reason %q", reason)
			}
		})
	}
}

// T5 on the node: an unmarked file at a RunOS path is never replaced (on) or
// removed (off), whatever the units say.
func TestUnmarkedFileIsNeverTouched(t *testing.T) {
	for _, enabled := range []bool{true, false} {
		f := newMaskedNode(t)
		f.files[patchfacts.PathRunOSNeedrestart] = []byte("# the node owner wrote this\n")
		r := apply(t, f, Request{Enabled: enabled})
		wantResult(t, r, ResultFailed, ReasonUnmarkedFile)
		if got := f.changes(); len(got) != 0 {
			t.Errorf("enabled=%t: the node changed: %v", enabled, got)
		}
		if string(f.files[patchfacts.PathRunOSNeedrestart]) != "# the node owner wrote this\n" {
			t.Errorf("enabled=%t: the unmarked file changed", enabled)
		}
	}
}

// Other refusals before any write.
func TestRefusalsBeforeAnyWrite(t *testing.T) {
	t.Run("unattended-upgrades is not installed", func(t *testing.T) {
		f := newMaskedNode(t)
		f.noUU = true
		r := apply(t, f, Request{Enabled: true})
		wantResult(t, r, ResultFailed, ReasonNotInstalled)
		if got := f.changes(); len(got) != 0 {
			t.Errorf("the node changed: %v", got)
		}
	})
	t.Run("busy", func(t *testing.T) {
		f := newMaskedNode(t)
		f.busy = true
		r := apply(t, f, Request{Enabled: true})
		wantResult(t, r, ResultFailed, ReasonBusy)
		if got := f.changes(); len(got) != 0 {
			t.Errorf("the node changed: %v", got)
		}
		if r.AutomaticUpdateUnitState != patchfacts.UnitStateMasked {
			t.Errorf("state = %q, want the fresh read masked", r.AutomaticUpdateUnitState)
		}
	})
	t.Run("a symbolic link at a RunOS path", func(t *testing.T) {
		f := newMaskedNode(t)
		f.symlinks[patchfacts.PathRunOSAutoUpgrades] = true
		r := apply(t, f, Request{Enabled: true})
		wantResult(t, r, ResultFailed, ReasonWriteFailed)
		if !f.unitsMasked() {
			t.Errorf("the units are not masked")
		}
		if f.index("write "+patchfacts.PathRunOSAutoUpgrades) >= 0 {
			t.Errorf("the writer replaced a symbolic link")
		}
	})
}

// On is idempotent: a second on and a second off give the same state.
func TestOnAndOffAreRepeatable(t *testing.T) {
	f := newMaskedNode(t)
	for i := 0; i < 2; i++ {
		wantResult(t, apply(t, f, Request{Enabled: true}), ResultApplied, "")
	}
	for i := 0; i < 2; i++ {
		r := apply(t, f, Request{Enabled: false})
		wantResult(t, r, ResultApplied, "")
		if r.AutomaticUpdateUnitState != patchfacts.UnitStateMasked {
			t.Errorf("state = %q, want masked", r.AutomaticUpdateUnitState)
		}
	}
	for _, p := range policyPaths {
		if _, ok := f.files[p]; ok {
			t.Errorf("%s still exists after off", p)
		}
	}
}

// The exclusion follows the GPU probe and the force flag.
func TestOnKernelExclusionFollowsProbeAndForce(t *testing.T) {
	for _, tc := range []struct {
		gpu   string
		force bool
		want  bool
	}{
		{patchfacts.GPUAbsent, false, false},
		{patchfacts.GPUPresent, false, true},
		{patchfacts.GPUUnknown, false, true},
		{patchfacts.GPUAbsent, true, true},
	} {
		f := newMaskedNode(t)
		f.gpu = tc.gpu
		r := apply(t, f, Request{Enabled: true, ForceKernelExclusion: tc.force})
		wantResult(t, r, ResultApplied, "")
		if r.KernelPackagesExcluded == nil || *r.KernelPackagesExcluded != tc.want {
			t.Errorf("gpu=%s force=%t: kernelPackagesExcluded = %v, want %t", tc.gpu, tc.force, r.KernelPackagesExcluded, tc.want)
		}
		if got := storedForce(f.files[patchfacts.PathRunOSUnattendedUpgrades]); got != tc.force {
			t.Errorf("gpu=%s force=%t: the stored forced value is %t", tc.gpu, tc.force, got)
		}
	}
}

// T11. The payload: a valid payload gives a K2 reply for each result; an
// absent or non-boolean enabled gives invalid_payload; a payload that is not
// JSON gives an error.
func TestApplyPayload(t *testing.T) {
	ctx := context.Background()
	t.Run("applied", func(t *testing.T) {
		f := newMaskedNode(t)
		r, err := f.node().ApplyPayload(ctx, []byte(`{"enabled":true}`))
		if err != nil {
			t.Fatal(err)
		}
		wantResult(t, r, ResultApplied, "")
	})
	t.Run("refused", func(t *testing.T) {
		f := newHandSetNode(t)
		r, err := f.node().ApplyPayload(ctx, []byte(`{"enabled":false,"forceKernelExclusion":true}`))
		if err != nil {
			t.Fatal(err)
		}
		wantResult(t, r, ResultRefused, "")
	})
	t.Run("failed", func(t *testing.T) {
		f := newMaskedNode(t)
		f.noUU = true
		r, err := f.node().ApplyPayload(ctx, []byte(`{"enabled":true}`))
		if err != nil {
			t.Fatal(err)
		}
		wantResult(t, r, ResultFailed, ReasonNotInstalled)
	})
	for _, payload := range []string{`{}`, `{"enabled":"true"}`, `{"enabled":null}`, `{"enabled":true,"forceKernelExclusion":1}`, `[]`} {
		t.Run("invalid "+payload, func(t *testing.T) {
			f := newMaskedNode(t)
			r, err := f.node().ApplyPayload(ctx, []byte(payload))
			if err != nil {
				t.Fatalf("an invalid payload gave an error %v, want a K2 reply", err)
			}
			wantResult(t, r, ResultFailed, ReasonInvalidPayload)
			if r.AutomaticUpdateUnitState != patchfacts.UnitStateMasked {
				t.Errorf("state = %q, want masked", r.AutomaticUpdateUnitState)
			}
			if got := f.changes(); len(got) != 0 {
				t.Errorf("the node changed: %v", got)
			}
		})
	}
	t.Run("not JSON", func(t *testing.T) {
		f := newMaskedNode(t)
		if _, err := f.node().ApplyPayload(ctx, []byte(`enabled=true`)); err == nil {
			t.Fatal("a payload that is not JSON gave no error")
		}
	})
}

// T12. A second apply waits for the lock, and gives busy after the bound.
func TestFileLockWaitsThenBusy(t *testing.T) {
	path := filepath.Join(t.TempDir(), "auto-security.lock")
	lock := NewFileLock(path, 300*time.Millisecond)
	unlock, err := lock(context.Background())
	if err != nil {
		t.Fatalf("first lock: %v", err)
	}
	start := time.Now()
	if _, err := lock(context.Background()); !errors.Is(err, ErrBusy) {
		t.Fatalf("second lock: err = %v, want ErrBusy", err)
	}
	if waited := time.Since(start); waited < 250*time.Millisecond {
		t.Errorf("the second lock gave busy after %s, want it to wait for the bound", waited)
	}

	released := make(chan struct{})
	go func() {
		time.Sleep(100 * time.Millisecond)
		unlock()
		close(released)
	}()
	unlock2, err := lock(context.Background())
	if err != nil {
		t.Fatalf("a lock after the release: %v", err)
	}
	<-released
	unlock2()
}

// T13. The agent start check.
func TestStartCheck(t *testing.T) {
	ctx := context.Background()
	t.Run("managed, the probe changed, rewrites", func(t *testing.T) {
		f := newManagedNode(t, false, false)
		f.gpu = patchfacts.GPUPresent
		changed, r := f.node().StartCheck(ctx)
		if !changed {
			t.Fatal("the start check did not rewrite the policy")
		}
		wantResult(t, r, ResultApplied, "")
		if r.KernelPackagesExcluded == nil || !*r.KernelPackagesExcluded {
			t.Errorf("kernelPackagesExcluded = %v, want true", r.KernelPackagesExcluded)
		}
	})
	t.Run("managed, the same result, writes nothing", func(t *testing.T) {
		f := newManagedNode(t, true, false)
		f.gpu = patchfacts.GPUUnknown
		changed, _ := f.node().StartCheck(ctx)
		if changed || len(f.changes()) != 0 {
			t.Errorf("changed=%t, changes %v, want none", changed, f.changes())
		}
	})
	t.Run("a stored forced value survives the rewrite", func(t *testing.T) {
		// A node where the stored value says forced, and the declaration
		// says not excluded: the exclusion must change, and the rewrite
		// keeps the forced value although the probe reads absent.
		f := newManagedNode(t, false, false)
		f.gpu = patchfacts.GPUAbsent
		f.files[patchfacts.PathRunOSUnattendedUpgrades] = mustRenderOne(t, false, true)
		changed, r := f.node().StartCheck(ctx)
		if !changed {
			t.Fatal("the start check did not rewrite the policy")
		}
		wantResult(t, r, ResultApplied, "")
		if !storedForce(f.files[patchfacts.PathRunOSUnattendedUpgrades]) {
			t.Error("the stored forced value was lost")
		}
		if r.KernelPackagesExcluded == nil || !*r.KernelPackagesExcluded {
			t.Errorf("kernelPackagesExcluded = %v, want true", r.KernelPackagesExcluded)
		}
	})
	for name, f := range map[string]*fakeNode{"masked": newMaskedNode(t), "hand-set": newHandSetNode(t)} {
		t.Run(name+" writes nothing", func(t *testing.T) {
			f.gpu = patchfacts.GPUPresent
			changed, _ := f.node().StartCheck(ctx)
			if changed || len(f.changes()) != 0 {
				t.Errorf("changed=%t, changes %v, want none", changed, f.changes())
			}
		})
	}
}

// mustRenderOne renders the apt policy file with any declaration pair and a
// valid ownership line. Render never produces excluded=false with
// forced=true, because forced implies excluded. The start check must still
// repair such a file.
func mustRenderOne(t *testing.T, excluded, forced bool) []byte {
	t.Helper()
	body := []byte(renderUnattendedBody(excluded, forced))
	line, err := patchfacts.OwnershipLine(patchfacts.PathRunOSUnattendedUpgrades, patchfacts.PolicyFormat, body)
	if err != nil {
		t.Fatal(err)
	}
	return append([]byte(line+"\n"), body...)
}

// Status reads and changes nothing.
func TestStatusChangesNothing(t *testing.T) {
	f := newManagedNode(t, true, true)
	f.gpu = patchfacts.GPUAbsent
	s := f.node().Status()
	if len(f.changes()) != 0 {
		t.Errorf("status changed the node: %v", f.changes())
	}
	if s.AutomaticUpdateUnitState != patchfacts.UnitStateRunOSManaged || s.GPUPresence != patchfacts.GPUAbsent || s.AutoUpdateCapability != patchfacts.AutoUpdateCapability {
		t.Errorf("status = %+v", s)
	}
	if s.KernelExclusionForced == nil || !*s.KernelExclusionForced || s.KernelPackagesExcluded == nil || !*s.KernelPackagesExcluded {
		t.Errorf("status = %+v, want excluded and forced", s)
	}
	if s.AutoUpdatePolicyVersion == nil || *s.AutoUpdatePolicyVersion != patchfacts.PolicyFormat {
		t.Errorf("policy version = %v", s.AutoUpdatePolicyVersion)
	}
}

const (
	unmaskUpgradeCall = "run systemctl unmask apt-daily-upgrade.service"
	activeStateQuery  = "systemctl show --property=ActiveState"
)

// afterNth runs hook after the nth call (1-based) whose text is call.
func (f *fakeNode) afterNth(call string, nth int, hook func()) {
	if f.after == nil {
		f.after = map[string]func(){}
	}
	count := 0
	f.after[call] = func() {
		count++
		if count == nth {
			hook()
		}
	}
}

// noFileChange fails when a RunOS file was written or removed.
func noFileChange(t *testing.T, f *fakeNode, what string) {
	t.Helper()
	if f.index("write ") >= 0 || f.index("remove ") >= 0 {
		t.Errorf("%s: a file changed: %v", what, f.calls)
	}
}

// runningNotMasked fails when the upgrade service runs and is masked.
func runningNotMasked(t *testing.T, f *fakeNode, what string) {
	t.Helper()
	u := f.units["apt-daily-upgrade.service"]
	if u.load == "masked" && u.active != "inactive" {
		t.Errorf("%s: the running install is left masked: %+v", what, u)
	}
}

// Findings 2170 and 2178: a run that starts after the pre-mask check, while
// the mask runs, is unmasked at once, and on and off change no file.
func TestRunStartingDuringTheMaskIsUnmasked(t *testing.T) {
	for _, enabled := range []bool{true, false} {
		f := newManagedNode(t, false, false)
		f.afterNth(maskCall, 1, func() { f.units["apt-daily-upgrade.service"].active = "active" })
		r := apply(t, f, Request{Enabled: enabled})
		wantResult(t, r, ResultFailed, ReasonInstallRunning)
		if f.index(unmaskUpgradeCall) < 0 {
			t.Errorf("enabled=%t: the running install was not unmasked: %v", enabled, f.calls)
		}
		runningNotMasked(t, f, fmt.Sprintf("enabled=%t", enabled))
		noFileChange(t, f, fmt.Sprintf("enabled=%t", enabled))
	}
}

// Findings 2170 and 2178: when the post-mask activity read fails, nothing is
// known about a run, so on and off change no file, and the upgrade service
// is unmasked in case a run started.
func TestPostMaskReadErrorChangesNoFile(t *testing.T) {
	for _, enabled := range []bool{true, false} {
		f := newManagedNode(t, false, false)
		f.afterNth(maskCall, 1, func() {
			f.units["apt-daily-upgrade.service"].active = "active"
			f.fail[activeStateQuery] = errors.New("Failed to connect to bus")
		})
		r := apply(t, f, Request{Enabled: enabled})
		wantResult(t, r, ResultFailed, ReasonStateUnreadable)
		if f.index(unmaskUpgradeCall) < 0 {
			t.Errorf("enabled=%t: the upgrade service was not unmasked: %v", enabled, f.calls)
		}
		runningNotMasked(t, f, fmt.Sprintf("enabled=%t", enabled))
		noFileChange(t, f, fmt.Sprintf("enabled=%t", enabled))
	}
}

// Finding 2170: a request whose context ends during the mask still checks for
// a run and unmasks it, on a context of its own.
func TestCancelledRequestStillUnmasksARun(t *testing.T) {
	for _, enabled := range []bool{true, false} {
		f := newManagedNode(t, false, false)
		ctx, cancel := context.WithCancel(context.Background())
		f.afterNth(maskCall, 1, func() {
			cancel()
			f.units["apt-daily-upgrade.service"].active = "active"
		})
		r := f.node().Apply(ctx, Request{Enabled: enabled})
		cancel()
		wantResult(t, r, ResultFailed, ReasonInstallRunning)
		if f.index(unmaskUpgradeCall) < 0 {
			t.Errorf("enabled=%t: the running install was not unmasked after the cancel: %v", enabled, f.calls)
		}
		runningNotMasked(t, f, fmt.Sprintf("enabled=%t", enabled))
		noFileChange(t, f, fmt.Sprintf("enabled=%t", enabled))
	}
}

// Finding 2170: the rollback after a failure follows the same rules, for a
// run that starts during the re-mask and for a failed read after it.
func TestRollbackNeverLeavesARunMasked(t *testing.T) {
	t.Run("a run starts during the re-mask", func(t *testing.T) {
		f := newMaskedNode(t)
		f.fail["apt-config dump Unattended-Upgrade"] = errors.New("exit status 100")
		f.afterNth(maskCall, 2, func() { f.units["apt-daily-upgrade.service"].active = "active" })
		r := apply(t, f, Request{Enabled: true})
		wantResult(t, r, ResultFailed, ReasonEffectiveConfigMismatch)
		if !strings.Contains(r.Reason, "apt-daily-upgrade.service") {
			t.Errorf("reason %q does not say that the install stays unmasked", r.Reason)
		}
		runningNotMasked(t, f, "rollback")
	})
	t.Run("the read after the re-mask fails", func(t *testing.T) {
		f := newMaskedNode(t)
		f.fail["apt-config dump Unattended-Upgrade"] = errors.New("exit status 100")
		f.afterNth(maskCall, 2, func() {
			f.units["apt-daily-upgrade.service"].active = "active"
			f.fail[activeStateQuery] = errors.New("Failed to connect to bus")
		})
		r := apply(t, f, Request{Enabled: true})
		wantResult(t, r, ResultFailed, ReasonEffectiveConfigMismatch)
		runningNotMasked(t, f, "rollback")
		if f.index(unmaskUpgradeCall) < 0 {
			t.Errorf("the upgrade service was not unmasked: %v", f.calls)
		}
	})
}

// Finding 2172: a start check that meets a running install changes nothing
// and says the caller should try again; after the run it rewrites the policy.
func TestStartCheckDeferredByARunningInstall(t *testing.T) {
	f := newManagedNode(t, false, false)
	f.gpu = patchfacts.GPUPresent
	f.units["apt-daily-upgrade.service"].active = "activating"
	changed, r := f.node().StartCheck(context.Background())
	if changed {
		t.Error("the start check reported a change during a run")
	}
	if !r.Retryable() {
		t.Errorf("reply %+v is not retryable", r)
	}
	if got := f.changes(); len(got) != 0 {
		t.Errorf("the node changed during the run: %v", got)
	}

	f.units["apt-daily-upgrade.service"].active = "inactive"
	changed, r = f.node().StartCheck(context.Background())
	if !changed {
		t.Fatal("the start check did not rewrite after the run")
	}
	wantResult(t, r, ResultApplied, "")
	if r.KernelPackagesExcluded == nil || !*r.KernelPackagesExcluded {
		t.Errorf("kernelPackagesExcluded = %v, want true", r.KernelPackagesExcluded)
	}
	if d, _ := patchfacts.ParseKernelExclusionDeclaration(strings.Split(string(f.files[patchfacts.PathRunOSUnattendedUpgrades]), "\n")[1]); !d {
		t.Error("the declaration on the node still says not excluded")
	}
}

// Retryable is true only for a failure that changed nothing and can pass
// later.
func TestReplyRetryable(t *testing.T) {
	for reply, want := range map[Reply]bool{
		{Result: ResultFailed, Reason: ReasonInstallRunning + ": x"}:   true,
		{Result: ResultFailed, Reason: ReasonBusy + ": x"}:             true,
		{Result: ResultFailed, Reason: ReasonReadbackMismatch + ": x"}: false,
		{Result: ResultApplied}:                                        false,
		{Result: ResultRefused}:                                        false,
	} {
		if got := reply.Retryable(); got != want {
			t.Errorf("%+v: Retryable = %t, want %t", reply, got, want)
		}
	}
}

// The same fail-open kind as findings 2170 and 2178: a target path whose type
// cannot be read is not written, and the units end masked.
func TestUnreadableTargetIsNotWritten(t *testing.T) {
	f := newMaskedNode(t)
	f.lstatErr = map[string]error{patchfacts.PathRunOSNeedrestart: errors.New("permission denied")}
	r := apply(t, f, Request{Enabled: true})
	wantResult(t, r, ResultFailed, ReasonWriteFailed)
	noFileChange(t, f, "unreadable target")
	if !f.unitsMasked() {
		t.Error("the units are not masked")
	}
}

// unitSnapshot is the state of the five units, for a before and after
// comparison.
func unitSnapshot(f *fakeNode) map[string]fakeUnit {
	out := map[string]fakeUnit{}
	for name, u := range f.units {
		out[name] = *u
	}
	return out
}

// sameUnitsBut fails when a unit other than skip differs from before.
func sameUnitsBut(t *testing.T, f *fakeNode, before map[string]fakeUnit, skip, what string) {
	t.Helper()
	for name, b := range before {
		if name == skip {
			continue
		}
		if got := *f.units[name]; got != b {
			t.Errorf("%s: %s is %+v after the abort, want %+v as before", what, name, got, b)
		}
	}
}

func TestFirstMaskAbortRestoresUnits(t *testing.T) {
	starts := []struct {
		name string
		node func(*testing.T) *fakeNode
	}{
		{"fresh masked node", newMaskedNode},
		{"managed node", func(t *testing.T) *fakeNode { return newManagedNode(t, false, false) }},
		{"masked node with policy files", func(t *testing.T) *fakeNode {
			f := newManagedNode(t, false, false)
			for _, u := range f.units {
				u.load, u.file, u.active = "masked", "masked", "inactive"
			}
			return f
		}},
	}
	const incompleteMask = "apt-daily.timer"
	fault := errors.New("injected systemctl failure")
	aborts := []struct {
		name   string
		reason string
		inject func(*fakeNode, *Node)
	}{
		{"snapshot read fails", ReasonStateUnreadable, func(f *fakeNode, _ *Node) {
			f.fail["systemctl show --property=Id,LoadState,ActiveState"] = fault
		}},
		{"timer stop partly fails", ReasonUnitChangeFailed, func(f *fakeNode, n *Node) {
			n.Run = func(ctx context.Context, name string, args ...string) (string, error) {
				if name == "systemctl" && slices.Equal(args, append([]string{"stop"}, timers...)) {
					f.units[timers[0]].active = "inactive"
					return "", fault
				}
				return f.run(ctx, name, args...)
			}
		}},
		{"activity read fails after timer stop", ReasonStateUnreadable, func(f *fakeNode, _ *Node) {
			f.afterNth(stopCall, 1, func() { f.fail[activeStateQuery] = fault })
		}},
		{"mask partly fails", ReasonUnitChangeFailed, func(f *fakeNode, n *Node) {
			n.Run = func(ctx context.Context, name string, args ...string) (string, error) {
				if name == "systemctl" && slices.Equal(args, append([]string{"mask"}, units...)) {
					if _, err := f.run(ctx, name, "mask", incompleteMask); err != nil {
						return "", err
					}
					return "", fault
				}
				return f.run(ctx, name, args...)
			}
		}},
		{"activity read fails after mask", ReasonStateUnreadable, func(f *fakeNode, _ *Node) {
			f.afterNth(maskCall, 1, func() { f.fail[activeStateQuery] = fault })
		}},
		{"install starts during mask", ReasonInstallRunning, func(f *fakeNode, _ *Node) {
			f.afterNth(maskCall, 1, func() { f.units[upgradeService].active = "active" })
		}},
	}
	for _, direction := range []struct {
		name    string
		enabled bool
		state   string
	}{
		{"on", true, patchfacts.UnitStateRunOSManaged},
		{"off", false, patchfacts.UnitStateMasked},
	} {
		for _, start := range starts {
			t.Run(direction.name+"/"+start.name, func(t *testing.T) {
				req := Request{Enabled: direction.enabled}
				assertApplied := func(t *testing.T, f *fakeNode) {
					t.Helper()
					r := apply(t, f, req)
					wantResult(t, r, ResultApplied, "")
					if r.AutomaticUpdateUnitState != direction.state {
						t.Errorf("read-back state = %q, want %q", r.AutomaticUpdateUnitState, direction.state)
					}
					for _, timer := range timers {
						u := f.units[timer]
						if req.Enabled && (u.load != "loaded" || u.file != "enabled" || u.active != "active") {
							t.Errorf("%s = %+v, want enabled and active", timer, u)
						}
					}
				}
				t.Run("no abort", func(t *testing.T) { assertApplied(t, start.node(t)) })
				for _, abort := range aborts {
					t.Run(abort.name, func(t *testing.T) {
						f := start.node(t)
						before := unitSnapshot(f)
						installStarted := abort.reason == ReasonInstallRunning
						if installStarted && before[upgradeService].load == "masked" {
							t.Skip("the upgrade service starts masked, so systemd cannot start it")
						}
						n := f.node()
						abort.inject(f, n)
						reason := abort.reason
						if !req.Enabled && reason == ReasonUnitChangeFailed {
							reason = ReasonMaskFailed
						}
						wantResult(t, n.Apply(context.Background(), req), ResultFailed, reason)
						skip := ""
						if installStarted {
							skip = upgradeService
							if u := f.units[upgradeService]; u.load != "loaded" || u.file != before[upgradeService].file || u.active != "active" {
								t.Errorf("install unit = %+v, want unmasked and running", u)
							}
							f.units[upgradeService].active = "inactive"
						}
						sameUnitsBut(t, f, before, skip, "after the abort")
						noFileChange(t, f, "after the abort")
						clear(f.fail)
						assertApplied(t, f)
					})
				}
			})
		}
	}
}

func TestFirstMaskAbortKeepsRuntimeMask(t *testing.T) {
	for _, enabled := range []bool{true, false} {
		t.Run(fmt.Sprintf("enabled=%t", enabled), func(t *testing.T) {
			f := newManagedNode(t, false, false)
			u := f.units["apt-daily.service"]
			u.load, u.file, u.runtimeMask = "masked", "masked-runtime", true
			before := unitSnapshot(f)
			f.afterNth(maskCall, 1, func() { f.units[upgradeService].active = "active" })
			wantResult(t, apply(t, f, Request{Enabled: enabled}), ResultFailed, ReasonInstallRunning)
			sameUnitsBut(t, f, before, upgradeService, "after the abort")
			runningNotMasked(t, f, "after the abort")
			noFileChange(t, f, "after the abort")
		})
	}
}

// The mask windows in which an install can start inside an apply: after the
// timer stop and before the pre-mask check, and during the mask itself.
var maskWindows = []struct {
	name string
	call string
}{
	{"after the timer stop", stopCall},
	{"during the mask", maskCall},
}

// Findings 2188 and 2190 (repeat of 2172). RULE: a retryable reply
// (install_running, busy) leaves the node as the attempt found it. An apply
// that aborts with install_running after it stopped the timers or masked
// units restores them first.
func TestRetryableAbortRestoresTheUnits(t *testing.T) {
	for _, w := range maskWindows {
		for _, enabled := range []bool{true, false} {
			what := fmt.Sprintf("%s, enabled=%t", w.name, enabled)
			f := newManagedNode(t, false, false)
			before := unitSnapshot(f)
			f.afterNth(w.call, 1, func() { f.units["apt-daily-upgrade.service"].active = "active" })
			r := apply(t, f, Request{Enabled: enabled})
			wantResult(t, r, ResultFailed, ReasonInstallRunning)
			if !r.Retryable() {
				t.Errorf("%s: reply %+v is not retryable", what, r)
			}
			if r.AutomaticUpdateUnitState != patchfacts.UnitStateRunOSManaged {
				t.Errorf("%s: state = %q (%s), want runos_managed as before", what, r.AutomaticUpdateUnitState, r.Reason)
			}
			sameUnitsBut(t, f, before, "apt-daily-upgrade.service", what)
			if u := f.units["apt-daily-upgrade.service"]; u.load == "masked" || u.active != "active" {
				t.Errorf("%s: the install is %+v, want it unmasked and running", what, u)
			}
			noFileChange(t, f, what)
		}
	}
}

// A restore that fails is not retryable: the node changed, so the caller
// must report it.
func TestFailedRestoreIsNotRetryable(t *testing.T) {
	f := newManagedNode(t, false, false)
	f.afterNth(maskCall, 1, func() {
		f.units["apt-daily-upgrade.service"].active = "active"
		f.fail["systemctl start"] = errors.New("exit status 1")
	})
	r := apply(t, f, Request{Enabled: true})
	if r.Retryable() {
		t.Errorf("reply %+v is retryable after a failed restore", r)
	}
	wantResult(t, r, ResultFailed, ReasonUnitChangeFailed)
	runningNotMasked(t, f, "failed restore")
	noFileChange(t, f, "failed restore")
}

// Findings 2188 and 2190: the agent start check through an install that
// starts in either mask window. The first attempt changes nothing; after the
// install the second attempt rewrites the policy once, with both timers
// enabled and the exclusion on.
func TestStartCheckSurvivesAnInstallInEitherMaskWindow(t *testing.T) {
	for _, w := range maskWindows {
		t.Run(w.name, func(t *testing.T) {
			f := newManagedNode(t, false, false)
			f.gpu = patchfacts.GPUPresent
			f.afterNth(w.call, 1, func() { f.units["apt-daily-upgrade.service"].active = "active" })
			rewrites := 0

			changed, r := f.node().StartCheck(context.Background())
			if changed {
				rewrites++
			}
			if changed || !r.Retryable() {
				t.Fatalf("attempt 1: changed=%t reply %+v, want no change and a retryable reply", changed, r)
			}
			if st := f.node().read(); st.State != patchfacts.UnitStateRunOSManaged {
				t.Fatalf("attempt 1 left the node %s (%s), want runos_managed", st.State, st.Reason)
			}

			f.units["apt-daily-upgrade.service"].active = "inactive"
			changed, r = f.node().StartCheck(context.Background())
			if changed {
				rewrites++
			}
			wantResult(t, r, ResultApplied, "")
			if rewrites != 1 {
				t.Errorf("rewrites = %d, want 1", rewrites)
			}
			if r.KernelPackagesExcluded == nil || !*r.KernelPackagesExcluded {
				t.Errorf("kernelPackagesExcluded = %v, want true", r.KernelPackagesExcluded)
			}
			for _, timer := range []string{"apt-daily.timer", "apt-daily-upgrade.timer"} {
				if u := f.units[timer]; u.load == "masked" || u.file != "enabled" || u.active != "active" {
					t.Errorf("%s is %+v, want enabled and active", timer, u)
				}
			}
		})
	}
}

// unitStates reads the real multi-unit output of systemctl show (captured on
// a lab node, masked and managed), also with the properties in another order.
func TestUnitStatesParsesRealOutput(t *testing.T) {
	for file, want := range map[string]map[string]unitSnap{
		"testdata/systemctl_show_units_masked.txt": {
			"apt-daily.timer":             {loadState: "masked", activeState: "inactive"},
			"apt-daily.service":           {loadState: "masked", activeState: "inactive"},
			"apt-daily-upgrade.timer":     {loadState: "masked", activeState: "inactive"},
			"apt-daily-upgrade.service":   {loadState: "masked", activeState: "inactive"},
			"unattended-upgrades.service": {loadState: "masked", activeState: "inactive"},
		},
		"testdata/systemctl_show_units_managed.txt": {
			"apt-daily.timer":             {loadState: "loaded", activeState: "active"},
			"apt-daily.service":           {loadState: "loaded", activeState: "inactive"},
			"apt-daily-upgrade.timer":     {loadState: "loaded", activeState: "active"},
			"apt-daily-upgrade.service":   {loadState: "loaded", activeState: "inactive"},
			"unattended-upgrades.service": {loadState: "loaded", activeState: "inactive"},
		},
	} {
		raw, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		for _, text := range []string{string(raw), reorderProps(string(raw))} {
			n := &Node{Run: func(context.Context, string, ...string) (string, error) { return text, nil }, CommandTimeout: time.Second}
			got, err := n.unitStates(context.Background())
			if err != nil {
				t.Fatalf("%s: %v", file, err)
			}
			for unit, w := range want {
				if got[unit] != w {
					t.Errorf("%s: %s = %+v, want %+v", file, unit, got[unit], w)
				}
			}
		}
	}
}

// reorderProps reverses the lines of each block, so Id comes last.
func reorderProps(s string) string {
	blocks := strings.Split(s, "\n\n")
	for i, b := range blocks {
		lines := strings.Split(strings.TrimSpace(b), "\n")
		slices.Reverse(lines)
		blocks[i] = strings.Join(lines, "\n")
	}
	return strings.Join(blocks, "\n\n")
}
