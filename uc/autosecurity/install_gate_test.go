package autosecurity

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/runos-official/nodeagent/uc/installstate"
	"github.com/runos-official/nodeagent/uc/patchfacts"
)

// wantNothingChanged fails when the apply ran a command that changes a unit,
// or wrote or removed a file.
func wantNothingChanged(t *testing.T, f *fakeNode) {
	t.Helper()
	if got := f.changes(); len(got) != 0 {
		t.Errorf("the node changed: %v", got)
	}
}

// The instruction "on" that arrives while a node install runs, with the five
// units masked, is refused and changes nothing (finding 439).
func TestOnWhileAnInstallRunsIsRefused(t *testing.T) {
	f := newMaskedNode(t)
	f.install = installstate.State{Running: true}
	r, err := f.node().ApplyPayload(context.Background(), []byte(`{"enabled":true}`))
	if err != nil {
		t.Fatal(err)
	}
	if r.Result != ResultFailed {
		t.Errorf("result = %q, want %q", r.Result, ResultFailed)
	}
	if !strings.HasPrefix(r.Reason, "node_install_incomplete: ") || !strings.Contains(r.Reason, "Wait for the install") {
		t.Errorf("reason = %q, want node_install_incomplete and the next step", r.Reason)
	}
	wantNothingChanged(t, f)
	if !f.unitsMasked() {
		t.Error("the five units are no longer masked")
	}
}

// installRefusal is one node condition that refuses "on", and the words that
// the reason must carry.
type installRefusal struct {
	name  string
	set   func(f *fakeNode)
	words []string
}

var installRefusals = []installRefusal{
	{"an install runs",
		func(f *fakeNode) { f.install = installstate.State{Running: true} },
		[]string{"a node install runs on this node now", "Wait for the install to end"}},
	{"an install runs after a failed one",
		func(f *fakeNode) { f.install = installstate.State{Running: true, Incomplete: true} },
		[]string{"a node install runs on this node now", "Wait for the install to end"}},
	{"the last install did not complete",
		func(f *fakeNode) { f.install = installstate.State{Incomplete: true} },
		[]string{"did not complete", `If this node never became ready in RunOS, run "sudo runos install" again`, `If it runs in its cluster, run "sudo runos install k8s"`, "does not install Kubernetes again"}},
	{"no Kubernetes install",
		func(f *fakeNode) { delete(f.files, kubeletKubeconfig) },
		[]string{"no Kubernetes install", `"sudo runos install"`, `"sudo runos install k8s"`}},
}

func wantInstallRefusal(t *testing.T, f *fakeNode, r Reply, words []string) {
	t.Helper()
	wantResult(t, r, ResultFailed, "node_install_incomplete")
	for _, w := range append([]string{"nothing changed"}, words...) {
		if !strings.Contains(r.Reason, w) {
			t.Errorf("reason %q lacks %q", r.Reason, w)
		}
	}
	if !r.Retryable() {
		t.Error("the refusal is not retryable, although the node did not change")
	}
	wantNothingChanged(t, f)
	if f.index("lock") >= 0 {
		t.Errorf("the refusal before the lock took the lock: %v", f.calls)
	}
}

// Every "on" through Apply, which the instruction and the local command use,
// is refused on each condition, from a masked node and from a managed one.
func TestOnIsRefusedForEachInstallCondition(t *testing.T) {
	nodes := map[string]func(*testing.T) *fakeNode{
		"masked":   newMaskedNode,
		"managed":  func(t *testing.T) *fakeNode { return newManagedNode(t, false, false) },
		"hand-set": newHandSetNode,
	}
	for _, c := range installRefusals {
		for name, build := range nodes {
			t.Run(c.name+"/"+name, func(t *testing.T) {
				f := build(t)
				c.set(f)
				wantInstallRefusal(t, f, apply(t, f, Request{Enabled: true}), c.words)
			})
		}
	}
}

// The agent start check reaches "on" only on a managed node whose exclusion
// must change. Each condition refuses it, and the reply is retryable.
func TestStartCheckIsRefusedForEachInstallCondition(t *testing.T) {
	for _, c := range installRefusals {
		t.Run(c.name, func(t *testing.T) {
			f := newManagedNode(t, false, false)
			f.gpu = patchfacts.GPUPresent
			c.set(f)
			changed, r := f.node().StartCheck(context.Background())
			if changed {
				t.Error("the start check reported a change")
			}
			wantResult(t, r, ResultFailed, ReasonNodeInstallIncomplete)
			if !r.Retryable() {
				t.Error("the refusal is not retryable")
			}
			wantNothingChanged(t, f)
		})
	}
}

