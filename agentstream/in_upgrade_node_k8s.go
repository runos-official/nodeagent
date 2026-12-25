package agentstream

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/runos-official/nodeagent/commons"
	pb "github.com/runos-official/nodeagent/l2sec"
	"github.com/runos-official/nodeagent/roslog"
)

const (
	// UpgradeNodeK8sRequestType is the instruction type that upgrades Kubernetes on this node.
	UpgradeNodeK8sRequestType = "UPGRADE_NODE_K8S"
	// UpgradeNodeK8sResponseType is the response type for a node Kubernetes upgrade.
	UpgradeNodeK8sResponseType = "UPGRADE_NODE_K8S_RESPONSE"
	// UpgradeNodeK8sLogType is the message type carrying streamed upgrade log lines.
	UpgradeNodeK8sLogType = "UpgradeNodeK8sLog"
)

// Command runners for the upgrade. Tests replace them. upgradeRunShell is
// only for constant commands and for apt-get, which keeps its hang retry; every
// request value it carries is validated and quoted. Everything else runs
// without a shell. A package command that takes a package lock runs through
// upgradePackageShell, which waits for the lock on upgradeNow, upgradeSleep
// and upgradeLockProbe.
var (
	upgradeRunShell   = commons.ExecuteCommandGetResponse2
	upgradeRunArgv    = commons.ExecuteArgvGetResponse
	upgradeStreamArgv = commons.ExecuteArgvStreaming
	upgradeWriteFile  = os.WriteFile
	upgradeHostname   = commons.GetHostname
	upgradeSleep      = time.Sleep
	upgradeNow        = time.Now
	upgradeLockProbe  = commons.PackageLockHeld
)

// kubernetesAptSourcePath is the apt source list the upgrade writes.
const kubernetesAptSourcePath = "/etc/apt/sources.list.d/kubernetes.list"

type upgradeNodeK8sRequest struct {
	TargetKubernetesVersion string `json:"targetKubernetesVersion"`
	TargetContainerdVersion string `json:"targetContainerdVersion"`
	TargetHelmVersion       string `json:"targetHelmVersion"`
	KubeRepoVersion         string `json:"kubeRepoVersion"`
	IsFirstCp               bool   `json:"isFirstCp"`
}

// The reasons of a failed upgrade. Every other failure sends no reason.
const (
	// upgradeReasonPackageLockTimeout: another process held the package lock
	// for longer than commons.PackageLockCeiling.
	upgradeReasonPackageLockTimeout = "package_lock_timeout"
	// upgradeReasonAlreadyRunning: another upgrade of this node holds the
	// upgrade lock.
	upgradeReasonAlreadyRunning = "upgrade_already_running"
	// upgradeReasonOutcomeRecordFailed: the upgrade lock cannot be used, or the
	// outcome record cannot be written where the run must not go on without it.
	upgradeReasonOutcomeRecordFailed = "outcome_record_failed"
)

type upgradeNodeK8sResponse struct {
	Success         bool   `json:"success"`
	Message         string `json:"message"`
	PreviousVersion string `json:"previousVersion"`
	NewVersion      string `json:"newVersion"`
	Reason          string `json:"reason,omitempty"`

	FailedStep         string              `json:"failedStep,omitempty"`
	ChangesMade        bool                `json:"changesMade"`
	KubeadmBackupDir   string              `json:"kubeadmBackupDir,omitempty"`
	PreUpgradeSnapshot *preUpgradeSnapshot `json:"preUpgradeSnapshot,omitempty"`
}

type upgradeNodeK8sLog struct {
	Message  string `json:"message"`
	Severity int    `json:"severity"`
}

// HandleUpgradeNodeK8s performs an in-place Kubernetes upgrade on this node.
// It trusts the caller (Conductor) to have already verified cluster health and
// drained / cordoned the node as appropriate — this handler only executes the
// local upgrade work.
func HandleUpgradeNodeK8s(instruction *pb.ToNodeAgent) (*pb.FromNodeAgent, error) {
	return handleUpgradeNodeK8s(instruction, NewProgressTagger(instruction))
}

func handleUpgradeNodeK8s(instruction *pb.ToNodeAgent, progress *ProgressTagger) (*pb.FromNodeAgent, error) {
	return upgradeNodeK8s(instruction, progress, nil)
}

