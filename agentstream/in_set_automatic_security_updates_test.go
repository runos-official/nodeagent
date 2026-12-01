package agentstream

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"testing"
	"time"

	pb "github.com/runos-official/nodeagent/l2sec"
	"github.com/runos-official/nodeagent/uc/autosecurity"
)

// fakeAutoSecurity replaces the apply and the report request of the handler.
func fakeAutoSecurity(t *testing.T, reply autosecurity.Reply, err error) (*int, *[]byte, *time.Duration) {
	t.Helper()
	reports := 0
	var got []byte
	var bound time.Duration
	oldApply, oldReport := autoSecurityApplyPayload, autoSecurityReport
	autoSecurityApplyPayload = func(ctx context.Context, raw []byte) (autosecurity.Reply, error) {
		got = raw
		if dl, ok := ctx.Deadline(); ok {
			bound = time.Until(dl)
		}
		return reply, err
	}
	autoSecurityReport = func() { reports++ }
	t.Cleanup(func() { autoSecurityApplyPayload, autoSecurityReport = oldApply, oldReport })
	return &reports, &got, &bound
}

func autoSecurityInstruction(payload string) *pb.ToNodeAgent {
	return &pb.ToNodeAgent{
		Type:    SetAutomaticSecurityUpdatesRequestType,
		JsonB64: base64.StdEncoding.EncodeToString([]byte(payload)),
		Tag:     "tag-1",
	}
}

// T11. The switch routes the new type; each of the three results comes back
// as a K2 reply; every path asks for exactly one patch-facts report; the
// handler bound is 60 seconds.
func TestSetAutomaticSecurityUpdatesIsRouted(t *testing.T) {
	excluded := false
	for _, want := range []autosecurity.Reply{
		{Result: autosecurity.ResultApplied, AutomaticUpdateUnitState: "runos_managed", KernelPackagesExcluded: &excluded},
		{Result: autosecurity.ResultRefused, AutomaticUpdateUnitState: "enabled_outside_runos"},
		{Result: autosecurity.ResultFailed, Reason: "effective_config_mismatch: x", AutomaticUpdateUnitState: "masked"},
	} {
		t.Run(want.Result, func(t *testing.T) {
			reports, got, bound := fakeAutoSecurity(t, want, nil)
			resp := handleInstructionWithSend(autoSecurityInstruction(`{"enabled":true}`), nil)
			if resp.Type != SetAutomaticSecurityUpdatesResponseType {
				t.Fatalf("type = %q (%s), want %q", resp.Type, resp.JsonB64, SetAutomaticSecurityUpdatesResponseType)
			}
			if resp.Tag != "tag-1" {
				t.Errorf("tag = %q", resp.Tag)
			}
			if string(*got) != `{"enabled":true}` {
				t.Errorf("the apply got %q", *got)
			}
			raw, err := base64.StdEncoding.DecodeString(resp.JsonB64)
			if err != nil {
				t.Fatal(err)
			}
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(raw, &fields); err != nil {
				t.Fatal(err)
			}
			for _, k := range []string{"result", "automaticUpdateUnitState", "kernelPackagesExcluded"} {
				if _, ok := fields[k]; !ok {
					t.Errorf("the reply has no field %s: %s", k, raw)
				}
			}
			var back autosecurity.Reply
			if err := json.Unmarshal(raw, &back); err != nil || back.Result != want.Result || back.Reason != want.Reason {
				t.Errorf("reply = %s, want %+v", raw, want)
			}
			if *reports != 1 {
				t.Errorf("reports = %d, want 1", *reports)
			}
			if *bound <= 50*time.Second || *bound > 60*time.Second {
				t.Errorf("the handler bound is %s, want 60s", *bound)
			}
		})
	}
}

// A payload that is not JSON is the one Go error (reply type ERROR), and it
// still asks for one report.
func TestSetAutomaticSecurityUpdatesNotJSON(t *testing.T) {
	reports, _, _ := fakeAutoSecurity(t, autosecurity.Reply{}, errors.New("the payload is not JSON"))
	resp := handleInstructionWithSend(autoSecurityInstruction(`enabled`), nil)
	if resp.Type != "ERROR" {
		t.Errorf("type = %q, want ERROR", resp.Type)
	}
	if *reports != 1 {
		t.Errorf("reports = %d, want 1", *reports)
	}

	reports, _, _ = fakeAutoSecurity(t, autosecurity.Reply{}, nil)
	resp = handleInstructionWithSend(&pb.ToNodeAgent{Type: SetAutomaticSecurityUpdatesRequestType, JsonB64: "%%%", Tag: "t"}, nil)
	if resp.Type != "ERROR" {
		t.Errorf("bad base64: type = %q, want ERROR", resp.Type)
	}
	if *reports != 1 {
		t.Errorf("bad base64: reports = %d, want 1", *reports)
	}
}

// An agent without the handler answers with this exact text, which the
// Conductor sender reads as agent_too_old.
func TestUnknownInstructionText(t *testing.T) {
	resp := handleInstructionWithSend(&pb.ToNodeAgent{Type: "SET_SOMETHING_ELSE", Tag: "t"}, nil)
	if resp.Type != "ERROR" || resp.JsonB64 != "unknown instruction type: SET_SOMETHING_ELSE" {
		t.Errorf("reply = %q %q", resp.Type, resp.JsonB64)
	}
}
