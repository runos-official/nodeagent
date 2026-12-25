package agentstream

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/runos-official/nodeagent/commons"
)

// Contract K7 with amendments A1, A2 and B7: on a control plane the Kubernetes
// upgrade saves and verifies an etcd snapshot before it changes anything, keeps
// the snapshot of an earlier attempt of the same upgrade, and names the failed
// step in the reply.

// The failed steps of K7, in the order the handler runs them.
const (
	upgradeStepPreflight      = "preflight"
	upgradeStepSnapshot       = "snapshot"
	upgradeStepRepo           = "repo"
	upgradeStepKubeadmPackage = "kubeadm_package"
	upgradeStepKubeadmUpgrade = "kubeadm_upgrade"
	upgradeStepKubeletPackage = "kubelet_package"
	upgradeStepContainerd     = "containerd"
	upgradeStepHelm           = "helm"
	upgradeStepKubeletRestart = "kubelet_restart"
	upgradeStepReadyWait      = "ready_wait"
)

// upgradeFailedSteps is the fixed K7 list. A consumer reads failedStep as one
// of these words.
var upgradeFailedSteps = []string{
	upgradeStepPreflight, upgradeStepSnapshot, upgradeStepRepo, upgradeStepKubeadmPackage,
	upgradeStepKubeadmUpgrade, upgradeStepKubeletPackage, upgradeStepContainerd, upgradeStepHelm,
	upgradeStepKubeletRestart, upgradeStepReadyWait,
}

func upgradeStepIndex(step string) int {
	for i, s := range upgradeFailedSteps {
		if s == step {
			return i
		}
	}
	return -1
}

// upgradeStepChangesMade says whether a failure in step can have changed the
// node in this invocation. preflight and snapshot change nothing but the
// snapshot files; the repo step starts with a write.
func upgradeStepChangesMade(step string) bool {
	return upgradeStepIndex(step) >= upgradeStepIndex(upgradeStepRepo)
}

// Seams of the snapshot section. Tests point the paths at a temporary folder.
var (
	upgradeRunEtcdctl        = commons.ExecuteEtcdctlTimeout
	upgradeWriteAtomic       = writeFileAtomic
	upgradeFreeBytes         = freeBytes
	upgradeSnapshotDir       = commons.EtcdSnapshotDir
	upgradeKubeadmTmpDir     = "/etc/kubernetes/tmp"
	upgradeAPIServerManifest = "/etc/kubernetes/manifests/kube-apiserver.yaml"
	upgradeEtcdManifest      = "/etc/kubernetes/manifests/etcd.yaml"
)

const (
	preUpgradeSnapshotName = "pre-upgrade.db"
	preUpgradeFactsName    = "pre-upgrade.json"

	// kubeadmManifestBackupPrefix names the folder in which kubeadm keeps the
	// static pod manifests it replaced (kubeadm phases/upgrade/staticpods.go).
	kubeadmManifestBackupPrefix = "kubeadm-backup-manifests-"

	etcdEndpointStatusTimeout = 30 * time.Second
	etcdSnapshotSaveTimeout   = 5 * time.Minute
	etcdSnapshotStatusTimeout = time.Minute
	// The free space rule: 1.2 times the database size plus 256 MiB.
	snapshotSpareBytes = 256 << 20
)

// etcdClientArgs are the etcdctl flags for the local member. They are the
// flags the Conductor etcd scripts use: the loopback client endpoint and the
// kubeadm etcd server certificate.
func etcdClientArgs(timeout time.Duration, args ...string) []string {
	return append([]string{
		"--endpoints=https://127.0.0.1:2379",
		"--cacert=/etc/kubernetes/pki/etcd/ca.crt",
		"--cert=/etc/kubernetes/pki/etcd/server.crt",
		"--key=/etc/kubernetes/pki/etcd/server.key",
		"--dial-timeout=5s",
		"--command-timeout=" + timeout.String(),
	}, args...)
}