// upgradeNodeK8s runs one upgrade. deliver, when set, sends the reply of an
// accepted instruction while the run still holds the upgrade lock, and the
// function then returns no reply. The reply of a payload that is not accepted
// is always returned.
func upgradeNodeK8s(instruction *pb.ToNodeAgent, progress *ProgressTagger, deliver func(*pb.FromNodeAgent)) (result *pb.FromNodeAgent, _ error) {
	roslog.I("Executing HandleUpgradeNodeK8s")
	run := &upgradeRun{progress: progress, tag: instruction.Tag, start: upgradeNow(), step: upgradeStepPreflight}

	jsonData, err := base64.StdEncoding.DecodeString(instruction.JsonB64)
	if err != nil {
		return run.fail("failed to decode payload: %v", err), nil
	}

	var req upgradeNodeK8sRequest
	if err := json.Unmarshal(jsonData, &req); err != nil {
		return run.fail("failed to parse payload: %v", err), nil
	}
	// Refuse a malformed version before any command runs. Each value goes into
	// a command that runs as root.
	if err := validateUpgradeNodeK8sRequest(req); err != nil {
		return run.fail("refusing the upgrade: %v", err), nil
	}
	// One upgrade at a time, and a reader of the outcome record can see that
	// this run is alive (contract K10).
	release, err := lockUpgradeRun()
	if err != nil {
		reply := run.refuseWithoutLock(err)
		if deliver == nil {
			return reply, nil
		}
		deliver(reply)
		return nil, nil
	}
	// The run starts here. A folder that the holder before it wrote during the
	// wait is not of this run.
	run.start = upgradeNow()
	// The first deferred function, so it runs after every other one: the final
	// write of the record, then the reply, then the lock. After a panic there is
	// no reply, the record stays at running, and only the lock is released.
	defer func() {
		defer release()
		if result == nil {
			return
		}
		run.finishRecord(result)
		if deliver != nil {
			deliver(result)
			result = nil
		}
	}()
	// The upgrade can change package state on success or on any later failure.
	// Collect fresh facts after every accepted upgrade instruction.
	defer TriggerNodePatchFactsReport()

	if err := run.startRecord(req); err != nil {
		return run.failWithReason(upgradeReasonOutcomeRecordFailed,
			"cannot write the upgrade outcome record %s: %v; the upgrade stops before any change", upgradeOutcomePath(), err), nil
	}

	previous := getCurrentKubeletVersion()
	run.previous = previous
	sendUpgradeLog(progress, fmt.Sprintf("Starting K8s upgrade %s → %s (isFirstCp=%t)",
		previous, req.TargetKubernetesVersion, req.IsFirstCp), 1)

	hostname, err := upgradeHostname()
	if err != nil {
		return run.fail("failed to get hostname: %v", err), nil
	}

	// Pre-flight: confirm pkgs.k8s.io is reachable BEFORE we touch any system
	// state. Omitting -f means curl returns success for any HTTP response (even a
	// 404) and fails only on DNS / TLS / connection problems, so this isolates a
	// connectivity fault. The retry absorbs the common "DNS not yet up after
	// un-cordon" race; if it still fails we abort loud and obvious with no changes
	// made, rather than dying half-way through repo configuration.
	sendUpgradeLog(progress, "Pre-flight: verifying pkgs.k8s.io is reachable before making changes", 1)
	if out, err := runNetworkCommandWithRetry(progress, "pkgs.k8s.io reachability", func() (string, error) {
		return upgradeRunArgv("curl", "-sS", "-o", "/dev/null", "https://pkgs.k8s.io")
	}); err != nil {
		return run.fail("pre-flight connectivity check failed: %s (aborting before any changes) (%s)",
			classifyNetworkError(out, err), tailOutput(out, 500)), nil
	}

	// The package steps release and restore holds, and the retry rule reads the
	// installed kubeadm. All of that needs a package database that dpkg can read
	// (FCR 3039). The package dpkg is on every node, so any failure is a fault.
	// A package run beside this one can take a file away under the read, so one
	// failure is read again.
	readDatabase := func() (string, error) {
		return upgradeRunArgv("dpkg-query", "-W", "-f=${db:Status-Status}", "dpkg")
	}
	out, err := readDatabase()
	if err != nil {
		upgradeSleep(3 * time.Second)
		out, err = readDatabase()
	}
	if err != nil {
		return run.fail("the package database of this node cannot be read: %v (%s). The upgrade stops before any change. "+
			"The text above names the file that dpkg cannot read. Repair or restore that file on the node: dpkg keeps an "+
			"older copy of its status in /var/lib/dpkg/status-old and in /var/backups. Then start the upgrade again", err, tailOutput(out, 500)), nil
	}

	// The snapshot section (contract K7, ruling R17): on a control plane, keep
	// or take a verified etcd snapshot before the first change. Nothing below
	// runs when it fails.
	run.at(upgradeStepSnapshot)
	if err := run.snapshotSection(req.TargetKubernetesVersion, req.IsFirstCp); err != nil {
		return run.fail("%v", err), nil
	}

	run.at(upgradeStepRepo)
	sendUpgradeLog(progress, fmt.Sprintf("Configuring K8s apt repo for %s", req.KubeRepoVersion), 1)
	if out, err := upgradeRunArgv("mkdir", "-p", "/etc/apt/keyrings"); err != nil {
		return run.fail("mkdir keyrings failed: %v (%s)", err, tailOutput(out, 500)), nil
	}
	// Fetch the key to a temp file (with retry), THEN dearmor it as a separate
	// step. The original single `curl ... | gpg` pipe reported gpg's exit code (2)
	// and "no valid OpenPGP data" while burying curl's real "could not resolve
	// host", and a single transient failure aborted the whole upgrade. Splitting
	// the steps lets us retry only the network fetch and report the true cause.
	keyURL := fmt.Sprintf("https://pkgs.k8s.io/core:/stable:/%s/deb/Release.key", req.KubeRepoVersion)
	if out, err := runNetworkCommandWithRetry(progress, "apt keyring fetch", func() (string, error) {
		return upgradeRunArgv("curl", "-fsSL", keyURL, "-o", "/tmp/kubernetes-release.key")
	}); err != nil {
		return run.fail("apt keyring fetch failed: %s (%s)", classifyNetworkError(out, err), tailOutput(out, 500)), nil
	}
	if out, err := upgradeRunArgv("gpg", "--batch", "--yes", "--dearmor",
		"-o", "/etc/apt/keyrings/kubernetes-apt-keyring.gpg", "/tmp/kubernetes-release.key"); err != nil {
		return run.fail("apt keyring dearmor failed: %s (%s)", classifyNetworkError(out, err), tailOutput(out, 500)), nil
	}
	// Go writes the source list; the old `echo ... > file` needed a shell.
	source := fmt.Sprintf(
		"deb [signed-by=/etc/apt/keyrings/kubernetes-apt-keyring.gpg] https://pkgs.k8s.io/core:/stable:/%s/deb/ /\n",
		req.KubeRepoVersion)
	if err := upgradeWriteFile(kubernetesAptSourcePath, []byte(source), 0o644); err != nil {
		return run.fail("writing kubernetes.list failed: %v", err), nil
	}
	if out, err := upgradePackageShell(progress, commons.AptGetShell("update")); err != nil {
		return run.failPackageStep("apt-get update", err, out), nil
	}

	run.at(upgradeStepKubeadmPackage)
	// The node install holds containerd, cri-tools and kubernetes-cni (FCR 933),
	// so a plain apt-get upgrade cannot move them. This upgrade is the explicit
	// operation that may: release them for the package steps below and hold them
	// again afterwards, on success and on every failure path.
	runtimeHeld := false
	holdRuntime := func() error {
		if runtimeHeld {
			return nil
		}
		out, err := upgradePackageShell(progress, commons.AptMarkPresentCommand("hold", commons.UpgradeMovedPackages))
		if err != nil {
			return &upgradePackageStepError{step: "apt-mark hold runtime packages", err: err, out: out}
		}
		runtimeHeld = true
		return nil
	}
	// Safety net: a failure anywhere below must not leave the runtime packages
	// open to a later apt-get upgrade. The result of the upgrade is already
	// decided, so a failure here is only logged. It is registered before the
	// unhold, because the unhold loop stops at the first failing package and
	// can leave the packages before it released.
	defer func() {
		if err := holdRuntime(); err != nil {
			sendUpgradeLog(progress, err.Error(), 3)
		}
	}()

	sendUpgradeLog(progress, "Releasing the apt hold on containerd, cri-tools and kubernetes-cni for the upgrade", 1)
	if out, err := upgradePackageShell(progress, commons.AptMarkPresentCommand("unhold", commons.UpgradeMovedPackages)); err != nil {
		return run.failPackageStep("apt-mark unhold runtime packages", err, out), nil
	}

	// The same safety net for kubeadm, kubelet and kubectl (finding 403). The
	// steps below release them one by one and hold each again after its
	// install, but a failed install returned before that hold and left the
	// package open to a plain apt-get upgrade. trioHeld turns true once both
	// in-line holds succeeded; before that, every return holds all three
	// again. A hold of a held package changes nothing. The list comes from the
	// one package table.
	trioHeld := false
	defer func() {
		if trioHeld {
			return
		}
		out, err := upgradePackageShell(progress, commons.AptMarkPresentCommand("hold", commons.KubernetesHeldPackages))
		if err == nil {
			return
		}
		msg := fmt.Sprintf("apt-mark hold kubeadm kubelet kubectl failed: %v (%s)", err, tailOutput(out, 500))
		sendUpgradeLog(progress, msg, 3)
		result = appendUpgradeFailureNote(result, "kubeadm, kubelet and kubectl may be unheld: "+msg)
	}()

	sendUpgradeLog(progress, fmt.Sprintf("Installing kubeadm %s", req.TargetKubernetesVersion), 1)
	if out, err := upgradePackageShell(progress, "apt-mark unhold kubeadm"); err != nil {
		return run.failPackageStep("apt-mark unhold kubeadm", err, out), nil
	}
	kubeadmCmd := commons.AptGetShell("install -y " + shellQuote("kubeadm="+req.TargetKubernetesVersion+"-*"))
	if out, err := upgradePackageShell(progress, kubeadmCmd); err != nil {
		return run.failPackageStep("kubeadm install", err, out), nil
	}
	if out, err := upgradePackageShell(progress, "apt-mark hold kubeadm"); err != nil {
		return run.failPackageStep("apt-mark hold kubeadm", err, out), nil
	}

	// The outcome record names the kubeadm step first, and kubeadm does not
	// start without it: a run that ends without a reply is read from the record,
	// and the snapshot facts must not claim a kubeadm that never ran.
	if err := run.enterRecorded(upgradeStepKubeadmUpgrade); err != nil {
		return run.failWithReason(upgradeReasonOutcomeRecordFailed,
			"cannot write the step %s to the upgrade outcome record %s: %v; kubeadm did not start",
			upgradeStepKubeadmUpgrade, upgradeOutcomePath(), err), nil
	}
	// Record that this attempt reached kubeadm before kubeadm starts. A retry
	// of the same upgrade then keeps the snapshot (amendment A2). With the flag
	// still false a retry would replace the snapshot, which is correct only
	// while kubeadm has not run, so a failed write stops here.
	if err := run.markFacts(func(f *preUpgradeFacts) { f.ReachedKubeadmUpgrade = true }); err != nil {
		return run.fail("cannot record the kubeadm step in %s: %v; kubeadm did not start", run.factsPath, err), nil
	}

	forwardKubeadmProgress := func(line string) {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "[") || strings.Contains(trimmed, "SUCCESS!") {
			sendUpgradeLog(progress, trimmed, 1)
		}
	}

	if req.IsFirstCp {
		upgradeCmd := fmt.Sprintf("kubeadm upgrade apply v%s --yes", req.TargetKubernetesVersion)
		sendUpgradeLog(progress, "Running kubeadm upgrade apply", 1)
		out, err := upgradeStreamArgv(forwardKubeadmProgress, "kubeadm", "upgrade", "apply", "v"+req.TargetKubernetesVersion, "--yes")
		if err != nil {
			// `kubeadm upgrade apply` can exit non-zero due to transient gRPC disruption
			// while it's restarting its own control-plane static pods — even though the
			// upgrade has in fact been applied. Verify actual server version before
			// treating this as a failure.
			sendUpgradeLog(progress, fmt.Sprintf("%s exited non-zero (%v); verifying cluster state", upgradeCmd, err), 2)
			if !verifyServerAtVersion(req.TargetKubernetesVersion, 2*time.Minute) {
				return run.fail("%s failed: %v (%s)", upgradeCmd, err, tailOutput(out, 500)), nil
			}
			sendUpgradeLog(progress, "Control plane reached target version despite kubeadm exit error; continuing", 1)
		}
	} else {
		upgradeCmd := "kubeadm upgrade node"
		sendUpgradeLog(progress, "Running kubeadm upgrade node", 1)
		if out, err := upgradeStreamArgv(forwardKubeadmProgress, "kubeadm", "upgrade", "node"); err != nil {
			return run.fail("%s failed: %v (%s)", upgradeCmd, err, tailOutput(out, 500)), nil
		}
	}

	run.at(upgradeStepKubeletPackage)
	sendUpgradeLog(progress, fmt.Sprintf("Installing kubelet and kubectl %s", req.TargetKubernetesVersion), 1)
	if out, err := upgradePackageShell(progress, "apt-mark unhold kubelet kubectl"); err != nil {
		return run.failPackageStep("apt-mark unhold kubelet kubectl", err, out), nil
	}
	kubeletCmd := commons.AptGetShell("install -y " + shellQuote("kubelet="+req.TargetKubernetesVersion+"-*") +
		" " + shellQuote("kubectl="+req.TargetKubernetesVersion+"-*"))
	if out, err := upgradePackageShell(progress, kubeletCmd); err != nil {
		return run.failPackageStep("kubelet/kubectl install", err, out), nil
	}
	if out, err := upgradePackageShell(progress, "apt-mark hold kubelet kubectl"); err != nil {
		return run.failPackageStep("apt-mark hold kubelet kubectl", err, out), nil
	}
	trioHeld = true

	run.at(upgradeStepContainerd)
	currentContainerd := getCurrentContainerdVersion()
	if containerdNeedsInstall(currentContainerd, req.TargetContainerdVersion) {
		sendUpgradeLog(progress, fmt.Sprintf("Upgrading containerd %s → %s", currentContainerd, req.TargetContainerdVersion), 1)
		cmd := commons.AptGetShell("install -y " + shellQuote("containerd="+req.TargetContainerdVersion+"-*"))
		if out, err := upgradePackageShell(progress, cmd); err != nil {
			return run.failPackageStep("containerd upgrade", err, out), nil
		}
	} else {
		sendUpgradeLog(progress, fmt.Sprintf("containerd already at %s", req.TargetContainerdVersion), 1)
	}
	if err := holdRuntime(); err != nil {
		var stepErr *upgradePackageStepError
		if errors.As(err, &stepErr) {
			return run.failPackageStep(stepErr.step, stepErr.err, stepErr.out), nil
		}
		return run.fail("%v", err), nil
	}

	run.at(upgradeStepHelm)

	currentHelm := getCurrentHelmVersion()
	if currentHelm != req.TargetHelmVersion {
		sendUpgradeLog(progress, fmt.Sprintf("Upgrading helm %s → %s", currentHelm, req.TargetHelmVersion), 1)
		// The pipe needs a shell. The version is validated and quoted.
		cmd := "curl -fsSL https://raw.githubusercontent.com/helm/helm/main/scripts/get-helm-3 | DESIRED_VERSION=" +
			shellQuote("v"+req.TargetHelmVersion) + " bash"
		if out, err := runNetworkCommandWithRetry(progress, "helm install", func() (string, error) {
			return upgradeRunShell(cmd)
		}); err != nil {
			return run.fail("helm upgrade failed: %s (%s)", classifyNetworkError(out, err), tailOutput(out, 500)), nil
		}
	} else {
		sendUpgradeLog(progress, fmt.Sprintf("helm already at %s", req.TargetHelmVersion), 1)
	}

	run.at(upgradeStepKubeletRestart)
	sendUpgradeLog(progress, "Reloading systemd and restarting kubelet", 1)
	if out, err := upgradeRunShell("systemctl daemon-reload && systemctl restart kubelet"); err != nil {
		return run.fail("kubelet restart failed: %v (%s)", err, tailOutput(out, 500)), nil
	}

	run.at(upgradeStepReadyWait)
	sendUpgradeLog(progress, "Waiting for node to report target kubelet version and Ready", 1)
	if err := waitForNodeAtVersion(hostname, req.TargetKubernetesVersion, 5*time.Minute); err != nil {
		return run.fail("%v", err), nil
	}

	// The snapshot now belongs to a completed upgrade. A failed write changes
	// no answer of the keep rule, so the upgrade still reports success.
	if err := run.markFacts(func(f *preUpgradeFacts) { f.UpgradeCompleted = true }); err != nil {
		sendUpgradeLog(progress, fmt.Sprintf("cannot record the completed upgrade in %s: %v", run.factsPath, err), 2)
	}
	sendUpgradeLog(progress, fmt.Sprintf("Upgrade completed successfully: %s → %s", previous, req.TargetKubernetesVersion), 1)
	return run.reply(upgradeNodeK8sResponse{Success: true, Message: "Upgrade completed successfully",
		NewVersion: req.TargetKubernetesVersion}), nil
}

