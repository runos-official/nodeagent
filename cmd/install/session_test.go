package install

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/runos-official/nodeagent/k8s"
	"github.com/runos-official/nodeagent/uc/autosecurity"
	"github.com/runos-official/nodeagent/uc/installstate"
	"github.com/runos-official/nodeagent/uc/patchfacts"
	"github.com/spf13/cobra"
)

// stubInstall runs the install commands over stubs: no Nodeward, no command
// runs, and the two facts and the apply lock live in a temporary folder.
type stubInstall struct {
	t     *testing.T
	store installstate.Store
	// events lists the record, the steps, the completion record and the
	// report trigger, in order.
	events []string
	// fetchFails and commandFails make the named step fail before its
	// fetch ends, and after its first command.
	fetchFails, commandFails map[string]error
	// during runs inside the named step, after its first command.
	during map[string]func()
	// facts is what each event read from the facts.
	facts map[string]installstate.State
}

func newStubInstall(t *testing.T) *stubInstall {
	t.Helper()
	dir := t.TempDir()
	s := &stubInstall{
		t: t,
		store: installstate.Store{
			LockPath:       filepath.Join(dir, "run", "node-install.lock"),
			IncompletePath: filepath.Join(dir, "lib", "node-install-incomplete.json"),
			LockBound:      200 * time.Millisecond,
		},
		fetchFails:   map[string]error{},
		commandFails: map[string]error{},
		during:       map[string]func(){},
		facts:        map[string]installstate.State{},
	}
	oldVpn, oldSync, oldK8s, oldDone, oldMark := installVpn, forceVpnSync, installK8s, recordCompletion, markPatchFacts
	oldStore, oldLock, oldBound, oldRecord := installStore, applyLockPath, applyWaitBound, recordBeforeInstall
	oldStat := k8s.StatPath
	t.Cleanup(func() {
		installVpn, forceVpnSync, installK8s, recordCompletion, markPatchFacts = oldVpn, oldSync, oldK8s, oldDone, oldMark
		installStore, applyLockPath, applyWaitBound, recordBeforeInstall = oldStore, oldLock, oldBound, oldRecord
		k8s.StatPath = oldStat
	})
	kubernetesFiles(false)
	step := func(name string) func(func() error) error {
		return func(before func() error) error {
			if err := s.fetchFails[name]; err != nil {
				return err
			}
			if err := before(); err != nil {
				return err
			}
			s.event(name)
			if hook := s.during[name]; hook != nil {
				hook()
			}
			return s.commandFails[name]
		}
	}
	installVpn = step("vpn")
	installK8s = step("k8s")
	forceVpnSync = func() error { s.event("sync"); return s.commandFails["sync"] }
	recordCompletion = func() error { s.event("completion"); return nil }
	markPatchFacts = func() { s.event("mark") }
	recordBeforeInstall = func(string) (patchfacts.BeforeInstallOutcome, error) {
		s.event("record")
		return patchfacts.BeforeInstallRecorded, nil
	}
	installStore = s.store
	applyLockPath = filepath.Join(dir, "run", "auto-security.lock")
	applyWaitBound = 300 * time.Millisecond
	return s
}

func (s *stubInstall) event(name string) {
	state, err := s.store.Read()
	if err != nil {
		s.t.Errorf("read at %s: %v", name, err)
	}
	s.events = append(s.events, name)
	s.facts[name] = state
}

func (s *stubInstall) run(cmd *cobra.Command) error { return cmd.RunE(cmd, nil) }

func (s *stubInstall) wantState(want installstate.State) {
	s.t.Helper()
	got, err := s.store.Read()
	if err != nil {
		s.t.Fatal(err)
	}
	if got != want {
		s.t.Errorf("state = %+v, want %+v", got, want)
	}
}

// earlierFailure leaves the incomplete fact of an earlier install and returns
// its content.
func (s *stubInstall) earlierFailure() string {
	s.t.Helper()
	if err := os.MkdirAll(filepath.Dir(s.store.IncompletePath), 0o755); err != nil {
		s.t.Fatal(err)
	}
	const content = "an earlier install\n"
	if err := os.WriteFile(s.store.IncompletePath, []byte(content), 0o600); err != nil {
		s.t.Fatal(err)
	}
	return content
}

func (s *stubInstall) wantIncompleteContent(want string) {
	s.t.Helper()
	got, err := os.ReadFile(s.store.IncompletePath)
	if err != nil || string(got) != want {
		s.t.Errorf("incomplete file = %q (%v), want %q", got, err, want)
	}
}

