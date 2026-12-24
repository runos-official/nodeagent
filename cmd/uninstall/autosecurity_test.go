package uninstall

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/runos-official/nodeagent/uc/autosecurity"
	"github.com/runos-official/nodeagent/uc/installstate"
)

// T16. runos uninstall runs the automatic security "off" first, then the
// node uninstall. The off path masks the units and removes only the RunOS
// files that carry an ownership line (uc/autosecurity tests). A failed off
// does not stop the uninstall.
func TestUninstallRemovesThePolicyFirst(t *testing.T) {
	for _, reply := range []autosecurity.Reply{
		{Result: autosecurity.ResultApplied, AutomaticUpdateUnitState: "masked"},
		{Result: autosecurity.ResultFailed, Reason: "mask_failed: x"},
		{Result: autosecurity.ResultRefused},
	} {
		var calls []string
		err := uninstallWith(
			func() autosecurity.Reply { calls = append(calls, "off"); return reply },
			func(full bool) error {
				calls = append(calls, "uninstall")
				if !full {
					t.Error("the uninstall is not full")
				}
				return errors.New("partial")
			},
			func() bool { return false },
			func() error { calls = append(calls, "clear"); return nil },
		)
		if !slices.Equal(calls, []string{"off", "uninstall", "clear"}) {
			t.Errorf("%s: calls = %v, want off, uninstall, clear", reply.Result, calls)
		}
		if err == nil || err.Error() != "partial" {
			t.Errorf("%s: err = %v, want the uninstall error", reply.Result, err)
		}
	}
}

// FCR 4063: "off" changes nothing while an automatic update installs packages,
// so the policy stayed on the machine. The uninstall waits for that update, and
// "off" runs once more after it.
func TestUninstallRemovesThePolicyAfterTheUpdateThatBlockedIt(t *testing.T) {
	var calls []string
	replies := []autosecurity.Reply{
		{Result: autosecurity.ResultFailed, Reason: autosecurity.ReasonInstallRunning + ": x"},
		{Result: autosecurity.ResultApplied, AutomaticUpdateUnitState: "masked"},
	}
	err := uninstallWith(
		func() autosecurity.Reply {
			calls = append(calls, "off")
			reply := replies[0]
			replies = replies[1:]
			return reply
		},
		func(bool) error { calls = append(calls, "uninstall"); return nil },
		noKubernetes,
		func() error { calls = append(calls, "clear"); return nil },
	)
	if err != nil || !slices.Equal(calls, []string{"off", "uninstall", "off", "clear"}) {
		t.Errorf("err = %v, calls = %v, want off, uninstall, off, clear", err, calls)
	}
}

func noKubernetes() bool { return false }

// After the uninstall no incomplete install fact remains, also after a failed
// node uninstall that removed the Kubernetes files. A fact that cannot be removed is a warning and never fails
// the uninstall.
func TestUninstallClearsTheIncompleteInstallFact(t *testing.T) {
	off := func() autosecurity.Reply { return autosecurity.Reply{Result: autosecurity.ResultApplied} }
	for _, uninstallErr := range []error{nil, errors.New("partial")} {
		dir := t.TempDir()
		store := installstate.Store{LockPath: filepath.Join(dir, "lock"), IncompletePath: filepath.Join(dir, "incomplete")}
		if err := os.WriteFile(store.IncompletePath, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		err := uninstallWith(off, func(bool) error { return uninstallErr }, noKubernetes, store.Clear)
		if !errors.Is(err, uninstallErr) {
			t.Errorf("err = %v, want %v", err, uninstallErr)
		}
		if state, err := store.Read(); err != nil || state.Incomplete {
			t.Errorf("after the uninstall: state %+v, %v", state, err)
		}
	}
	err := uninstallWith(off, func(bool) error { return nil }, noKubernetes, func() error { return errors.New("read-only file system") })
	if err != nil {
		t.Errorf("a failed removal failed the uninstall: %v", err)
	}
}

// A failed wipe that leaves a kubeconfig keeps the incomplete install fact, so
// the install gate still refuses automatic security updates (FCR 3116).
func TestUninstallKeepsTheIncompleteFactWhileKubernetesFilesRemain(t *testing.T) {
	off := func() autosecurity.Reply { return autosecurity.Reply{Result: autosecurity.ResultApplied} }
	for _, remain := range []bool{true, false} {
		dir := t.TempDir()
		store := installstate.Store{LockPath: filepath.Join(dir, "lock"), IncompletePath: filepath.Join(dir, "incomplete")}
		if err := os.WriteFile(store.IncompletePath, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		partial := errors.New("partial")
		err := uninstallWith(off, func(bool) error { return partial }, func() bool { return remain }, store.Clear)
		if !errors.Is(err, partial) {
			t.Errorf("err = %v, want the uninstall error", err)
		}
		if state, err := store.Read(); err != nil || state.Incomplete != remain {
			t.Errorf("kubernetes files remain = %v: state %+v, %v", remain, state, err)
		}
	}
}