// An install that starts between the first gate check and the apply lock is
// refused inside the lock.
func TestAnInstallThatStartsBeforeTheApplyLockIsRefused(t *testing.T) {
	for name, state := range map[string]installstate.State{
		"running":    {Running: true},
		"incomplete": {Incomplete: true},
	} {
		t.Run(name, func(t *testing.T) {
			f := newMaskedNode(t)
			f.onLock = func() { f.install = state }
			r := apply(t, f, Request{Enabled: true})
			wantResult(t, r, ResultFailed, ReasonNodeInstallIncomplete)
			if f.index("lock") < 0 || f.index("unlock") < 0 {
				t.Errorf("the lock was not taken and released: %v", f.calls)
			}
			wantNothingChanged(t, f)
		})
	}
}

// An install fact or a kubeconfig that cannot be read refuses "on" with
// state_unreadable, which is not retryable.
func TestAnUnreadableInstallFactRefusesOn(t *testing.T) {
	denied := &fs.PathError{Op: "lstat", Path: "x", Err: fs.ErrPermission}
	cases := map[string]func(f *fakeNode){
		"the install facts": func(f *fakeNode) { f.installErr = errors.New("is a symbolic link") },
		"kubelet.conf": func(f *fakeNode) {
			f.lstatErr = map[string]error{kubeletKubeconfig: denied}
		},
		"admin.conf, although kubelet.conf exists": func(f *fakeNode) {
			f.lstatErr = map[string]error{adminKubeconfig: denied}
		},
	}
	for name, set := range cases {
		t.Run(name, func(t *testing.T) {
			f := newMaskedNode(t)
			set(f)
			r := apply(t, f, Request{Enabled: true})
			wantResult(t, r, ResultFailed, ReasonStateUnreadable)
			if !strings.Contains(r.Reason, "nothing changed") {
				t.Errorf("reason = %q", r.Reason)
			}
			if r.Retryable() {
				t.Error("state_unreadable is retryable")
			}
			wantNothingChanged(t, f)

			// "Off" does not read the fact.
			f = newManagedNode(t, false, false)
			set(f)
			wantResult(t, apply(t, f, Request{Enabled: false}), ResultApplied, "")
		})
	}
}

// A symbolic link at the incomplete file, read through the real reader, also
// gives state_unreadable.
func TestASymbolicLinkAtTheIncompleteFileRefusesOn(t *testing.T) {
	dir := t.TempDir()
	store := installstate.Store{LockPath: filepath.Join(dir, "lock"), IncompletePath: filepath.Join(dir, "incomplete")}
	if err := os.Symlink("/nonexistent", store.IncompletePath); err != nil {
		t.Fatal(err)
	}
	f := newMaskedNode(t)
	n := f.node()
	n.InstallState = store.Read
	wantResult(t, n.Apply(context.Background(), Request{Enabled: true}), ResultFailed, ReasonStateUnreadable)
	wantNothingChanged(t, f)
}

// A node that an earlier agent installed has no install fact. A worker has
// only kubelet.conf; a control plane has admin.conf too, and admin.conf alone
// is enough.
func TestOnAppliesOnAnInstalledNodeWithNoFact(t *testing.T) {
	cases := map[string][]string{
		"a worker":               {kubeletKubeconfig},
		"a control plane":        {kubeletKubeconfig, adminKubeconfig},
		"a node with admin.conf": {adminKubeconfig},
	}
	for name, files := range cases {
		t.Run(name, func(t *testing.T) {
			f := newMaskedNode(t)
			delete(f.files, kubeletKubeconfig)
			for _, p := range files {
				f.files[p] = []byte("apiVersion: v1\n")
			}
			wantResult(t, apply(t, f, Request{Enabled: true}), ResultApplied, "")
		})
	}
}

// "Off" applies whatever the install facts say, also with no Kubernetes
// install.
func TestOffIgnoresTheInstallConditions(t *testing.T) {
	for _, c := range installRefusals {
		t.Run(c.name, func(t *testing.T) {
			f := newManagedNode(t, false, false)
			c.set(f)
			r := apply(t, f, Request{Enabled: false})
			wantResult(t, r, ResultApplied, "")
			if !f.unitsMasked() {
				t.Error("off did not mask the units")
			}
		})
	}
}