// networkRetryDelays is the backoff schedule for outbound-network steps during
// an upgrade (the apt keyring fetch and the helm install). A momentary DNS or
// connectivity blip (common right after a node is un-cordoned and its
// networking is still settling) must not abort the whole upgrade. Each entry is
// the wait after a failed attempt, so the command is tried len()+1 times total.
var networkRetryDelays = []time.Duration{5 * time.Second, 15 * time.Second, 45 * time.Second}

// runNetworkCommandWithRetry runs a command that depends on outbound network
// access, retrying with backoff on failure. label is used only for log lines.
// It returns the output and error of the final attempt.
func runNetworkCommandWithRetry(progress *ProgressTagger, label string, run func() (string, error)) (string, error) {
	attempts := len(networkRetryDelays) + 1
	var out string
	var err error
	for attempt := 1; attempt <= attempts; attempt++ {
		out, err = run()
		if err == nil {
			return out, nil
		}
		if attempt < attempts {
			delay := networkRetryDelays[attempt-1]
			sendUpgradeLog(progress, fmt.Sprintf("%s failed (attempt %d/%d): %s; retrying in %s",
				label, attempt, attempts, classifyNetworkError(out, err), delay), 2)
			upgradeSleep(delay)
		}
	}
	return out, err
}

// classifyNetworkError turns the raw output + error of a failed network command
// into a short, actionable description so operators can tell a DNS failure apart
// from a TLS error, a refused connection, a timeout, or a genuine content
// problem, instead of an opaque "exit status N". curl's -S flag writes these
// signatures to stderr, which ExecuteCommandGetResponse2 captures via
// CombinedOutput, so we can match on them here.
func classifyNetworkError(output string, err error) string {
	o := strings.ToLower(output)
	switch {
	case strings.Contains(o, "could not resolve host"):
		return "DNS resolution failed (could not resolve host); node DNS may not be ready"
	case strings.Contains(o, "connection refused"):
		return "connection refused"
	case strings.Contains(o, "timed out"), strings.Contains(o, "operation timed out"):
		return "connection timed out"
	case strings.Contains(o, "network is unreachable"), strings.Contains(o, "couldn't connect"):
		return "network unreachable"
	case strings.Contains(o, "ssl"), strings.Contains(o, "tls"), strings.Contains(o, "certificate"):
		return "TLS/certificate error"
	case strings.Contains(o, "no valid openpgp data"):
		return "fetched content is not a valid OpenPGP key (upstream returned an error page or empty body)"
	default:
		return fmt.Sprintf("%v", err)
	}
}