// preUpgradeFacts is the content of pre-upgrade.json beside the snapshot.
type preUpgradeFacts struct {
	TakenAt               string `json:"takenAt"`
	Revision              int64  `json:"revision"`
	Hash                  string `json:"hash"`
	TotalKey              int64  `json:"totalKey"`
	SizeBytes             int64  `json:"sizeBytes"`
	TargetVersion         string `json:"targetVersion"`
	FromVersion           string `json:"fromVersion"`
	ReachedKubeadmUpgrade bool   `json:"reachedKubeadmUpgrade"`
	UpgradeCompleted      bool   `json:"upgradeCompleted"`
}

// preUpgradeSnapshot is the reply field. Its types match the Nodeward carrier
// message UpgradeK8sPreUpgradeSnapshot (amendment A1).
type preUpgradeSnapshot struct {
	Path          string `json:"path"`
	TakenAt       string `json:"takenAt"`
	Revision      int64  `json:"revision"`
	Hash          string `json:"hash"`
	TotalKey      int64  `json:"totalKey"`
	SizeBytes     int64  `json:"sizeBytes"`
	Retained      bool   `json:"retained"`
	TargetVersion string `json:"targetVersion"`
}

func (f preUpgradeFacts) snapshot(path string, retained bool) *preUpgradeSnapshot {
	return &preUpgradeSnapshot{Path: path, TakenAt: f.TakenAt, Revision: f.Revision, Hash: f.Hash,
		TotalKey: f.TotalKey, SizeBytes: f.SizeBytes, Retained: retained, TargetVersion: f.TargetVersion}
}

// validate refuses facts that cannot answer the keep question (decision D3).
func (f preUpgradeFacts) validate() error {
	if _, err := time.Parse(time.RFC3339, f.TakenAt); err != nil {
		return fmt.Errorf("takenAt %q is not a time", f.TakenAt)
	}
	if _, err := strconv.ParseUint(f.Hash, 10, 64); err != nil {
		return fmt.Errorf("hash %q is not a number", f.Hash)
	}
	if f.Revision <= 0 || f.TotalKey <= 0 || f.SizeBytes <= 0 {
		return errors.New("revision, totalKey and sizeBytes must be above zero")
	}
	if f.TargetVersion == "" {
		return errors.New("targetVersion is empty")
	}
	return nil
}

// decideSnapshotKeep is the keep rule of A2 with B7 and the ruling of
// 2026-11-30: keep when facts exist, name the target of this request, say the
// kubeadm step was reached, and the installed kubeadm package is on the
// target. upgradeCompleted plays no part. Every other case replaces. A kubeadm
// version that cannot be read where it decides the answer is an error
// (decision D4), because a replace can destroy the only recovery point.
func decideSnapshotKeep(facts *preUpgradeFacts, target, installedKubeadm string) (bool, error) {
	if facts == nil || facts.TargetVersion != target || !facts.ReachedKubeadmUpgrade {
		return false, nil
	}
	same, err := commons.SameUpstreamVersion(installedKubeadm, target)
	if err != nil {
		return false, fmt.Errorf("cannot compare the installed kubeadm version %q with the target %s: %v",
			installedKubeadm, target, err)
	}
	return same, nil
}

// etcdEndpointStatus is the part of `etcdctl endpoint status` the snapshot
// section reads.
type etcdEndpointStatus struct {
	revision int64
	dbSize   int64
}

// parseEtcdEndpointStatus reads `etcdctl --write-out=json endpoint status` for
// the one local endpoint.
func parseEtcdEndpointStatus(out string) (etcdEndpointStatus, error) {
	var entries []struct {
		Endpoint string `json:"Endpoint"`
		Status   *struct {
			Header struct {
				Revision int64 `json:"revision"`
			} `json:"header"`
			DBSize int64 `json:"dbSize"`
		} `json:"Status"`
	}
	start := strings.Index(out, "[")
	end := strings.LastIndex(out, "]")
	if start < 0 || end < start {
		return etcdEndpointStatus{}, fmt.Errorf("no JSON list in the endpoint status output %q", tailOutput(out, 200))
	}
	if err := json.Unmarshal([]byte(out[start:end+1]), &entries); err != nil {
		return etcdEndpointStatus{}, fmt.Errorf("endpoint status output: %v", err)
	}
	if len(entries) != 1 || entries[0].Status == nil {
		return etcdEndpointStatus{}, fmt.Errorf("endpoint status names %d members, want the local member", len(entries))
	}
	s := entries[0].Status
	if s.Header.Revision <= 0 || s.DBSize <= 0 {
		return etcdEndpointStatus{}, fmt.Errorf("endpoint status has revision %d and database size %d", s.Header.Revision, s.DBSize)
	}
	return etcdEndpointStatus{revision: s.Header.Revision, dbSize: s.DBSize}, nil
}

