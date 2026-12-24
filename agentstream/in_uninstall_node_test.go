package agentstream

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/runos-official/nodeagent/l2sec"
)

func TestHandleUninstallNodeAcknowledgesOnlySuccessfulScheduling(t *testing.T) {
	t.Run("successful scheduling", func(t *testing.T) {
		called := false
		response, err := handleUninstallNode(func(delay int) error {
			called = true
			if delay != 3 {
				t.Fatalf("unexpected start delay: %d", delay)
			}
			return nil
		}, noUpdate())
		if err != nil {
			t.Fatalf("schedule uninstall: %v", err)
		}
		if !called || response != NoContentResponse {
			t.Fatal("successful scheduling did not return the acknowledgement template")
		}
	})

	t.Run("scheduling error", func(t *testing.T) {
		response, err := handleUninstallNode(func(int) error {
			return errors.New("scheduler unavailable")
		}, noUpdate())
		if response != nil {
			t.Fatalf("scheduling failure returned acknowledgement: %+v", response)
		}
		if err == nil || err.Error() != "scheduler unavailable" {
			t.Fatalf("unexpected scheduling error: %v", err)
		}
	})
}

func TestScheduleDetachedUninstallUsesExistingCommandContract(t *testing.T) {
	// Without a folder for the permit file the uninstall is scheduled all the same.
	const expectedScript = "sleep 3; /usr/local/bin/runos uninstall --yes; systemctl reboot"
	permitDir := filepath.Join(t.TempDir(), "missing")

	t.Run("systemd run", func(t *testing.T) {
		var command string
		var arguments []string
		runner := uninstallCommandRunner{
			permitDir: permitDir,
			lookPath: func(name string) (string, error) {
				if name != "systemd-run" {
					t.Fatalf("unexpected lookup: %q", name)
				}
				return "/usr/bin/systemd-run", nil
			},
			run: func(name string, args ...string) ([]byte, error) {
				command = name
				arguments = append([]string(nil), args...)
				return nil, nil
			},
			start: func(string, ...string) (int, error) {
				t.Fatal("systemd path used the setsid fallback")
				return 0, nil
			},
		}
		if err := scheduleDetachedUninstallWith(3, runner); err != nil {
			t.Fatalf("schedule with systemd-run: %v", err)
		}
		expectedArguments := []string{
			"--collect",
			"--description", "RunOS node uninstall and reboot",
			"/bin/sh", "-c", expectedScript,
		}
		if command != "/usr/bin/systemd-run" || !reflect.DeepEqual(arguments, expectedArguments) {
			t.Fatalf("unexpected systemd-run call: %q %q", command, arguments)
		}
	})

	t.Run("systemd run failure", func(t *testing.T) {
		runner := uninstallCommandRunner{
			permitDir: permitDir,
			lookPath:  func(string) (string, error) { return "/usr/bin/systemd-run", nil },
			run: func(string, ...string) ([]byte, error) {
				return []byte("unit rejected"), errors.New("exit status 1")
			},
			start: func(string, ...string) (int, error) { return 0, nil },
		}
		err := scheduleDetachedUninstallWith(3, runner)
		if err == nil || !strings.Contains(err.Error(), "exit status 1") || !strings.Contains(err.Error(), "unit rejected") {
			t.Fatalf("unexpected systemd-run error: %v", err)
		}
	})

	t.Run("setsid fallback", func(t *testing.T) {
		var command string
		var arguments []string
		runner := uninstallCommandRunner{
			permitDir: permitDir,
			lookPath:  func(string) (string, error) { return "", errors.New("not found") },
			run: func(string, ...string) ([]byte, error) {
				t.Fatal("fallback used systemd-run")
				return nil, nil
			},
			start: func(name string, args ...string) (int, error) {
				command = name
				arguments = append([]string(nil), args...)
				return 42, nil
			},
		}
		if err := scheduleDetachedUninstallWith(3, runner); err != nil {
			t.Fatalf("schedule with setsid: %v", err)
		}
		if command != "setsid" || !reflect.DeepEqual(arguments, []string{"/bin/sh", "-c", expectedScript}) {
			t.Fatalf("unexpected setsid call: %q %q", command, arguments)
		}
	})

	t.Run("setsid failure", func(t *testing.T) {
		runner := uninstallCommandRunner{
			permitDir: permitDir,
			lookPath:  func(string) (string, error) { return "", errors.New("not found") },
			run:       func(string, ...string) ([]byte, error) { return nil, nil },
			start:     func(string, ...string) (int, error) { return 0, errors.New("fork failed") },
		}
		err := scheduleDetachedUninstallWith(3, runner)
		if err == nil || err.Error() != "setsid fallback failed: fork failed" {
			t.Fatalf("unexpected setsid error: %v", err)
		}
	})
}

