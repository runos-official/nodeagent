package agentstream

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/google/uuid"
	"github.com/runos-official/nodeagent/commons"
	pb "github.com/runos-official/nodeagent/l2sec"
	"github.com/runos-official/nodeagent/roslog"
	"github.com/runos-official/nodeagent/uc/autosecurity"
	"gopkg.in/yaml.v3"
)

// Contract K10: the node keeps the outcome of each Kubernetes upgrade run in a
// record, so the result of a run whose reply never arrived is still known. The
// agent writes the record at the start (W1), at each step change (W2) and with
// the final result before it sends the reply (W3). It holds a lock from before
// W1 until after the send, so a reader can tell a run that is alive from a run
// that ended without W3. docs/maintenance.md states the protocol of a reader.

// Seams of the upgrade outcome record. Tests point the paths at a temporary
// folder.
var (
	upgradeOutcomeDir = commons.K8sUpgradeRecordDir
	upgradeLockPath   = "/run/runos/k8s-upgrade.lock"
	// upgradeLockWait outlasts a reader, which holds the lock for one read.
	upgradeLockWait = 10 * time.Second
	upgradeNewRunID = uuid.NewString
)

const (
	upgradeOutcomeName   = "outcome.json"
	upgradeOutcomeSchema = 1

	upgradeOutcomeRunning  = "running"
	upgradeOutcomeFinished = "finished"
)

// upgradeOutcome is the record. It has no field for a message, so no command
// output can reach it.
type upgradeOutcome struct {
	Schema        int    `json:"schema"`
	RunID         string `json:"runId"`
	TargetVersion string `json:"targetVersion"`
	IsFirstCp     bool   `json:"isFirstCp"`
	StartedAt     string `json:"startedAt"`
	State         string `json:"state"`
	// Step is the step that runs now, or the last step that started.
	Step string `json:"step"`
	// EtcdImageAtStart is the image of the etcd static pod before the run
	// changed anything.
	EtcdImageAtStart string `json:"etcdImageAtStart,omitempty"`
	// Set only with state finished.
	*upgradeOutcomeResult
}

// upgradeOutcomeResult is the part of a finished record. Each value is the value
// of the reply, and an empty optional value has no name.
type upgradeOutcomeResult struct {
	FinishedAt         string              `json:"finishedAt"`
	Success            bool                `json:"success"`
	ChangesMade        bool                `json:"changesMade"`
	FailedStep         string              `json:"failedStep,omitempty"`
	Reason             string              `json:"reason,omitempty"`
	KubeadmBackupDir   string              `json:"kubeadmBackupDir,omitempty"`
	PreUpgradeSnapshot *preUpgradeSnapshot `json:"preUpgradeSnapshot,omitempty"`
	PreviousVersion    string              `json:"previousVersion,omitempty"`
	NewVersion         string              `json:"newVersion,omitempty"`
}

func upgradeTimestamp(t time.Time) string {
	return t.UTC().Truncate(time.Second).Format(time.RFC3339)
}

func upgradeOutcomePath() string {
	return filepath.Join(upgradeOutcomeDir, upgradeOutcomeName)
}

// writeUpgradeOutcome replaces the record atomically, in a folder of mode 0700.
func writeUpgradeOutcome(record upgradeOutcome) error {
	// A missing parent gets the usual mode: other RunOS files live in it.
	if err := os.MkdirAll(filepath.Dir(upgradeOutcomeDir), 0o755); err != nil {
		return err
	}
	if err := os.MkdirAll(upgradeOutcomeDir, 0o700); err != nil {
		return err
	}
	if err := os.Chmod(upgradeOutcomeDir, 0o700); err != nil {
		return err
	}
	data, err := json.Marshal(record)
	if err != nil {
		return err
	}
	return upgradeWriteAtomic(upgradeOutcomePath(), append(data, '\n'), 0o600)
}

// clearOutcomeStaging removes the temporary files of a write that the process
// did not finish. Only the holder of the upgrade lock calls it.
func clearOutcomeStaging() {
	tmps, _ := filepath.Glob(filepath.Join(upgradeOutcomeDir, "."+upgradeOutcomeName+".*.tmp"))
	for _, p := range tmps {
		_ = os.Remove(p)
	}
}

// lockUpgradeRun takes the upgrade lock. It waits at most upgradeLockWait. The
// kernel frees the lock when the agent process ends, and no command of the
// upgrade inherits it, because Go opens files close-on-exec.
func lockUpgradeRun() (release func(), err error) {
	return autosecurity.NewFileLock(upgradeLockPath, upgradeLockWait)(context.Background())
}

