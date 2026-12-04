package maintenance

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/runos-official/nodeagent/uc/autosecurity"
)

type fakeAutoSecurityNode struct {
	reply   autosecurity.Reply
	status  autosecurity.Status
	stored  bool
	applied []autosecurity.Request
	statusN int
}

func (f *fakeAutoSecurityNode) Apply(_ context.Context, req autosecurity.Request) autosecurity.Reply {
	f.applied = append(f.applied, req)
	return f.reply
}

func (f *fakeAutoSecurityNode) Status() autosecurity.Status {
	f.statusN++
	return f.status
}

func (f *fakeAutoSecurityNode) StoredForce() bool { return f.stored }

func runAutoSecurity(t *testing.T, node *fakeAutoSecurityNode, root bool, args ...string) (string, int, error) {
	t.Helper()
	marks := 0
	cmd := newAutoSecurityCmd(autoSecurityDeps{
		node:       func() autoSecurityNode { return node },
		markReport: func() { marks++ },
		isRoot:     func() bool { return root },
	})
	var out, errOut bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&errOut)
	cmd.SetArgs(args)
	err := cmd.Execute()
	return out.String() + errOut.String(), marks, err
}

// T14. on, off and status call the same functions as the handler; the exit
// code follows the result; status makes no change.
func TestAutoSecurityOn(t *testing.T) {
	node := &fakeAutoSecurityNode{reply: autosecurity.Reply{Result: autosecurity.ResultApplied, AutomaticUpdateUnitState: "runos_managed"}, stored: true}
	out, marks, err := runAutoSecurity(t, node, true, "on", "--json")
	if err != nil {
		t.Fatalf("on: %v\n%s", err, out)
	}
	if len(node.applied) != 1 || !node.applied[0].Enabled || !node.applied[0].ForceKernelExclusion {
		t.Errorf("applied = %+v, want one on that keeps the stored forced value", node.applied)
	}
	if marks != 1 {
		t.Errorf("marks = %d, want 1", marks)
	}
	var reply autosecurity.Reply
	if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &reply); err != nil || reply.Result != autosecurity.ResultApplied {
		t.Errorf("output = %q, want the K2 reply as JSON", out)
	}

	node = &fakeAutoSecurityNode{reply: autosecurity.Reply{Result: autosecurity.ResultApplied}, stored: true}
	if _, _, err := runAutoSecurity(t, node, true, "on", "--force-kernel-exclusion=false"); err != nil {
		t.Fatal(err)
	}
	if node.applied[0].ForceKernelExclusion {
		t.Error("--force-kernel-exclusion=false did not override the stored value")
	}
}

func TestAutoSecurityOff(t *testing.T) {
	node := &fakeAutoSecurityNode{reply: autosecurity.Reply{Result: autosecurity.ResultApplied, AutomaticUpdateUnitState: "masked"}}
	out, marks, err := runAutoSecurity(t, node, true, "off")
	if err != nil {
		t.Fatalf("off: %v\n%s", err, out)
	}
	if len(node.applied) != 1 || node.applied[0].Enabled {
		t.Errorf("applied = %+v, want one off", node.applied)
	}
	if marks != 1 {
		t.Errorf("marks = %d, want 1", marks)
	}
	if !strings.Contains(out, "applied") || !strings.Contains(out, "masked") {
		t.Errorf("output = %q", out)
	}
}

func TestAutoSecurityExitFollowsResult(t *testing.T) {
	for _, result := range []string{autosecurity.ResultRefused, autosecurity.ResultFailed} {
		node := &fakeAutoSecurityNode{reply: autosecurity.Reply{Result: result, Reason: "x: y"}}
		_, marks, err := runAutoSecurity(t, node, true, "on")
		if err == nil {
			t.Errorf("%s: the command exited 0", result)
		}
		if marks != 1 {
			t.Errorf("%s: marks = %d, want 1: the state may have changed before the failure", result, marks)
		}
	}
}

func TestAutoSecurityNeedsRoot(t *testing.T) {
	for _, sub := range []string{"on", "off"} {
		node := &fakeAutoSecurityNode{}
		_, marks, err := runAutoSecurity(t, node, false, sub)
		if err == nil || !strings.Contains(err.Error(), "root") {
			t.Errorf("%s as a user: err = %v, want a refusal that names root", sub, err)
		}
		if len(node.applied) != 0 || marks != 0 {
			t.Errorf("%s as a user changed something", sub)
		}
	}
}

func TestAutoSecurityStatusChangesNothing(t *testing.T) {
	v, yes := 1, true
	node := &fakeAutoSecurityNode{status: autosecurity.Status{AutomaticUpdateUnitState: "runos_managed", GPUPresence: "absent", AutoUpdateCapability: 1, AutoUpdatePolicyVersion: &v, KernelPackagesExcluded: &yes, KernelExclusionForced: &yes}}
	out, marks, err := runAutoSecurity(t, node, false, "status", "--json")
	if err != nil {
		t.Fatalf("status: %v", err)
	}
	if len(node.applied) != 0 || marks != 0 || node.statusN != 1 {
		t.Errorf("status applied %v, marks %d, reads %d", node.applied, marks, node.statusN)
	}
	var got map[string]any
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("output %q: %v", out, err)
	}
	for _, k := range []string{"automaticUpdateUnitState", "autoUpdatePolicyVersion", "kernelPackagesExcluded", "kernelExclusionForced", "gpuPresence", "autoUpdateCapability"} {
		if _, ok := got[k]; !ok {
			t.Errorf("status has no field %s: %s", k, out)
		}
	}
	text, _, err := runAutoSecurity(t, node, false, "status")
	if err != nil || !strings.Contains(text, "runos_managed") || !strings.Contains(text, "absent") {
		t.Errorf("text status = %q, %v", text, err)
	}
}

// The command is registered under runos maintenance.
func TestAutoSecurityIsRegistered(t *testing.T) {
	root := newRootCmd(newFakePackageRunner())
	cmd, _, err := root.Find([]string{"auto-security", "status"})
	if err != nil || cmd.Name() != "status" {
		t.Errorf("runos maintenance auto-security status is not registered: %v", err)
	}
}
