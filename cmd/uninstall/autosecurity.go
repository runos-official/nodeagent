package uninstall

import (
	"context"
	"strings"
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
// the automatic update state. The fact describes an install that the uninstall
// takes away, so it is removed once the Kubernetes files are gone, whatever
// else failed: a node with no Kubernetes install gets no "on". It stays while
// a kubeconfig remains, because the fact is then what refuses the "on".
//
// Off changes nothing while an automatic update installs packages. The uninstall
// waits for that update, so off then runs a second time after it (FCR 4063).
func uninstallWith(off func() autosecurity.Reply, uninstall func(full bool) error, kubernetesFilesRemain func() bool, clearInstallFact func() error) error {
	reply := off()
	logOff(reply)
	err := uninstall(true)
	if reply.Result == autosecurity.ResultFailed && strings.HasPrefix(reply.Reason, autosecurity.ReasonInstallRunning+":") {
		logOff(off())
	}
	if kubernetesFilesRemain() {
		roslog.W("Kubernetes files remain on the node; the incomplete install record stays, if there is one", nil,
			"path", installstate.IncompletePath)
		return err
	}
	if cerr := clearInstallFact(); cerr != nil {
		roslog.W("Could not remove the incomplete install record; the uninstall goes on", cerr,
			"path", installstate.IncompletePath)
	}
	return err
}

func logOff(reply autosecurity.Reply) {
	if reply.Result == autosecurity.ResultApplied {
		roslog.I("Removed the RunOS automatic security policy", "state", reply.AutomaticUpdateUnitState)
		return
	}
	roslog.W("Could not remove the RunOS automatic security policy; the uninstall goes on", nil,
		"result", reply.Result, "reason", reply.Reason, "state", reply.AutomaticUpdateUnitState)
}