// etcdSnapshotStatus is `etcdctl --write-out=json snapshot status`.
type etcdSnapshotStatus struct {
	Hash      uint64 `json:"hash"`
	Revision  int64  `json:"revision"`
	TotalKey  int64  `json:"totalKey"`
	TotalSize int64  `json:"totalSize"`
}

// parseEtcdSnapshotStatus reads the status object. etcdctl 3.5 prints a
// deprecation line before it, so the object is cut out of the output. Every
// field must be present.
func parseEtcdSnapshotStatus(out string) (etcdSnapshotStatus, error) {
	start := strings.Index(out, "{")
	end := strings.LastIndex(out, "}")
	if start < 0 || end < start {
		return etcdSnapshotStatus{}, fmt.Errorf("no JSON object in the snapshot status output %q", tailOutput(out, 200))
	}
	var raw struct {
		Hash      *uint64 `json:"hash"`
		Revision  *int64  `json:"revision"`
		TotalKey  *int64  `json:"totalKey"`
		TotalSize *int64  `json:"totalSize"`
	}
	if err := json.Unmarshal([]byte(out[start:end+1]), &raw); err != nil {
		return etcdSnapshotStatus{}, fmt.Errorf("snapshot status output: %v", err)
	}
	if raw.Hash == nil || raw.Revision == nil || raw.TotalKey == nil || raw.TotalSize == nil {
		return etcdSnapshotStatus{}, fmt.Errorf("snapshot status output %q lacks a field", tailOutput(out, 200))
	}
	if *raw.Revision <= 0 || *raw.TotalSize <= 0 {
		return etcdSnapshotStatus{}, fmt.Errorf("snapshot status has revision %d and size %d", *raw.Revision, *raw.TotalSize)
	}
	return etcdSnapshotStatus{Hash: *raw.Hash, Revision: *raw.Revision, TotalKey: *raw.TotalKey, TotalSize: *raw.TotalSize}, nil
}

func (s etcdSnapshotStatus) matches(f preUpgradeFacts) bool {
	return strconv.FormatUint(s.Hash, 10) == f.Hash && s.Revision == f.Revision &&
		s.TotalKey == f.TotalKey && s.TotalSize == f.SizeBytes
}

func readSnapshotStatus(path string) (etcdSnapshotStatus, error) {
	out, err := upgradeRunEtcdctl(etcdSnapshotStatusTimeout, "--write-out=json", "snapshot", "status", path)
	if err != nil {
		return etcdSnapshotStatus{}, fmt.Errorf("etcdctl snapshot status %s failed: %v (%s)", path, err, tailOutput(out, 500))
	}
	return parseEtcdSnapshotStatus(out)
}

// checkSnapshotFile checks the SHA-256 that etcd writes after the database in a
// snapshot file. The status read does not check it, and a restore refuses a
// file on which it differs.
func checkSnapshotFile(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	// The database has whole pages, so the rest is the checksum (etcd
	// etcdutl/snapshot/v3_snapshot.go uses the same rule).
	if info.Size()%512 != sha256.Size {
		return fmt.Errorf("the file has %d bytes and no checksum at its end", info.Size())
	}
	h := sha256.New()
	if _, err := io.CopyN(h, f, info.Size()-sha256.Size); err != nil {
		return err
	}
	want := make([]byte, sha256.Size)
	if _, err := io.ReadFull(f, want); err != nil {
		return err
	}
	if !bytes.Equal(h.Sum(nil), want) {
		return errors.New("the content does not match the checksum in the file")
	}
	return nil
}