var entryCommands = []*cobra.Command{RootCmd, wireguardCmd, k8sCmd}

// Each of the three entry points holds the running fact from before its first
// step to after its report trigger, and records the state before the install
// before it fetches a command list.
func TestEveryEntryPointHoldsTheRunningFact(t *testing.T) {
	want := map[*cobra.Command][]string{
		RootCmd:      {"record", "vpn", "sync", "k8s", "completion", "mark"},
		wireguardCmd: {"record", "vpn", "sync", "mark"},
		k8sCmd:       {"record", "sync", "k8s", "mark"},
	}
	for _, cmd := range entryCommands {
		t.Run(cmd.CommandPath(), func(t *testing.T) {
			s := newStubInstall(t)
			if cmd.PreRun != nil || cmd.PreRunE != nil || cmd.PersistentPreRun != nil || cmd.PersistentPreRunE != nil {
				t.Fatal("the command has a pre-run hook, which cobra runs before the install lock is held")
			}
			if err := s.run(cmd); err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(s.events, want[cmd]) {
				t.Errorf("events = %v, want %v", s.events, want[cmd])
			}
			for _, e := range s.events {
				if !s.facts[e].Running {
					t.Errorf("no running fact at %s", e)
				}
			}
			s.wantState(installstate.State{})
		})
	}
}

// 5a. A successful "runos install" and "runos install k8s" write the
// incomplete fact before their first command and remove it, also one that an
// earlier install left.
func TestASuccessfulInstallEndsTheIncompleteFact(t *testing.T) {
	for cmd, first := range map[*cobra.Command]string{RootCmd: "vpn", k8sCmd: "k8s"} {
		for _, earlier := range []bool{false, true} {
			s := newStubInstall(t)
			if earlier {
				s.earlierFailure()
			}
			if err := s.run(cmd); err != nil {
				t.Fatalf("%s: %v", cmd.CommandPath(), err)
			}
			if !s.facts[first].Incomplete {
				t.Errorf("%s: no incomplete fact at the first command", cmd.CommandPath())
			}
			if s.facts["mark"].Incomplete {
				t.Errorf("%s: the incomplete fact was still there at the report trigger", cmd.CommandPath())
			}
			s.wantState(installstate.State{})
		}
	}
}

// 5b. A failed install keeps the incomplete fact, whatever step failed after
// the first command. A later successful run ends it.
func TestAFailedInstallKeepsTheIncompleteFact(t *testing.T) {
	cases := []struct {
		cmd  *cobra.Command
		step string
	}{{RootCmd, "vpn"}, {RootCmd, "sync"}, {RootCmd, "k8s"}, {k8sCmd, "k8s"}}
	for _, c := range cases {
		t.Run(c.cmd.CommandPath()+" fails at "+c.step, func(t *testing.T) {
			s := newStubInstall(t)
			s.commandFails[c.step] = errors.New("boom")
			if err := s.run(c.cmd); err == nil {
				t.Fatal("the failed install exited 0")
			}
			if s.events[len(s.events)-1] != "mark" {
				t.Errorf("no report trigger after the failure: %v", s.events)
			}
			s.wantState(installstate.State{Incomplete: true})

			// A reboot empties /run.
			if err := os.RemoveAll(filepath.Dir(s.store.LockPath)); err != nil {
				t.Fatal(err)
			}
			s.wantState(installstate.State{Incomplete: true})

			delete(s.commandFails, c.step)
			if err := s.run(c.cmd); err != nil {
				t.Fatal(err)
			}
			s.wantState(installstate.State{})
		})
	}
}

// 5c. "runos install wireguard" alone refuses "on" while it runs. It neither
// completes an incomplete install nor makes a completed node incomplete.
func TestInstallWireguardLeavesTheIncompleteFact(t *testing.T) {
	for _, failure := range []error{nil, errors.New("boom")} {
		s := newStubInstall(t)
		s.commandFails["vpn"] = failure
		_ = s.run(wireguardCmd)
		if got := s.facts["vpn"]; got != (installstate.State{Running: true}) {
			t.Errorf("facts at the command = %+v, want running only", got)
		}
		s.wantState(installstate.State{})

		s = newStubInstall(t)
		s.commandFails["vpn"] = failure
		content := s.earlierFailure()
		_ = s.run(wireguardCmd)
		s.wantIncompleteContent(content)
	}
}