const testUpdatePid = 512

// watchUpdate is an update that holds the package lock and runs for runs, on a
// fake clock. steps gets each thing that happens, in order.
func watchUpdate(runs time.Duration, steps *[]string) (updateWatch, func() time.Duration) {
	start := time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC)
	now := start
	return updateWatch{
		holder: func() (int, string, error) {
			*steps = append(*steps, "look at the lock")
			return testUpdatePid, "/var/lib/dpkg/lock-frontend", nil
		},
		runs: func(pid int) bool { return pid == testUpdatePid && now.Sub(start) < runs },
		now:  func() time.Time { return now },
		sleep: func(d time.Duration) {
			if len(*steps) == 0 || (*steps)[len(*steps)-1] != "wait" {
				*steps = append(*steps, "wait")
			}
			now = now.Add(d)
		},
		keepStream: func(d time.Duration) {
			if d <= uninstallReplyWindow {
				*steps = append(*steps, "the stream is not kept for the whole wait")
			}
			*steps = append(*steps, "keep the stream")
		},
	}, func() time.Duration { return now.Sub(start) }
}

func noUpdate() updateWatch {
	return updateWatch{holder: func() (int, string, error) { return 0, "", nil }}
}

// FCR 4063: the teardown record said "acknowledged" for a machine that kept its
// packages. While an update runs, the reply waits for it, and the uninstall does
// not wait for the reply.
func TestUninstallReplyWaitsForARunningUpdate(t *testing.T) {
	var steps []string
	watch, waited := watchUpdate(45*time.Second, &steps)
	response, err := handleUninstallNode(func(int) error {
		steps = append(steps, "schedule")
		return nil
	}, watch)
	if err != nil || response != NoContentResponse {
		t.Fatalf("an update that ended: got %v, %v; want the acknowledgement", response, err)
	}
	if want := []string{"look at the lock", "keep the stream", "schedule", "wait"}; !reflect.DeepEqual(steps, want) {
		t.Errorf("steps = %q, want %q", steps, want)
	}
	if waited() != 45*time.Second {
		t.Errorf("the reply left after %s, want the end of the update at 45s", waited())
	}
}

// The whole reply as the control plane gets it: an ERROR reply whose text goes
// into the teardown record as its reason.
func TestUninstallReplySaysPartialWhenTheUpdateDoesNotEnd(t *testing.T) {
	var steps []string
	watch, waited := watchUpdate(24*time.Hour, &steps)
	response, err := handleUninstallNode(func(int) error { return nil }, watch)
	reply := finalizeInstructionResponse(&l2sec.ToNodeAgent{Type: UninstallNodeRequestType, Tag: "tag-1"}, response, err)
	if reply == nil || reply.Type != "ERROR" || reply.Tag != "tag-1" {
		t.Fatalf("reply = %+v, want an ERROR reply with the tag of the request", reply)
	}
	if reply.UninstallState != "may_still_run" {
		t.Errorf("the uninstall waits for the update, and the reply says %q", reply.UninstallState)
	}
	for _, want := range []string{"partial uninstall", "/var/lib/dpkg/lock-frontend", "after 60 seconds", "up to 30 minutes", "`sudo runos uninstall --yes`"} {
		if !strings.Contains(reply.JsonB64, want) {
			t.Errorf("the reason does not say %q: %s", want, reply.JsonB64)
		}
	}
	// Nodeward records a late reply until 600 seconds after the delete request,
	// and needs a part of that time before it asks for the uninstall.
	if waited() > 2*time.Minute {
		t.Errorf("the reply left after %s, which can be too late for the teardown record", waited())
	}
}

