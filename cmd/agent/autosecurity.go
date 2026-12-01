package agent

import (
	"context"

	"github.com/runos-official/nodeagent/agentstream"
	"github.com/runos-official/nodeagent/roslog"
	"github.com/runos-official/nodeagent/uc/autosecurity"
)

// runAutoSecurityStartCheck runs the automatic security start check once. On
// a managed node it probes the GPU again and rewrites the policy when the
// kernel exclusion must change. A rewrite asks for a patch facts report
// through the marker, which the reporter reads once it runs.
func runAutoSecurityStartCheck(ctx context.Context, check func(context.Context) (bool, autosecurity.Reply), mark func()) {
	changed, reply := check(ctx)
	if !changed {
		return
	}
	roslog.I("Automatic security start check rewrote the policy",
		"result", reply.Result, "reason", reply.Reason, "state", reply.AutomaticUpdateUnitState,
		"kernelPackagesExcluded", boolText(reply.KernelPackagesExcluded))
	mark()
}

// startAutoSecurityCheck runs the start check in the background.
func startAutoSecurityCheck(ctx context.Context) {
	go runAutoSecurityStartCheck(ctx, autosecurity.SystemNode().StartCheck, agentstream.MarkNodePatchFactsAfterInstall)
}

func boolText(b *bool) string {
	if b == nil {
		return "null"
	}
	if *b {
		return "true"
	}
	return "false"
}