// 5d. An install that fails before it runs a command leaves the earlier
// incomplete fact as it was, and creates none.
func TestAnInstallThatRunsNoCommandLeavesTheFact(t *testing.T) {
	firstStep := map[*cobra.Command]string{RootCmd: "vpn", wireguardCmd: "vpn", k8sCmd: "sync"}
	failures := map[string]func(s *stubInstall, cmd *cobra.Command){
		"the first step fails before its fetch ends": func(s *stubInstall, cmd *cobra.Command) {
			s.fetchFails["vpn"] = errors.New("no command list")
			s.commandFails["sync"] = errors.New("no peers")
			s.fetchFails["k8s"] = errors.New("no command list")
		},
		"another install runs": func(s *stubInstall, _ *cobra.Command) {
			other, err := s.store.Begin(context.Background(), func(context.Context) error { return nil })
			if err != nil {
				s.t.Fatal(err)
			}
			s.t.Cleanup(other.End)
		},
	}
	for name, fail := range failures {
		for _, cmd := range entryCommands {
			for _, earlier := range []bool{false, true} {
				t.Run(name+"/"+cmd.CommandPath(), func(t *testing.T) {
					s := newStubInstall(t)
					content := ""
					if earlier {
						content = s.earlierFailure()
					}
					fail(s, cmd)
					err := s.run(cmd)
					if err == nil {
						t.Fatalf("the install exited 0 (first step %s)", firstStep[cmd])
					}
					for _, e := range s.events {
						if e == "vpn" || e == "k8s" {
							t.Errorf("a command ran: %v", s.events)
						}
					}
					if earlier {
						s.wantIncompleteContent(content)
					} else if _, err := os.Lstat(s.store.IncompletePath); !errors.Is(err, os.ErrNotExist) {
						t.Errorf("an incomplete fact exists: %v", err)
					}
				})
			}
		}
	}
}