// readPreUpgradeFacts returns nil when no facts file exists. A file that
// exists and cannot be read or parsed is an error (decision D3).
func readPreUpgradeFacts(path string) (*preUpgradeFacts, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var f preUpgradeFacts
	if err := json.Unmarshal(data, &f); err != nil {
		return nil, err
	}
	if err := f.validate(); err != nil {
		return nil, err
	}
	return &f, nil
}

func writePreUpgradeFacts(path string, f preUpgradeFacts) error {
	data, err := json.Marshal(f)
	if err != nil {
		return err
	}
	return upgradeWriteAtomic(path, append(data, '\n'), 0o600)
}

// isControlPlaneNode reports the local role from the API server manifest. A
// manifest that cannot be read, or that is absent while other files of a
// control plane are there or the caller names this node as the first control
// plane, is an error and not a worker (FCR 3051): kubeadm moves the old
// manifest away before it puts the new one in place, so an upgrade that was cut
// off there leaves the node without it.
func isControlPlaneNode(isFirstCp bool) (bool, error) {
	manifests := filepath.Dir(upgradeAPIServerManifest)
	evidence := ""
	for _, path := range []string{
		upgradeAPIServerManifest,
		// kubeadm writes these on a control plane only.
		upgradeEtcdManifest,
		filepath.Join(manifests, "kube-controller-manager.yaml"),
		filepath.Join(manifests, "kube-scheduler.yaml"),
		filepath.Join(filepath.Dir(manifests), "pki", "apiserver.key"),
	} {
		_, err := os.Stat(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return false, fmt.Errorf("cannot tell whether this node is a control plane: %v. The upgrade stops before any change, "+
				"because a control plane needs an etcd snapshot first. Make the file readable for root on the node, "+
				"then start the upgrade again", err)
		}
		if path == upgradeAPIServerManifest {
			return true, nil
		}
		evidence = path + " exists"
		break
	}
	if evidence == "" {
		if !isFirstCp {
			return false, nil
		}
		evidence = "RunOS upgrades it as the first control plane"
	}
	return false, fmt.Errorf("this node is a control plane (%s), but its API server manifest %s does not exist. "+
		"An earlier Kubernetes upgrade may have been cut off while it replaced the manifest. The upgrade stops before any "+
		"change. %s When the API server of the node runs, start the upgrade again. Or return the node to the previous "+
		"version, when RunOS offers it", evidence, upgradeAPIServerManifest, manifestRepair())
}

// manifestImageVersion reads the version of the component image in a static pod
// manifest of kubeadm, or "" when the file has none.
func manifestImageVersion(path, component string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	image := regexp.MustCompile(`(?m)^\s*image:\s*["']?\S*/` + regexp.QuoteMeta(component) + `:v([^\s"'@]+)`)
	if found := image.FindSubmatch(data); found != nil {
		return string(found[1])
	}
	return ""
}

// manifestRepair says which API server manifest to put back. kubeadm keeps the
// backup folder after a finished upgrade too, and a folder need not hold this
// manifest, so it names a folder only when the version in it is the one that the
// API server ran last. An older manifest would start an older API server on the
// data of the newer one.
//
// The controller manager gives that version: kubeadm replaces it after the API
// server, so a cut off upgrade leaves the old one. The kubelet does not: it can
// be behind the control plane of its own node after a failed package step.
func manifestRepair() string {
	name := filepath.Base(upgradeAPIServerManifest)
	version := manifestImageVersion(filepath.Join(filepath.Dir(upgradeAPIServerManifest), "kube-controller-manager.yaml"),
		"kube-controller-manager")
	if version == "" {
		return "Restore a manifest with the version that the API server of this node ran last, and no older one."
	}
	backup := newestKubeadmBackupDir(upgradeKubeadmTmpDir, time.Time{}, func(dir string) bool {
		return manifestImageVersion(filepath.Join(dir, name), "kube-apiserver") == version
	})
	if backup == "" {
		return fmt.Sprintf("Restore a manifest whose kube-apiserver image has the version of the controller manager of this node (%s).", version)
	}
	return fmt.Sprintf("Put the manifest back on the node: %s has the version of the controller manager of this node (%s).",
		filepath.Join(backup, name), version)
}

