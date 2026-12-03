package agentstream

import (
	"time"

	"github.com/google/uuid"
	"github.com/runos-official/nodeagent/commons"
	pb "github.com/runos-official/nodeagent/l2sec"
)

// Seams of the upgrade outcome record. Tests point the paths at a temporary
// folder.
var (
	upgradeOutcomeDir = commons.K8sUpgradeRecordDir
	upgradeLockPath   = "/run/runos/k8s-upgrade.lock"
	upgradeLockWait   = 10 * time.Second
	upgradeNewRunID   = uuid.NewString
)

const upgradeOutcomeName = "outcome.json"

func upgradeNodeK8s(instruction *pb.ToNodeAgent, progress *ProgressTagger, deliver func(*pb.FromNodeAgent)) (*pb.FromNodeAgent, error) {
	reply, err := handleUpgradeNodeK8s(instruction, progress)
	if deliver == nil || reply == nil {
		return reply, err
	}
	deliver(reply)
	return nil, err
}