// An install that starts while an "on" is in flight waits for that apply to
// end. The real install lock and the real apply lock are used.
func TestAnInstallWaitsForAnApplyInFlight(t *testing.T) {
	dir := t.TempDir()
	store := installstate.Store{LockPath: filepath.Join(dir, "install.lock"), IncompletePath: filepath.Join(dir, "incomplete")}
	applyLock := filepath.Join(dir, "apply.lock")

	f := newMaskedNode(t)
	inFlight, goOn := make(chan struct{}), make(chan struct{})
	f.after = map[string]func(){"run " + strings.TrimPrefix(maskCall, "run "): func() {
		close(inFlight)
		<-goOn
	}}
	n := f.node()
	n.InstallState = store.Read
	n.Lock = NewFileLock(applyLock, time.Second)

	events := make(chan string, 4)
	applied := make(chan Reply, 1)
	go func() {
		r := n.Apply(context.Background(), Request{Enabled: true})
		applied <- r
	}()
	<-inFlight

	installed := make(chan error, 1)
	go func() {
		session, err := store.Begin(context.Background(), func(ctx context.Context) error {
			unlock, err := NewFileLock(applyLock, 5*time.Second)(ctx)
			if err != nil {
				return err
			}
			unlock()
			return nil
		})
		if err == nil {
			events <- "first install command"
			session.End()
		}
		installed <- err
	}()
	select {
	case e := <-events:
		t.Fatalf("the install ran its %s while the apply was in flight", e)
	case <-time.After(300 * time.Millisecond):
	}
	close(goOn)
	wantResult(t, <-applied, ResultApplied, "")
	if err := <-installed; err != nil {
		t.Fatalf("begin: %v", err)
	}
	if !slices.Contains(f.calls, enableCall) {
		t.Errorf("the apply did not finish its changes: %v", f.calls)
	}
}

// The node of the machine reads the real install facts, and the new reason is
// retryable.
func TestSystemNodeReadsTheInstallFacts(t *testing.T) {
	n := SystemNode()
	if n.InstallState == nil {
		t.Fatal("SystemNode sets no InstallState")
	}
	if reflect.ValueOf(n.InstallState).Pointer() != reflect.ValueOf(installstate.Read).Pointer() {
		t.Error("SystemNode does not read the install facts of the machine")
	}
	r := Reply{Result: ResultFailed, Reason: ReasonNodeInstallIncomplete + ": x"}
	if !r.Retryable() || !r.NodeInstallIncomplete() {
		t.Errorf("reply %+v: retryable %t, node install %t", r, r.Retryable(), r.NodeInstallIncomplete())
	}
	for _, other := range []Reply{
		{Result: ResultApplied},
		{Result: ResultFailed, Reason: ReasonStateUnreadable + ": x"},
		{Result: ResultFailed, Reason: ReasonBusy + ": x"},
	} {
		if other.NodeInstallIncomplete() {
			t.Errorf("reply %+v reads as a node install refusal", other)
		}
	}
}

// The facts of real install sessions drive the gate: the split install
// (WireGuard first, Kubernetes later), then a failed install, a reboot during
// it, and the successful run that ends the refusal.
func TestOnFollowsTheInstallSessions(t *testing.T) {
	dir := t.TempDir()
	store := installstate.Store{
		LockPath:       filepath.Join(dir, "run", "install.lock"),
		IncompletePath: filepath.Join(dir, "lib", "incomplete"),
	}
	begin := func() *installstate.Session {
		t.Helper()
		s, err := store.Begin(context.Background(), func(context.Context) error { return nil })
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(s.End)
		return s
	}
	// A node that never had Kubernetes, with the units that the WireGuard
	// phase masked.
	f := newMaskedNode(t)
	delete(f.files, kubeletKubeconfig)
	on := func() Reply {
		t.Helper()
		f.calls = nil
		n := f.node()
		n.InstallState = store.Read
		r, err := n.ApplyPayload(context.Background(), []byte(`{"enabled":true}`))
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	refused := func(words string) {
		t.Helper()
		r := on()
		wantResult(t, r, ResultFailed, ReasonNodeInstallIncomplete)
		if !strings.Contains(r.Reason, words) {
			t.Errorf("reason %q lacks %q", r.Reason, words)
		}
		wantNothingChanged(t, f)
	}

	wireguard := begin() // "runos install wireguard" records no incomplete fact
	refused("a node install runs")
	wireguard.End()
	refused("no Kubernetes install yet")

	k8s := begin() // "runos install k8s"
	if err := k8s.MarkChanging("1", "runos install k8s"); err != nil {
		t.Fatal(err)
	}
	f.files[kubeletKubeconfig] = []byte("apiVersion: v1\n") // the join wrote it
	refused("a node install runs")
	k8s.End() // it failed, or somebody killed it
	refused("did not complete")
	if err := os.RemoveAll(filepath.Dir(store.LockPath)); err != nil { // a reboot
		t.Fatal(err)
	}
	refused("did not complete")

	again := begin()
	if err := again.MarkChanging("1", "runos install"); err != nil {
		t.Fatal(err)
	}
	if err := again.Complete(); err != nil {
		t.Fatal(err)
	}
	again.End()
	wantResult(t, on(), ResultApplied, "")
}