const upgradeLogMaxBytes = 4096

func sendUpgradeLog(progress *ProgressTagger, message string, severity int) {
	switch severity {
	case 3:
		roslog.E("upgrade: "+message, nil)
	case 2:
		roslog.W("upgrade: "+message, nil)
	default:
		roslog.I("upgrade: " + message)
	}
	if len(message) > upgradeLogMaxBytes {
		message = message[:upgradeLogMaxBytes] + "\n[... log message truncated ...]"
	}
	payload := upgradeNodeK8sLog{Message: message, Severity: severity}
	data, err := json.Marshal(payload)
	if err != nil {
		roslog.E("failed to marshal upgrade log", err)
		return
	}
	if err := progress.Send(&pb.FromNodeAgent{
		JsonB64: base64.StdEncoding.EncodeToString(data),
		Type:    UpgradeNodeK8sLogType,
	}); err != nil {
		roslog.E("failed to send upgrade log", err, "message", message)
	}
}

// upgradeRun tracks one invocation of the upgrade: the current step, the start
// time and the snapshot facts. Every reply reads it.
type upgradeRun struct {
	progress  *ProgressTagger
	tag       string
	previous  string
	start     time.Time
	step      string
	snapshot  *preUpgradeSnapshot
	facts     *preUpgradeFacts
	factsPath string
	// record is the outcome record of this run, set by W1.
	record *upgradeOutcome
}

