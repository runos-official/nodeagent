package commons

import (
	"fmt"
	"strings"
	"time"

	"github.com/runos-official/nodeagent/backend"
	"github.com/runos-official/nodeagent/roslog"
)

const (
	// clusterMadeStatus is the status that the first control plane reports after `kubeadm init`.
	clusterMadeStatus = "CLUSTER_INITIALIZED"
	// installFailedStatus ends an install.
	installFailedStatus = "INSTALL_ERROR"
)

// Replaced in tests.
var (
	sendStatus       = backend.UpdateStatus
	pauseBeforeRetry = time.Sleep
	addNodeLog       = backend.AddNodelogStructured
)

// statusReporter sends the statuses of one install to Nodeward. Most of them are only news,
// and a lost one does no harm. Two of them decide something together: after a failed install
// Nodeward gives the first-node role to a waiting control plane, unless it knows that this
// node already made the cluster. So the reporter repeats that report, and it never reports the
// failure while that report is missing. Without a word about the failure the role stays here.
type statusReporter struct {
	made  bool // Nodeward has the report that the cluster was made
	owing bool // the cluster was made, and Nodeward does not have the report
}

func (r *statusReporter) report(status string) error {
	if strings.EqualFold(status, clusterMadeStatus) && !r.made {
		r.owing = true
		return r.repeatClusterMade()
	}
	if r.owing {
		if strings.EqualFold(status, installFailedStatus) {
			if err := r.repeatClusterMade(); err != nil {
				return fmt.Errorf("not reported, because Nodeward does not know yet that this node made the cluster, and it could let another node make a second one. Run `sudo runos install` again when Nodeward is reachable: %w", err)
			}
		} else {
			_ = r.sendClusterMade()
		}
	}
	return sendStatus(status)
}

func (r *statusReporter) sendClusterMade() error {
	if err := sendStatus(clusterMadeStatus); err != nil {
		return err
	}
	r.made, r.owing = true, false
	return nil
}

// repeatClusterMade waits as long as the question before the init does (confirmFirstNodeClaim).
// The install goes on after that, because the cluster exists.
func (r *statusReporter) repeatClusterMade() error {
	for attempt := 1; ; attempt++ {
		err := r.sendClusterMade()
		if err == nil || attempt == confirmClaimAttempts {
			return err
		}
		roslog.InstallWarning(fmt.Sprintf("Could not report the new cluster to Nodeward (attempt %d of %d): %v", attempt, confirmClaimAttempts, err))
		pauseBeforeRetry(confirmClaimInterval)
	}
}
