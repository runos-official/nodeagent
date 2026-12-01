package uninstall

import (
	"context"
	"time"

	"github.com/runos-official/nodeagent/roslog"
	"github.com/runos-official/nodeagent/uc/autosecurity"
)

// removeAutoSecurityPolicy runs the automatic security "off" path: it masks the
// five automatic package units and removes the RunOS policy files that carry
// an ownership line. The node then ends as a node that never had the policy.
func removeAutoSecurityPolicy() autosecurity.Reply {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	return autosecurity.SystemNode().Apply(ctx, autosecurity.Request{Enabled: false})
}

// uninstallWith runs off, then the node uninstall. Off is best-effort: a
// refusal or a failure is logged and the uninstall goes on, because the
// uninstall must not depend on the automatic update state.
func uninstallWith(off func() autosecurity.Reply, uninstall func(full bool) error) error {
	reply := off()
	if reply.Result == autosecurity.ResultApplied {
		roslog.I("Removed the RunOS automatic security policy", "state", reply.AutomaticUpdateUnitState)
	} else {
		roslog.W("Could not remove the RunOS automatic security policy; the uninstall goes on", nil,
			"result", reply.Result, "reason", reply.Reason, "state", reply.AutomaticUpdateUnitState)
	}
	return uninstall(true)
}