// snapshotSection runs the snapshot step of plan section 3.2. A worker skips
// it. On a control plane it keeps or replaces the snapshot, and on success
// sets run.snapshot and run.facts. Any error ends the upgrade at snapshot with
// nothing changed.
func (r *upgradeRun) snapshotSection(target string, isFirstCp bool) error {
	if isCp, err := isControlPlaneNode(isFirstCp); err != nil || !isCp {
		return err
	}
	dbPath := filepath.Join(upgradeSnapshotDir, preUpgradeSnapshotName)
	factsPath := filepath.Join(upgradeSnapshotDir, preUpgradeFactsName)
	r.factsPath = factsPath

	facts, err := readPreUpgradeFacts(factsPath)
	if err != nil {
		return fmt.Errorf("the snapshot facts file %s cannot be read (%v); the upgrade stops so that it does not replace "+
			"the snapshot %s that the file describes. Remove both files by hand to let the next upgrade take a new snapshot",
			factsPath, err, dbPath)
	}
	installed := ""
	if facts != nil && facts.TargetVersion == target && facts.ReachedKubeadmUpgrade {
		out, err := upgradeRunArgv("dpkg-query", "-W", "-f=${Version}", "kubeadm")
		if err != nil {
			return fmt.Errorf("cannot read the installed kubeadm version to decide whether to keep the snapshot %s: %v (%s)",
				dbPath, err, tailOutput(out, 300))
		}
		installed = strings.TrimSpace(strings.Trim(out, "'"))
	}
	keep, err := decideSnapshotKeep(facts, target, installed)
	if err != nil {
		return fmt.Errorf("snapshot %s: %v", dbPath, err)
	}
	if keep {
		return r.keepSnapshot(dbPath, *facts)
	}
	return r.replaceSnapshot(dbPath, factsPath, target)
}

// keepSnapshot verifies the snapshot of an earlier attempt against its facts.
// It does not call the live etcd, because after a failed kubeadm step the
// local member can be down, and it writes nothing.
func (r *upgradeRun) keepSnapshot(dbPath string, facts preUpgradeFacts) error {
	sendUpgradeLog(r.progress, fmt.Sprintf("Keeping the etcd snapshot %s of an earlier attempt of the upgrade to %s (taken %s); verifying it",
		dbPath, facts.TargetVersion, facts.TakenAt), 1)
	st, err := readSnapshotStatus(dbPath)
	if err != nil {
		return fmt.Errorf("the kept snapshot %s failed its status read: %v", dbPath, err)
	}
	if !st.matches(facts) {
		return fmt.Errorf("the kept snapshot %s does not match its facts: status hash %d revision %d keys %d size %d, "+
			"facts hash %s revision %d keys %d size %d", dbPath, st.Hash, st.Revision, st.TotalKey, st.TotalSize,
			facts.Hash, facts.Revision, facts.TotalKey, facts.SizeBytes)
	}
	if err := checkSnapshotFile(dbPath); err != nil {
		return fmt.Errorf("the kept snapshot %s is damaged, so etcd cannot restore it: %v. Remove it and "+
			"%s in the same folder by hand to let the next upgrade take a new snapshot", dbPath, err, preUpgradeFactsName)
	}
	r.facts = &facts
	r.snapshot = facts.snapshot(dbPath, true)
	return nil
}