// at sets the step that a failure from here on reports, and writes it to the
// outcome record. A failed write is logged and the upgrade goes on.
func (r *upgradeRun) at(step string) {
	r.step = step
	if err := r.writeRecordStep(step); err != nil {
		r.warnRecord("the step "+step, err)
	}
}

// enterRecorded moves to a step only when the outcome record holds it.
func (r *upgradeRun) enterRecorded(step string) error {
	if err := r.writeRecordStep(step); err != nil {
		return err
	}
	r.step = step
	return nil
}

// reply adds the K7 fields to resp, writes one agent log line with them, and
// encodes the reply.
func (r *upgradeRun) reply(resp upgradeNodeK8sResponse) *pb.FromNodeAgent {
	resp.PreviousVersion = r.previous
	resp.ChangesMade = resp.Success || upgradeStepChangesMade(r.step)
	if !resp.Success {
		resp.FailedStep = r.step
		resp.NewVersion = ""
	}
	resp.PreUpgradeSnapshot = r.snapshot
	if upgradeStepIndex(r.step) >= upgradeStepIndex(upgradeStepKubeadmUpgrade) {
		resp.KubeadmBackupDir = newestKubeadmBackupDir(upgradeKubeadmTmpDir, r.start, nil)
	}
	k7, _ := json.Marshal(struct {
		Success            bool                `json:"success"`
		FailedStep         string              `json:"failedStep,omitempty"`
		ChangesMade        bool                `json:"changesMade"`
		Reason             string              `json:"reason,omitempty"`
		KubeadmBackupDir   string              `json:"kubeadmBackupDir,omitempty"`
		PreUpgradeSnapshot *preUpgradeSnapshot `json:"preUpgradeSnapshot,omitempty"`
	}{resp.Success, resp.FailedStep, resp.ChangesMade, resp.Reason, resp.KubeadmBackupDir, resp.PreUpgradeSnapshot})
	// The agent log only: the reply itself carries the fields to Nodeward, and
	// the streamed upgrade log keeps its existing lines.
	roslog.I("upgrade: reply", "k7", string(k7))
	return encodeUpgradeResponse(resp, r.tag)
}