// A lock that cannot be read must not hold up the delete.
func TestUninstallReplyDoesNotWaitWhenTheLockCannotBeRead(t *testing.T) {
	scheduled := false
	response, err := handleUninstallNode(func(int) error { scheduled = true; return nil }, updateWatch{
		holder: func() (int, string, error) { return 0, "", errors.New("permission denied") },
	})
	if err != nil || response != NoContentResponse || !scheduled {
		t.Errorf("got %v, %v, scheduled %v; want the acknowledgement of a scheduled uninstall", response, err, scheduled)
	}
}

// The control plane frees the node for a new teardown on "not_started". So that value
// must be true for good, also for a unit that systemd starts after systemd-run failed.
func TestFailedScheduleSaysWhetherTheUninstallCanStillRun(t *testing.T) {
	const uninstall = "/usr/local/bin/runos uninstall --yes; systemctl reboot"
	for _, c := range []struct {
		name         string
		startsBefore bool // the unit starts before systemd-run fails
		noPermit     bool
		state        string
		uninstalls   bool
	}{
		{name: "the unit starts after the failure", state: "not_started"},
		{name: "the unit started before the failure", startsBefore: true, state: "may_still_run", uninstalls: true},
		{name: "no permit file", noPermit: true, state: "may_still_run", uninstalls: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			mark := filepath.Join(dir, "uninstalled")
			var script string
			unit := func() {
				if out, err := exec.Command("/bin/sh", "-c", script).CombinedOutput(); err != nil {
					t.Fatalf("the script failed: %v: %s", err, out)
				}
			}
			runner := uninstallCommandRunner{
				permitDir: dir,
				lookPath:  func(string) (string, error) { return "/usr/bin/systemd-run", nil },
				run: func(_ string, args ...string) ([]byte, error) {
					// Never the real commands: the test only marks that they would run.
					script = strings.Replace(args[len(args)-1], uninstall, "touch '"+mark+"'", 1)
					if strings.Contains(script, "runos uninstall") || strings.Contains(script, "reboot") {
						t.Fatalf("unexpected script: %s", script)
					}
					if c.startsBefore {
						unit()
					}
					return nil, errors.New("exit status 1")
				},
			}
			if c.noPermit {
				runner.permitDir = filepath.Join(dir, "missing")
			}
			response, err := handleUninstallNode(func(int) error { return scheduleDetachedUninstallWith(0, runner) }, noUpdate())
			reply := finalizeInstructionResponse(&l2sec.ToNodeAgent{Type: UninstallNodeRequestType, Tag: "tag-1"}, response, err)
			if reply.Type != "ERROR" || reply.UninstallState != c.state {
				t.Errorf("reply = %+v, want an ERROR reply with the state %s", reply, c.state)
			}
			if !c.startsBefore {
				unit()
			}
			if _, err := os.Stat(mark); (err == nil) != c.uninstalls {
				t.Errorf("the uninstall ran: %v, want %v", err == nil, c.uninstalls)
			}
		})
	}
}

// The permit file must not stop the uninstall that was scheduled.
func TestScheduledUninstallTakesItsPermit(t *testing.T) {
	dir := t.TempDir()
	mark := filepath.Join(dir, "uninstalled")
	runner := uninstallCommandRunner{
		permitDir: dir,
		lookPath:  func(string) (string, error) { return "/usr/bin/systemd-run", nil },
		run: func(_ string, args ...string) ([]byte, error) {
			script := strings.Replace(args[len(args)-1], "/usr/local/bin/runos uninstall --yes; systemctl reboot", "touch '"+mark+"'", 1)
			if strings.Contains(script, "reboot") {
				t.Fatalf("unexpected script: %s", script)
			}
			return exec.Command("/bin/sh", "-c", script).CombinedOutput()
		},
	}
	if err := scheduleDetachedUninstallWith(0, runner); err != nil {
		t.Fatal(err)
	}
	left, err := os.ReadDir(dir)
	if err != nil || len(left) != 1 || left[0].Name() != "uninstalled" {
		t.Errorf("after the uninstall the folder holds %v, %v; want only the mark of the uninstall", left, err)
	}
}

// Every other ERROR reply carries no state, which the control plane reads as "may_still_run".
func TestOtherErrorRepliesCarryNoUninstallState(t *testing.T) {
	reply := finalizeInstructionResponse(&l2sec.ToNodeAgent{Type: "ANY"}, nil, errors.New("failed"))
	if reply.UninstallState != "" {
		t.Errorf("the reply says %q", reply.UninstallState)
	}
}