// replaceSnapshot takes, verifies and publishes a new snapshot. A failure
// before the publish leaves the earlier snapshot and its facts in place.
func (r *upgradeRun) replaceSnapshot(dbPath, factsPath, target string) error {
	if _, err := os.Stat(upgradeEtcdManifest); err != nil {
		return fmt.Errorf("this control plane has no local etcd manifest (%s), so the agent cannot take the "+
			"pre-upgrade etcd snapshot: %v", upgradeEtcdManifest, err)
	}
	out, err := upgradeRunEtcdctl(etcdEndpointStatusTimeout,
		etcdClientArgs(etcdEndpointStatusTimeout, "--write-out=json", "endpoint", "status")...)
	if err != nil {
		return fmt.Errorf("etcdctl endpoint status failed before the snapshot: %v (%s)", err, tailOutput(out, 500))
	}
	member, err := parseEtcdEndpointStatus(out)
	if err != nil {
		return fmt.Errorf("cannot read the local etcd member before the snapshot: %v", err)
	}

	if err := os.MkdirAll(upgradeSnapshotDir, 0o700); err != nil {
		return fmt.Errorf("cannot create the snapshot folder %s: %v", upgradeSnapshotDir, err)
	}
	if err := os.Chmod(upgradeSnapshotDir, 0o700); err != nil {
		return fmt.Errorf("cannot set mode 0700 on the snapshot folder %s: %v", upgradeSnapshotDir, err)
	}
	// A save that the bound killed, or an agent that stopped mid-save, leaves
	// staging files behind (finding 2151). They count against the free space,
	// so they go before the check. The published pair stays.
	newPath := dbPath + ".new"
	clearSnapshotStaging(dbPath, factsPath)
	need := uint64(member.dbSize)*12/10 + snapshotSpareBytes
	free, err := upgradeFreeBytes(upgradeSnapshotDir)
	if err != nil {
		return fmt.Errorf("cannot read the free space of the snapshot folder %s: %v", upgradeSnapshotDir, err)
	}
	if free < need {
		return fmt.Errorf("too little free space for the etcd snapshot in %s: %d bytes free, %d needed "+
			"(1.2 times the database size of %d bytes plus 256 MiB)", upgradeSnapshotDir, free, need, member.dbSize)
	}

	discard := func() { clearSnapshotStaging(dbPath, factsPath) }
	began := upgradeNow()
	sendUpgradeLog(r.progress, fmt.Sprintf("Saving the pre-upgrade etcd snapshot to %s (database %d bytes, at most %s)",
		dbPath, member.dbSize, etcdSnapshotSaveTimeout), 1)
	out, err = upgradeRunEtcdctl(etcdSnapshotSaveTimeout,
		etcdClientArgs(etcdSnapshotSaveTimeout, "snapshot", "save", newPath)...)
	if err != nil {
		discard()
		return fmt.Errorf("etcdctl snapshot save failed (bound %s): %v (%s)", etcdSnapshotSaveTimeout, err, tailOutput(out, 500))
	}
	if err := os.Chmod(newPath, 0o600); err != nil {
		discard()
		return fmt.Errorf("cannot set mode 0600 on the snapshot %s: %v", newPath, err)
	}
	st, err := readSnapshotStatus(newPath)
	if err != nil {
		discard()
		return fmt.Errorf("cannot verify the new snapshot: %v", err)
	}
	if st.TotalKey <= 0 || st.Revision < member.revision {
		discard()
		return fmt.Errorf("the new snapshot does not verify: %d keys at revision %d, the member was at revision %d",
			st.TotalKey, st.Revision, member.revision)
	}
	if err := checkSnapshotFile(newPath); err != nil {
		discard()
		return fmt.Errorf("the new snapshot does not verify: %v", err)
	}

	facts := preUpgradeFacts{
		TakenAt: began.UTC().Truncate(time.Second).Format(time.RFC3339), Revision: st.Revision,
		Hash: strconv.FormatUint(st.Hash, 10), TotalKey: st.TotalKey, SizeBytes: st.TotalSize,
		TargetVersion: target, FromVersion: r.previous,
	}
	// Publish: the facts first, then the snapshot. When the rename fails, the
	// earlier facts go back, so the pair on disk stays consistent.
	oldFacts, readErr := os.ReadFile(factsPath)
	if err := writePreUpgradeFacts(factsPath, facts); err != nil {
		discard()
		return fmt.Errorf("cannot write the snapshot facts %s: %v", factsPath, err)
	}
	if err := os.Rename(newPath, dbPath); err != nil {
		discard()
		if readErr == nil {
			_ = upgradeWriteAtomic(factsPath, oldFacts, 0o600)
		} else {
			_ = os.Remove(factsPath)
		}
		return fmt.Errorf("cannot publish the snapshot %s: %v", dbPath, err)
	}
	sendUpgradeLog(r.progress, fmt.Sprintf("Saved and verified the etcd snapshot %s: revision %d, hash %s, %d keys, %d bytes, in %s",
		dbPath, facts.Revision, facts.Hash, facts.TotalKey, facts.SizeBytes, upgradeNow().Sub(began).Round(time.Millisecond)), 1)
	r.facts = &facts
	r.snapshot = facts.snapshot(dbPath, false)
	return nil
}