func encodeUpgradeResponse(resp upgradeNodeK8sResponse, tag string) *pb.FromNodeAgent {
	data, _ := json.Marshal(resp)
	return &pb.FromNodeAgent{
		JsonB64: base64.StdEncoding.EncodeToString(data),
		Type:    UpgradeNodeK8sResponseType,
		Tag:     tag,
	}
}

// fail ends the upgrade at the current step.
func (r *upgradeRun) fail(format string, args ...any) *pb.FromNodeAgent {
	return r.failWithReason("", format, args...)
}

// failWithReason is fail with a reason word in the reply.
func (r *upgradeRun) failWithReason(reason, format string, args ...any) *pb.FromNodeAgent {
	msg := fmt.Sprintf(format, args...)
	sendUpgradeLog(r.progress, msg, 3)
	return r.reply(upgradeNodeK8sResponse{Success: false, Message: msg, Reason: reason})
}

// upgradePackageShell runs a package command that takes a package lock. It
// waits for the lock before the command and after a lock refusal, for at most
// commons.PackageLockCeiling, and sends a wait line to the upgrade log when the
// wait starts and each 30 seconds after that.
func upgradePackageShell(progress *ProgressTagger, command string) (string, error) {
	wait := commons.PackageLockWait{
		Ceiling: commons.PackageLockCeiling,
		Probe:   upgradeLockProbe,
		Now:     upgradeNow,
		Sleep:   upgradeSleep,
		Progress: func(lock string, waited time.Duration) {
			if lock == "" {
				lock = "held by another process"
			}
			sendUpgradeLog(progress, fmt.Sprintf("Waiting for the package lock (%s): %s so far, at most %s",
				lock, waited.Round(time.Second), commons.PackageLockCeiling), 2)
		},
	}
	return wait.Run(func() (string, error) { return upgradeRunShell(command) })
}

