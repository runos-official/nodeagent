package agentstream

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"time"

	pb "github.com/runos-official/nodeagent/l2sec"
	"github.com/runos-official/nodeagent/roslog"
	"github.com/runos-official/nodeagent/uc/autosecurity"
)

const (
	// SetAutomaticSecurityUpdatesRequestType asks the agent to apply or remove
	// the RunOS automatic security policy (contract K2). The payload is
	// {"enabled": bool, "forceKernelExclusion"?: bool}.
	SetAutomaticSecurityUpdatesRequestType = "SET_AUTOMATIC_SECURITY_UPDATES"

	// SetAutomaticSecurityUpdatesResponseType carries the K2 reply:
	// {"result", "reason"?, "automaticUpdateUnitState", "kernelPackagesExcluded"}.
	SetAutomaticSecurityUpdatesResponseType = "SET_AUTOMATIC_SECURITY_UPDATES_RESULT"
)

// autoSecurityBound bounds the whole handler. Each command inside it has its
// own 20 second bound. The Conductor sender waits 120 seconds, so a reply
// always arrives within the sender's budget.
const autoSecurityBound = 60 * time.Second

// Seams of the handler. Tests replace them.
var (
	autoSecurityApplyPayload = func(ctx context.Context, raw []byte) (autosecurity.Reply, error) {
		return autosecurity.SystemNode().ApplyPayload(ctx, raw)
	}
	autoSecurityReport = RequestNodePatchFactsReport
)

// HandleSetAutomaticSecurityUpdates applies or removes the policy and replies
// with the K2 reply. The reply is not the proof of an apply: the patch facts
// record is. So every path, also a refusal and an undecodable payload, asks
// for one patch facts report in the background, and the reply does not wait
// for it.
//
// The handler returns a Go error (reply type ERROR) only when the payload is
// not base64 or not JSON.
func HandleSetAutomaticSecurityUpdates(instruction *pb.ToNodeAgent) (*pb.FromNodeAgent, error) {
	defer autoSecurityReport()

	raw, err := base64.StdEncoding.DecodeString(instruction.JsonB64)
	if err != nil {
		return nil, fmt.Errorf("the %s payload is not base64: %w", SetAutomaticSecurityUpdatesRequestType, err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), autoSecurityBound)
	defer cancel()
	reply, err := autoSecurityApplyPayload(ctx, raw)
	if err != nil {
		return nil, err
	}
	roslog.I("Automatic security updates instruction handled",
		"result", reply.Result, "reason", reply.Reason, "state", reply.AutomaticUpdateUnitState)

	body, err := json.Marshal(reply)
	if err != nil {
		return nil, err
	}
	return &pb.FromNodeAgent{
		JsonB64: base64.StdEncoding.EncodeToString(body),
		Type:    SetAutomaticSecurityUpdatesResponseType,
	}, nil
}