// An install that cannot write the incomplete fact runs no command and names
// the next step.
func TestAnInstallThatCannotRecordItsStartRunsNoCommand(t *testing.T) {
	for _, cmd := range []*cobra.Command{RootCmd, k8sCmd} {
		s := newStubInstall(t)
		// A file in place of the folder of the incomplete fact.
		if err := os.WriteFile(filepath.Dir(s.store.IncompletePath), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		// The facts cannot be read here, so the events must not read them.
		var ran []string
		installVpn = func(before func() error) error {
			if err := before(); err != nil {
				return err
			}
			ran = append(ran, "vpn")
			return nil
		}
		installK8s = installVpn
		forceVpnSync = func() error { return nil }
		markPatchFacts, recordCompletion = func() {}, func() error { return nil }
		recordBeforeInstall = func(string) (patchfacts.BeforeInstallOutcome, error) {
			return patchfacts.BeforeInstallRecorded, nil
		}
		err := s.run(cmd)
		if err == nil || !strings.Contains(err.Error(), "sudo runos install") {
			t.Errorf("%s: err = %v, want a failure that names the next step", cmd.CommandPath(), err)
		}
		if len(ran) != 0 {
			t.Errorf("%s: commands ran: %v", cmd.CommandPath(), ran)
		}
	}
}

// 4. An install that starts while an apply holds the apply lock runs its
// first command only after the apply ends.
func TestTheInstallWaitsForTheApplyLock(t *testing.T) {
	for _, cmd := range entryCommands {
		t.Run(cmd.CommandPath(), func(t *testing.T) {
			s := newStubInstall(t)
			applyWaitBound = 10 * time.Second
			unlock, err := autosecurity.NewFileLock(applyLockPath, time.Second)(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			released := make(chan time.Time, 1)
			var ranAt time.Time
			for _, step := range []string{"vpn", "k8s"} {
				s.during[step] = func() {
					if ranAt.IsZero() {
						ranAt = time.Now()
					}
				}
			}
			go func() {
				// While the apply runs, the install already holds the running
				// fact, so a further "on" is refused.
				time.Sleep(1500 * time.Millisecond)
				state, err := s.store.Read()
				if err != nil || !state.Running || state.Incomplete {
					t.Errorf("facts during the wait = %+v, %v; want running only", state, err)
				}
				released <- time.Now()
				unlock()
			}()
			if err := s.run(cmd); err != nil {
				t.Fatal(err)
			}
			if at := <-released; ranAt.Before(at) {
				t.Errorf("the first command ran %s before the apply ended", at.Sub(ranAt))
			}
			// The install holds the apply lock no longer than the wait.
			after, err := autosecurity.NewFileLock(applyLockPath, 100*time.Millisecond)(context.Background())
			if err != nil {
				t.Fatalf("the install kept the apply lock: %v", err)
			}
			after()
		})
	}
}

// 4. If the wait ends without the lock, the install fails before its first
// command and names the next step.
func TestTheInstallFailsWhenTheApplyDoesNotEnd(t *testing.T) {
	for _, cmd := range entryCommands {
		t.Run(cmd.CommandPath(), func(t *testing.T) {
			s := newStubInstall(t)
			unlock, err := autosecurity.NewFileLock(applyLockPath, time.Second)(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			defer unlock()
			err = s.run(cmd)
			if err == nil {
				t.Fatal("the install exited 0")
			}
			for _, w := range []string{"an automatic security change still runs", "wait two minutes", "sudo runos install"} {
				if !strings.Contains(err.Error(), w) {
					t.Errorf("error %q lacks %q", err, w)
				}
			}
			if len(s.events) != 0 {
				t.Errorf("the install did something: %v", s.events)
			}
			s.wantState(installstate.State{})
			if _, err := os.Lstat(s.store.IncompletePath); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("an incomplete fact exists: %v", err)
			}
		})
	}
}

// The commands of the machine use the real facts and the real apply lock, and
// wait longer than the longest apply.
func TestTheInstallUsesTheNodePaths(t *testing.T) {
	if installStore != installstate.System() {
		t.Errorf("install store = %+v", installStore)
	}
	if applyLockPath != autosecurity.LockPath {
		t.Errorf("apply lock = %q", applyLockPath)
	}
	// The handler bound of 60 s, and the restore and the re-mask of 40 s each.
	if applyWaitBound < 140*time.Second {
		t.Errorf("the wait bound %s is shorter than the longest apply", applyWaitBound)
	}
}

// An install that cannot remove the incomplete fact fails, names the next
// step, and records no completion. The node keeps the refusal.
func TestAnInstallThatCannotRecordItsCompletionFails(t *testing.T) {
	for _, cmd := range []*cobra.Command{RootCmd, k8sCmd} {
		t.Run(cmd.CommandPath(), func(t *testing.T) {
			s := newStubInstall(t)
			var ran []string
			installVpn = func(before func() error) error { return before() }
			forceVpnSync = func() error { return nil }
			installK8s = func(before func() error) error {
				if err := before(); err != nil {
					return err
				}
				// A folder that is not empty, which the removal cannot take away.
				if err := os.Remove(s.store.IncompletePath); err != nil {
					return err
				}
				return os.MkdirAll(filepath.Join(s.store.IncompletePath, "x"), 0o755)
			}
			recordCompletion = func() error { ran = append(ran, "completion"); return nil }
			markPatchFacts = func() { ran = append(ran, "mark") }
			recordBeforeInstall = func(string) (patchfacts.BeforeInstallOutcome, error) {
				return patchfacts.BeforeInstallRecorded, nil
			}
			err := s.run(cmd)
			if err == nil || !strings.Contains(err.Error(), "Record the completed install") {
				t.Fatalf("err = %v, want a failure to record the completion", err)
			}
			if !slices.Equal(ran, []string{"mark"}) {
				t.Errorf("after the failure: %v, want the report trigger and no completion record", ran)
			}
			if running, err := s.store.Running(); err != nil || running {
				t.Errorf("running = %t, %v after the command", running, err)
			}
			if _, err := s.store.Read(); err == nil {
				t.Error("the fact reads clean, so an on would apply")
			}
		})
	}
}

// An apply lock that cannot be opened fails the install before its first
// command and names the next step.
func TestAnUnusableApplyLockFailsTheInstall(t *testing.T) {
	s := newStubInstall(t)
	blocker := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	applyLockPath = filepath.Join(blocker, "auto-security.lock")
	err := s.run(RootCmd)
	if err == nil {
		t.Fatal("the install exited 0")
	}
	for _, w := range []string{"cannot take the automatic security lock", "sudo runos install"} {
		if !strings.Contains(err.Error(), w) {
			t.Errorf("error %q lacks %q", err, w)
		}
	}
	if len(s.events) != 0 {
		t.Errorf("the install did something: %v", s.events)
	}
	s.wantState(installstate.State{})
}