// upgradePackageStepError is the failure of one package step, kept whole so
// the caller can tell a lock timeout from any other failure.
type upgradePackageStepError struct {
	step string
	err  error
	out  string
}

func (e *upgradePackageStepError) Error() string {
	return fmt.Sprintf("%s failed: %v (%s)", e.step, e.err, tailOutput(e.out, 500))
}

func (e *upgradePackageStepError) Unwrap() error { return e.err }

// failPackageStep fails the upgrade after a failed package step. A lock
// timeout gets its own reason, and a message that starts with "package lock
// timeout:" and names the step and the lock. Every other failure keeps the
// message "<step> failed: <error> (<output>)" and sends no reason.
func (r *upgradeRun) failPackageStep(step string, err error, out string) *pb.FromNodeAgent {
	var lockErr *commons.PackageLockTimeoutError
	if !errors.As(err, &lockErr) {
		return r.fail("%s failed: %v (%s)", step, err, tailOutput(out, 500))
	}
	return r.failWithReason(upgradeReasonPackageLockTimeout, "%v; %s could not take the lock (%s)",
		lockErr, step, tailOutput(out, 500))
}

// appendUpgradeFailureNote adds note to the message of a failed upgrade reply.
// A success reply, or one it cannot read, is returned as it is.
func appendUpgradeFailureNote(resp *pb.FromNodeAgent, note string) *pb.FromNodeAgent {
	if resp == nil {
		return resp
	}
	data, err := base64.StdEncoding.DecodeString(resp.JsonB64)
	if err != nil {
		return resp
	}
	var body upgradeNodeK8sResponse
	if err := json.Unmarshal(data, &body); err != nil || body.Success {
		return resp
	}
	body.Message += "; " + note
	return encodeUpgradeResponse(body, resp.Tag)
}

