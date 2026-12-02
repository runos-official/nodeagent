package uninstall

import (
	"context"
	"time"

	"github.com/runos-official/nodeagent/roslog"
	"github.com/runos-official/nodeagent/uc/autosecurity"
	"github.com/runos-official/nodeagent/uc/installstate"
)

// removeAutoSecurityPolicy runs the automatic security "off" path: it masks the
// five automatic package units and removes the RunOS policy files that carry
// an ownership line. The node then ends as a node that never had the policy.
func removeAutoSecurityPolicy() autosecurity.Reply {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	return autosecurity.SystemNode().Apply(ctx, autosecurity.Request{Enabled: false})
}

// uninstallWith runs off, then the node uninstall, then removes the
// incomplete install fact. Off is best-effort: a refusal or a failure is
// logged and the uninstall goes on, because the uninstall must not depend on
// the automatic update state. The fact is removed after every outcome of the
// uninstall, because it describes an install that the uninstall takes away. A
// node with no Kubernetes install still gets no "on".
func uninstallWith(off func() autosecurity.Reply, uninstall func(full bool) error, clearInstallFact func() error) error {
	reply := off()
	if reply.Result == autosecurity.ResultApplied {
		roslog.I("Removed the RunOS automatic security policy", "state", reply.AutomaticUpdateUnitState)
	} else {
		roslog.W("Could not remove the RunOS automatic security policy; the uninstall goes on", nil,
			"result", reply.Result, "reason", reply.Reason, "state", reply.AutomaticUpdateUnitState)
	}
	err := uninstall(true)
	if cerr := clearInstallFact(); cerr != nil {
		roslog.W("Could not remove the incomplete install record; the uninstall goes on", cerr,
			"path", installstate.IncompletePath)
	}
	return err
}