// clearSnapshotStaging removes the staging files of the snapshot folder: the
// new snapshot <db>.new, the file <db>.new.part that etcdctl writes while it
// saves and renames at the end (etcd clientv3/snapshot/v3_snapshot.go), and the
// temporary files of an interrupted facts write. It never touches the published
// snapshot or facts.
func clearSnapshotStaging(dbPath, factsPath string) {
	newPath := dbPath + ".new"
	for _, p := range []string{newPath, newPath + ".part"} {
		_ = os.Remove(p)
	}
	tmps, _ := filepath.Glob(filepath.Join(filepath.Dir(factsPath), "."+filepath.Base(factsPath)+".*.tmp"))
	for _, p := range tmps {
		_ = os.Remove(p)
	}
}

// markFacts rewrites the facts of this run's snapshot with change applied.
func (r *upgradeRun) markFacts(change func(*preUpgradeFacts)) error {
	if r.facts == nil {
		return nil
	}
	next := *r.facts
	change(&next)
	if err := writePreUpgradeFacts(r.factsPath, next); err != nil {
		return err
	}
	r.facts = &next
	return nil
}

// newestKubeadmBackupDir returns the newest kubeadm manifest backup folder in
// root that was modified at or after since and that accept takes (nil takes
// all), or "" when there is none. The time rule keeps a folder of an earlier
// upgrade out of this run's reply.
func newestKubeadmBackupDir(root string, since time.Time, accept func(dir string) bool) string {
	entries, err := os.ReadDir(root)
	if err != nil {
		return ""
	}
	best := ""
	var bestAt time.Time
	for _, e := range entries {
		if !e.IsDir() || !strings.HasPrefix(e.Name(), kubeadmManifestBackupPrefix) {
			continue
		}
		info, err := e.Info()
		if err != nil || info.ModTime().Before(since) || (accept != nil && !accept(filepath.Join(root, e.Name()))) {
			continue
		}
		if best == "" || info.ModTime().After(bestAt) || (info.ModTime().Equal(bestAt) && e.Name() > filepath.Base(best)) {
			best, bestAt = filepath.Join(root, e.Name()), info.ModTime()
		}
	}
	return best
}

// atomicRename publishes the temporary file of writeFileAtomic. Tests replace
// it to stop a write between the temporary file and the rename.
var atomicRename = os.Rename

// writeFileAtomic writes data to a temporary file in the folder of path and
// renames it over path.
func writeFileAtomic(path string, data []byte, mode os.FileMode) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*.tmp")
	if err != nil {
		return err
	}
	name := tmp.Name()
	fail := func(err error) error {
		_ = tmp.Close()
		_ = os.Remove(name)
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		return fail(err)
	}
	if err := tmp.Chmod(mode); err != nil {
		return fail(err)
	}
	if err := tmp.Sync(); err != nil {
		return fail(err)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(name)
		return err
	}
	if err := atomicRename(name, path); err != nil {
		_ = os.Remove(name)
		return err
	}
	return nil
}

// freeBytes is the space an unprivileged write can use on the file system of path.
func freeBytes(path string) (uint64, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return 0, err
	}
	return uint64(st.Bavail) * uint64(st.Bsize), nil
}