func getCurrentKubeletVersion() string {
	out, err := upgradeRunShell("kubelet --version")
	if err != nil {
		return ""
	}
	parts := strings.Fields(strings.TrimSpace(out))
	if len(parts) < 2 {
		return ""
	}
	return strings.TrimPrefix(parts[1], "v")
}

// containerdNeedsInstall decides whether the explicit Kubernetes node upgrade
// must install the target containerd version. installed is the full Debian
// version dpkg reports, for example "1.7.24-0ubuntu1~24.04.1"; target is an
// upstream version from the version matrix, for example "1.7.24".
//
// It compares UPSTREAM VERSIONS, not string prefixes. A prefix test was wrong in
// two directions: a target of 1.7.2 prefix-matches an installed 1.7.24, so a
// real upgrade was skipped, and an epoch on one side hid a version that matched.
// It also ignores the revision on purpose: moving a held package to a newer
// distribution revision of the version the node already runs belongs to the
// controlled maintenance run, not to this path.
//
// ON A VERSION IT CANNOT READ IT INSTALLS THE TARGET. This is an EXPLICIT
// upgrade, so the user asked for this version and must get it; an unreadable
// dpkg read must not silently skip the install. The controlled maintenance run
// takes the opposite direction with the same decision function, because it must
// never move a package whose version it cannot read.
func containerdNeedsInstall(installed, target string) bool {
	same, err := commons.SameUpstreamVersion(installed, target)
	if err != nil {
		roslog.W("Cannot compare the installed containerd version with the target, installing the target",
			err, "installed", installed, "target", target)
		return true
	}
	return !same
}

func getCurrentContainerdVersion() string {
	out, err := upgradeRunShell(`dpkg-query -W -f='${Version}' containerd`)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(strings.Trim(out, "'"))
}

func getCurrentHelmVersion() string {
	out, err := upgradeRunShell("helm version --short --client")
	if err != nil {
		return ""
	}
	v := strings.TrimSpace(out)
	v = strings.TrimPrefix(v, "v")
	if idx := strings.Index(v, "+"); idx > 0 {
		v = v[:idx]
	}
	return v
}

func verifyServerAtVersion(target string, timeout time.Duration) bool {
	expected := "v" + target
	cmd := `kubectl version -o jsonpath='{.serverVersion.gitVersion}'`
	deadline := upgradeNow().Add(timeout)
	for upgradeNow().Before(deadline) {
		out, err := upgradeRunShell(cmd)
		if err == nil {
			v := strings.TrimSpace(strings.Trim(out, "'"))
			if v == expected {
				return true
			}
		}
		upgradeSleep(5 * time.Second)
	}
	return false
}

// waitForNodeAtVersion polls until the node reports BOTH the target kubelet
// version AND a Ready=True condition. Checking only Ready is unreliable right
// after `systemctl restart kubelet`: systemctl returns immediately, the node
// lease hasn't expired yet, so the cluster still reports Ready=True for the
// old kubelet for ~30–40s. The kubeletVersion field only flips once the new
// kubelet has actually come up and registered, so that's the authoritative
// signal that the upgrade has taken effect on this node.
func waitForNodeAtVersion(hostname, targetVersion string, timeout time.Duration) error {
	expectedVersion := "v" + targetVersion
	versionArgs := []string{"get", "node", hostname, "-o", "jsonpath={.status.nodeInfo.kubeletVersion}"}
	readyArgs := []string{"get", "node", hostname, "-o", `jsonpath={.status.conditions[?(@.type=="Ready")].status}`}
	deadline := upgradeNow().Add(timeout)
	var lastVersion, lastReady string
	for upgradeNow().Before(deadline) {
		if out, err := upgradeRunArgv("kubectl", versionArgs...); err == nil {
			lastVersion = strings.TrimSpace(strings.Trim(out, "'"))
		}
		if out, err := upgradeRunArgv("kubectl", readyArgs...); err == nil {
			lastReady = strings.TrimSpace(strings.Trim(out, "'"))
		}
		if lastVersion == expectedVersion && lastReady == "True" {
			return nil
		}
		upgradeSleep(5 * time.Second)
	}
	return fmt.Errorf("node %s did not reach kubeletVersion=%s Ready=True within %s (last seen: version=%q ready=%q)",
		hostname, expectedVersion, timeout, lastVersion, lastReady)
}

func tailOutput(s string, n int) string {
	s = strings.TrimSpace(s)
	if len(s) <= n {
		return s
	}
	return "..." + s[len(s)-n:]
}
