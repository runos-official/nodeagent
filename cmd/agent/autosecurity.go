package agent

import (
	"context"
	"time"

	"github.com/runos-official/nodeagent/agentstream"
	"github.com/runos-official/nodeagent/roslog"
	"github.com/runos-official/nodeagent/uc/autosecurity"
)

// The retry of the start check (finding 2172). A check that meets a running
// automatic install, a held apply lock or a node install that is not complete
// changes nothing, and no other path repairs the kernel exclusion of a node
// that stays runos_managed. So the check runs again each minute. An automatic
// install takes about ten minutes (docs/measurements), so six hours is far
// above any real run; the bound keeps a stuck unit or a failed node install
// from holding a goroutine for the life of the agent.
const (
	autoSecurityStartRetry    = time.Minute
	autoSecurityStartAttempts = 360
)

// runAutoSecurityStartCheck runs the automatic security start check. On a
// managed node the check probes the GPU again and rewrites the policy when
// the kernel exclusion must change. A Retryable reply runs the check again
// after wait, until the check passes, the bound ends, or wait reports that
// the agent stops. A rewrite asks for a patch facts report through the
// marker, which the reporter reads once it runs.
func runAutoSecurityStartCheck(ctx context.Context, check func(context.Context) (bool, autosecurity.Reply), mark func(), wait func(context.Context, time.Duration) bool) {
	for attempt := 1; ; attempt++ {
		changed, reply := check(ctx)
		if !reply.Retryable() {
			if changed {
				roslog.I("Automatic security start check rewrote the policy",
					"result", reply.Result, "reason", reply.Reason, "state", reply.AutomaticUpdateUnitState,
					"kernelPackagesExcluded", boolText(reply.KernelPackagesExcluded))
				mark()
			}
			return
		}
		if attempt >= autoSecurityStartAttempts {
			roslog.W("Automatic security start check gave up; the next agent start runs it again", nil,
				"reason", reply.Reason, "attempts", attempt)
			return
		}
		roslog.I("Automatic security start check deferred", "reason", reply.Reason, "retryIn", autoSecurityStartRetry.String())
		if !wait(ctx, autoSecurityStartRetry) {
			return
		}
	}
}

// startAutoSecurityCheck runs the start check in the background.
func startAutoSecurityCheck(ctx context.Context) {
	go runAutoSecurityStartCheck(ctx, autosecurity.SystemNode().StartCheck, agentstream.MarkNodePatchFactsAfterInstall, sleepCtx)
}

// sleepCtx waits d and reports true, or reports false when ctx ends first.
func sleepCtx(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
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