// refuseWithoutLock is the reply of an upgrade that could not take the lock. It
// ran no command, and it must not touch the record of another run.
func (r *upgradeRun) refuseWithoutLock(err error) *pb.FromNodeAgent {
	if errors.Is(err, autosecurity.ErrBusy) {
		return r.failWithReason(upgradeReasonAlreadyRunning,
			"refusing the upgrade: another upgrade of this node holds the lock %s (waited %s); nothing changed",
			upgradeLockPath, upgradeLockWait)
	}
	return r.failWithReason(upgradeReasonOutcomeRecordFailed,
		"refusing the upgrade: cannot use the upgrade lock %s: %v; nothing changed", upgradeLockPath, err)
}

// startRecord is W1: a new run, written before the first command.
func (r *upgradeRun) startRecord(req upgradeNodeK8sRequest) error {
	r.record = &upgradeOutcome{
		Schema:           upgradeOutcomeSchema,
		RunID:            upgradeNewRunID(),
		TargetVersion:    req.TargetKubernetesVersion,
		IsFirstCp:        req.IsFirstCp,
		StartedAt:        upgradeTimestamp(r.start),
		State:            upgradeOutcomeRunning,
		Step:             r.step,
		EtcdImageAtStart: etcdImageAtStart(),
	}
	clearOutcomeStaging()
	return writeUpgradeOutcome(*r.record)
}

// writeRecordStep is W2: the record of this run at step.
func (r *upgradeRun) writeRecordStep(step string) error {
	if r.record == nil {
		return nil
	}
	next := *r.record
	next.Step = step
	return writeUpgradeOutcome(next)
}

// finishRecord is W3: the result of the run, taken from the reply itself, so the
// record and the reply cannot differ.
func (r *upgradeRun) finishRecord(reply *pb.FromNodeAgent) {
	if r.record == nil {
		return
	}
	var body upgradeNodeK8sResponse
	data, err := base64.StdEncoding.DecodeString(reply.JsonB64)
	if err == nil {
		err = json.Unmarshal(data, &body)
	}
	if err == nil {
		next := *r.record
		next.State, next.Step = upgradeOutcomeFinished, r.step
		next.upgradeOutcomeResult = &upgradeOutcomeResult{
			FinishedAt:         upgradeTimestamp(upgradeNow()),
			Success:            body.Success,
			ChangesMade:        body.ChangesMade,
			FailedStep:         body.FailedStep,
			Reason:             body.Reason,
			KubeadmBackupDir:   body.KubeadmBackupDir,
			PreUpgradeSnapshot: body.PreUpgradeSnapshot,
			PreviousVersion:    body.PreviousVersion,
			NewVersion:         body.NewVersion,
		}
		err = writeUpgradeOutcome(next)
	}
	if err != nil {
		r.warnRecord("the result", err)
	}
}

// warnRecord reports a failed write that does not stop the upgrade.
func (r *upgradeRun) warnRecord(what string, err error) {
	sendUpgradeLog(r.progress, fmt.Sprintf("cannot write %s to the upgrade outcome record %s: %v",
		what, upgradeOutcomePath(), err), 2)
}

// etcdImageAtStart returns the image of the local etcd static pod, or "" when
// the node has no etcd manifest or the image cannot be read from it. It is the
// proof of the etcd version before the run, which no later file gives.
func etcdImageAtStart() string {
	image, err := readEtcdImage(upgradeEtcdManifest)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		roslog.I("upgrade: no etcd manifest, the outcome record has no etcd image", "path", upgradeEtcdManifest)
	case err != nil:
		roslog.W("upgrade: cannot read the etcd image, the outcome record has none", err, "path", upgradeEtcdManifest)
	}
	return image
}

// readEtcdImage reads the image of the container named etcd from a static pod
// manifest.
func readEtcdImage(path string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	var pod struct {
		Spec struct {
			Containers []struct {
				Name  string `yaml:"name"`
				Image string `yaml:"image"`
			} `yaml:"containers"`
		} `yaml:"spec"`
	}
	if err := yaml.Unmarshal(data, &pod); err != nil {
		return "", err
	}
	for _, c := range pod.Spec.Containers {
		if c.Name == "etcd" && c.Image != "" {
			return c.Image, nil
		}
	}
	return "", errors.New("the manifest has no container named etcd with an image")
}
