package agentstream

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/runos-official/nodeagent/commons"
)

// Story 550, contract K7 with amendments A1, A2 and B7: on a control plane the
// upgrade saves and verifies an etcd snapshot before it changes anything, keeps
// the snapshot of an attempt that reached kubeadm, and names the failed step.

var errFakeEtcd = errors.New("exit status 1")

// injectOn makes the first recorded command that contains match fail with
// out and err, for every call (times < 0) or the first times calls.
func injectOn(rec *upgradeRecorder, match, out string, err error, times int) {
	n := 0
	prev := rec.inject
	rec.inject = func(c string) (string, error, bool) {
		if strings.Contains(c, match) && (times < 0 || n < times) {
			n++
			return out, err, true
		}
		if prev != nil {
			return prev(c)
		}
		return "", nil, false
	}
}

// answerOn makes every recorded command that contains match answer out.
func answerOn(rec *upgradeRecorder, match, out string) {
	injectOn(rec, match, out, nil, -1)
}

func indexOf(commands []string, match string) int {
	for i, c := range commands {
		if strings.Contains(c, match) {
			return i
		}
	}
	return -1
}

func runUpgrade(t *testing.T, req upgradeNodeK8sRequest) upgradeNodeK8sResponse {
	t.Helper()
	resp, err := handleUpgradeNodeK8s(upgradeInstruction(t, req), &ProgressTagger{})
	if err != nil {
		t.Fatal(err)
	}
	return upgradeResult(t, resp)
}

func readFile(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return b
}

func readFacts(t *testing.T, rec *upgradeRecorder) preUpgradeFacts {
	t.Helper()
	var f preUpgradeFacts
	if err := json.Unmarshal(readFile(t, rec.factsFile()), &f); err != nil {
		t.Fatal(err)
	}
	return f
}

// seedSnapshot puts an earlier snapshot and its facts on the node.
func seedSnapshot(t *testing.T, rec *upgradeRecorder, facts preUpgradeFacts, content string) {
	t.Helper()
	dir := filepath.Dir(rec.snapshotFile())
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(rec.snapshotFile(), []byte(etcdFile(content)), 0o600); err != nil {
		t.Fatal(err)
	}
	data, _ := json.Marshal(facts)
	if err := os.WriteFile(rec.factsFile(), data, 0o600); err != nil {
		t.Fatal(err)
	}
}

// seededFacts matches fakeSnapshotStatus, so a kept file verifies.
func seededFacts(target string, reached, completed bool) preUpgradeFacts {
	return preUpgradeFacts{TakenAt: "2026-11-30T07:00:00Z", Revision: 1005, Hash: "3456789012", TotalKey: 812,
		SizeBytes: 4190208, TargetVersion: target, FromVersion: "1.35.4", ReachedKubeadmUpgrade: reached,
		UpgradeCompleted: completed}
}

func isPackageCommand(c string) bool {
	return strings.Contains(c, "apt-get") || strings.Contains(c, "apt-mark")
}

// T1, criterion 1: the snapshot save runs before any apt command and before
// the first change of the repo step.
func TestUpgradeSnapshotRunsBeforeAnyPackageCommand(t *testing.T) {
	rec := &upgradeRecorder{target: "1.35.9"}
	rec.install(t)
	got := runUpgrade(t, validUpgradeRequest())
	if !got.Success {
		t.Fatalf("upgrade failed: %+v", got)
	}
	save := indexOf(rec.commands, "[snapshot] [save]")
	verify := indexOf(rec.commands, "[snapshot] [status]")
	if save < 0 || verify < save {
		t.Fatalf("want a save and then a status read, commands:\n%s", strings.Join(rec.commands, "\n"))
	}
	for i, c := range rec.commands {
		if (isPackageCommand(c) || strings.Contains(c, "mkdir") || strings.HasPrefix(c, "write:")) && i < verify {
			t.Errorf("%q ran at %d, before the verified snapshot at %d", c, i, verify)
		}
	}
}

// T2, criterion 1: every snapshot failure stops the upgrade with nothing
// changed, and keeps an earlier snapshot and its facts byte for byte.
func TestUpgradeSnapshotFailureStopsWithNothingChanged(t *testing.T) {
	cases := []struct {
		name  string
		setup func(rec *upgradeRecorder)
		// last is the command the run must end with ("" when it ends before etcdctl).
		last string
	}{
		{"endpoint status fails", func(rec *upgradeRecorder) {
			injectOn(rec, "[endpoint] [status]", "Error: context deadline exceeded", errFakeEtcd, -1)
		}, "[endpoint] [status]"},
		{"endpoint status unreadable", func(rec *upgradeRecorder) {
			rec.endpointStatus = "not json"
		}, "[endpoint] [status]"},
		{"too little free space", func(rec *upgradeRecorder) {
			rec.freeBytes = 4194304*12/10 + 256<<20 - 1
		}, "[endpoint] [status]"},
		{"save fails", func(rec *upgradeRecorder) {
			injectOn(rec, "[snapshot] [save]", "Error: snapshot failed", errFakeEtcd, -1)
		}, "[snapshot] [save]"},
		{"status read fails", func(rec *upgradeRecorder) {
			injectOn(rec, "[snapshot] [status]", "Error: snapshot file has wrong CRC", errFakeEtcd, -1)
		}, "[snapshot] [status]"},
		{"key count zero", func(rec *upgradeRecorder) {
			rec.snapshotStatus = `{"hash":1,"revision":1005,"totalKey":0,"totalSize":20480}`
		}, "[snapshot] [status]"},
		{"revision below the member", func(rec *upgradeRecorder) {
			rec.snapshotStatus = `{"hash":1,"revision":999,"totalKey":812,"totalSize":4190208}`
		}, "[snapshot] [status]"},
		{"no etcd manifest", func(rec *upgradeRecorder) {
			if err := os.Remove(filepath.Join(rec.root, "etc/kubernetes/manifests/etcd.yaml")); err != nil {
				t.Fatal(err)
			}
		}, "[dpkg]"},
		{"facts write fails", func(rec *upgradeRecorder) {
			injectOn(rec, "facts: reached=false", "", errors.New("disk full"), -1)
		}, "facts: reached=false"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := &upgradeRecorder{target: "1.35.9"}
			rec.install(t)
			// An earlier snapshot for another target: the run replaces it.
			seedSnapshot(t, rec, seededFacts("1.35.4", true, true), "earlier snapshot")
			factsBefore := readFile(t, rec.factsFile())
			tc.setup(rec)

			got := runUpgrade(t, validUpgradeRequest())
			if got.Success || got.FailedStep != "snapshot" || got.ChangesMade || got.PreUpgradeSnapshot != nil {
				t.Fatalf("result = %+v, want failedStep snapshot, changesMade false, no snapshot", got)
			}
			if last := rec.commands[len(rec.commands)-1]; !strings.Contains(last, tc.last) {
				t.Errorf("the run went on after the failure; last command %q, want %q; commands:\n%s",
					last, tc.last, strings.Join(rec.commands, "\n"))
			}
			if b := readFile(t, rec.snapshotFile()); string(b) != etcdFile("earlier snapshot") {
				t.Errorf("the earlier snapshot changed: %q", b)
			}
			if b := readFile(t, rec.factsFile()); !bytes.Equal(b, factsBefore) {
				t.Errorf("the earlier facts changed: %s", b)
			}
			if _, err := os.Stat(rec.snapshotFile() + ".new"); !os.IsNotExist(err) {
				t.Errorf("a .new file stayed behind: %v", err)
			}
			if !strings.Contains(got.Message, "snapshot") {
				t.Errorf("message %q does not name the snapshot", got.Message)
			}
		})
	}
}

// stepFailure injects one failure into the step it names.
type stepFailure struct {
	step  string
	setup func(t *testing.T, rec *upgradeRecorder, req *upgradeNodeK8sRequest)
}

var upgradeStepFailures = []stepFailure{
	{"preflight", func(_ *testing.T, rec *upgradeRecorder, _ *upgradeNodeK8sRequest) {
		injectOn(rec, "[https://pkgs.k8s.io]", "curl: (6) Could not resolve host", errFakeEtcd, -1)
	}},
	{"snapshot", func(_ *testing.T, rec *upgradeRecorder, _ *upgradeNodeK8sRequest) {
		injectOn(rec, "[endpoint] [status]", "", errFakeEtcd, -1)
	}},
	{"repo", func(_ *testing.T, rec *upgradeRecorder, _ *upgradeNodeK8sRequest) {
		injectOn(rec, "argv: mkdir", "mkdir: permission denied", errFakeEtcd, -1)
	}},
	{"kubeadm_package", func(_ *testing.T, rec *upgradeRecorder, _ *upgradeNodeK8sRequest) {
		injectOn(rec, commons.AptGetShell("install -y 'kubeadm="), "E: broken", errFakeApt, -1)
	}},
	{"kubeadm_upgrade", func(_ *testing.T, rec *upgradeRecorder, req *upgradeNodeK8sRequest) {
		req.IsFirstCp = false // a later control plane: kubeadm upgrade node, no server version wait
		injectOn(rec, "argv: kubeadm [upgrade] [node]", "error execution phase", errFakeEtcd, -1)
	}},
	{"kubelet_package", func(_ *testing.T, rec *upgradeRecorder, _ *upgradeNodeK8sRequest) {
		injectOn(rec, commons.AptGetShell("install -y 'kubelet="), "E: broken", errFakeApt, -1)
	}},
	{"containerd", func(_ *testing.T, rec *upgradeRecorder, req *upgradeNodeK8sRequest) {
		req.TargetContainerdVersion = "2.2.2"
		injectOn(rec, commons.AptGetShell("install -y 'containerd="), "E: broken", errFakeApt, -1)
	}},
	{"helm", func(_ *testing.T, rec *upgradeRecorder, req *upgradeNodeK8sRequest) {
		req.TargetHelmVersion = "3.22.1"
		injectOn(rec, "get-helm-3", "curl: (22) 404", errFakeEtcd, -1)
	}},
	{"kubelet_restart", func(_ *testing.T, rec *upgradeRecorder, _ *upgradeNodeK8sRequest) {
		injectOn(rec, "systemctl restart kubelet", "Failed to restart", errFakeEtcd, -1)
	}},
	{"ready_wait", func(t *testing.T, rec *upgradeRecorder, _ *upgradeNodeK8sRequest) {
		installUpgradeFakeClock(t)
		answerOn(rec, "kubeletVersion", "v1.35.4")
	}},
}

// T3, criterion 1: each injected failure names its own step and the
// changesMade value of the step table. The table is built from the K7 list.
func TestUpgradeEachFailurePointNamesItsStep(t *testing.T) {
	cases := map[string]stepFailure{}
	for _, f := range upgradeStepFailures {
		cases[f.step] = f
	}
	for _, step := range upgradeFailedSteps {
		f, ok := cases[step]
		if !ok {
			t.Errorf("K7 step %q has no failure case", step)
			continue
		}
		t.Run(step, func(t *testing.T) {
			rec := &upgradeRecorder{target: "1.35.9"}
			rec.install(t)
			req := validUpgradeRequest()
			f.setup(t, rec, &req)
			got := runUpgrade(t, req)
			wantChanges := step != "preflight" && step != "snapshot"
			if got.Success || got.FailedStep != step || got.ChangesMade != wantChanges {
				t.Fatalf("result = %+v, want failedStep %s, changesMade %t", got, step, wantChanges)
			}
			afterSnapshot := wantChanges
			if afterSnapshot {
				if got.PreUpgradeSnapshot == nil || got.PreUpgradeSnapshot.Retained {
					t.Errorf("a failure after the snapshot must report the new snapshot: %+v", got.PreUpgradeSnapshot)
				}
				// T5: no path removes the final snapshot.
				if _, err := os.Stat(rec.snapshotFile()); err != nil {
					t.Errorf("the snapshot is gone after a failure at %s: %v", step, err)
				}
			}
		})
	}
	if len(cases) != len(upgradeFailedSteps) {
		t.Errorf("%d failure cases for %d K7 steps", len(cases), len(upgradeFailedSteps))
	}
}

// The K7 list is fixed by the contract.
func TestUpgradeFailedStepsAreTheK7List(t *testing.T) {
	want := []string{"preflight", "snapshot", "repo", "kubeadm_package", "kubeadm_upgrade", "kubelet_package",
		"containerd", "helm", "kubelet_restart", "ready_wait"}
	if !slices.Equal(upgradeFailedSteps, want) {
		t.Errorf("upgradeFailedSteps = %q, want %q", upgradeFailedSteps, want)
	}
}

// T4: a worker takes no snapshot, writes no facts and reports no snapshot.
func TestUpgradeWorkerTakesNoSnapshot(t *testing.T) {
	rec := &upgradeRecorder{target: "1.35.9", worker: true}
	rec.install(t)
	req := validUpgradeRequest()
	req.IsFirstCp = false
	got := runUpgrade(t, req)
	if !got.Success || !got.ChangesMade || got.PreUpgradeSnapshot != nil || got.FailedStep != "" {
		t.Fatalf("result = %+v, want success with changesMade and no snapshot", got)
	}
	for _, c := range rec.commands {
		if strings.Contains(c, "etcdctl") || strings.HasPrefix(c, "facts:") || strings.Contains(c, "dpkg-query") && strings.Contains(c, "kubeadm") {
			t.Errorf("a worker ran %q", c)
		}
	}
	if _, err := os.Stat(filepath.Dir(rec.snapshotFile())); !os.IsNotExist(err) {
		t.Errorf("a worker created the snapshot folder: %v", err)
	}
}

// T5 and criterion 3 in code: after a success the snapshot and its facts stay,
// with folder mode 0700 and file mode 0600.
func TestUpgradeSuccessKeepsTheSnapshotWithPrivateModes(t *testing.T) {
	rec := &upgradeRecorder{target: "1.35.9"}
	rec.install(t)
	got := runUpgrade(t, validUpgradeRequest())
	if !got.Success || got.PreUpgradeSnapshot == nil {
		t.Fatalf("result = %+v", got)
	}
	s := got.PreUpgradeSnapshot
	if s.Path != rec.snapshotFile() || s.Revision != 1005 || s.Hash != "3456789012" || s.TotalKey != 812 ||
		s.SizeBytes != 4190208 || s.Retained || s.TargetVersion != "1.35.9" {
		t.Errorf("preUpgradeSnapshot = %+v", s)
	}
	if _, err := time.Parse(time.RFC3339, s.TakenAt); err != nil || strings.Contains(s.TakenAt, ".") {
		t.Errorf("takenAt %q is not RFC 3339 with whole seconds", s.TakenAt)
	}
	modes := map[string]os.FileMode{filepath.Dir(rec.snapshotFile()): 0o700, rec.snapshotFile(): 0o600, rec.factsFile(): 0o600}
	for path, want := range modes {
		st, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if st.Mode().Perm() != want {
			t.Errorf("%s mode %o, want %o", path, st.Mode().Perm(), want)
		}
	}
	f := readFacts(t, rec)
	if !f.ReachedKubeadmUpgrade || !f.UpgradeCompleted || f.FromVersion != "1.35.4" || f.TargetVersion != "1.35.9" {
		t.Errorf("facts = %+v", f)
	}
}

// T6: kubeadmBackupDir is the newest manifest backup folder of this run.
func TestUpgradeReportsTheKubeadmBackupDirOfThisRun(t *testing.T) {
	type folder struct {
		name string
		age  time.Duration // negative: before the run, positive: during the run
	}
	cases := []struct {
		name    string
		folders []folder
		want    string
	}{
		{"newest of this run", []folder{
			{"kubeadm-backup-manifests-2026-12-01-08-00-01", time.Hour},
			{"kubeadm-backup-manifests-2026-12-01-08-00-02", 2 * time.Hour},
			{"kubeadm-backup-etcd-2026-12-01-08-00-03", 3 * time.Hour},
		}, "kubeadm-backup-manifests-2026-12-01-08-00-02"},
		{"older folder alone", []folder{{"kubeadm-backup-manifests-2026-11-01-08-00-01", -time.Hour}}, ""},
		{"no folder", nil, ""},
		{"etcd folder alone", []folder{{"kubeadm-backup-etcd-2026-12-01-08-00-01", time.Hour}}, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := &upgradeRecorder{target: "1.35.9"}
			rec.install(t)
			injectOn(rec, commons.AptGetShell("install -y 'kubelet="), "E: broken", errFakeApt, -1)
			for _, f := range tc.folders {
				dir := filepath.Join(upgradeKubeadmTmpDir, f.name)
				if err := os.MkdirAll(dir, 0o700); err != nil {
					t.Fatal(err)
				}
				at := time.Now().Add(f.age)
				if err := os.Chtimes(dir, at, at); err != nil {
					t.Fatal(err)
				}
			}
			got := runUpgrade(t, validUpgradeRequest())
			if got.FailedStep != "kubelet_package" {
				t.Fatalf("result = %+v", got)
			}
			want := ""
			if tc.want != "" {
				want = filepath.Join(upgradeKubeadmTmpDir, tc.want)
			}
			if got.KubeadmBackupDir != want {
				t.Errorf("kubeadmBackupDir = %q, want %q", got.KubeadmBackupDir, want)
			}
		})
	}
}

// A failure before the kubeadm step reports no backup folder, even when an
// older run left one that looks new.
func TestUpgradeReportsNoKubeadmBackupDirBeforeTheKubeadmStep(t *testing.T) {
	rec := &upgradeRecorder{target: "1.35.9"}
	rec.install(t)
	injectOn(rec, commons.AptGetShell("install -y 'kubeadm="), "E: broken", errFakeApt, -1)
	dir := filepath.Join(upgradeKubeadmTmpDir, "kubeadm-backup-manifests-2026-12-01-08-00-01")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	got := runUpgrade(t, validUpgradeRequest())
	if got.FailedStep != "kubeadm_package" || got.KubeadmBackupDir != "" {
		t.Errorf("result = %+v, want kubeadm_package with no backup folder", got)
	}
}

// oldUpgradeReply is the reply shape before K7.
type oldUpgradeReply struct {
	Success         bool   `json:"success"`
	Message         string `json:"message"`
	PreviousVersion string `json:"previousVersion"`
	NewVersion      string `json:"newVersion"`
}

// carrierSnapshot has the field types of UpgradeK8sPreUpgradeSnapshot in the
// Nodeward carrier message (amendment A1).
type carrierSnapshot struct {
	Path          string `json:"path"`
	TakenAt       string `json:"takenAt"`
	Revision      int64  `json:"revision"`
	Hash          string `json:"hash"`
	TotalKey      int64  `json:"totalKey"`
	SizeBytes     int64  `json:"sizeBytes"`
	Retained      bool   `json:"retained"`
	TargetVersion string `json:"targetVersion"`
}

// carrierReply has the field types of the agent reply that Nodeward copies
// into the carrier message (amendment A1).
type carrierReply struct {
	Success            bool             `json:"success"`
	Message            string           `json:"message"`
	PreviousVersion    string           `json:"previousVersion"`
	NewVersion         string           `json:"newVersion"`
	Reason             string           `json:"reason"`
	FailedStep         string           `json:"failedStep"`
	ChangesMade        bool             `json:"changesMade"`
	KubeadmBackupDir   string           `json:"kubeadmBackupDir"`
	PreUpgradeSnapshot *carrierSnapshot `json:"preUpgradeSnapshot"`
}

// goldenReply runs one scenario and returns the reply JSON with the test root
// replaced by /ROOT.
func goldenReply(t *testing.T, name string) []byte {
	t.Helper()
	rec := &upgradeRecorder{target: "1.35.9"}
	req := validUpgradeRequest()
	switch name {
	case "worker_success":
		rec.worker = true
		req.IsFirstCp = false
	}
	rec.install(t)
	now := installUpgradeFakeClock(t)
	switch name {
	case "snapshot_failure":
		injectOn(rec, "[snapshot] [save]", "Error: snapshot failed", errFakeEtcd, -1)
	case "kubelet_package_failure":
		injectOn(rec, commons.AptGetShell("install -y 'kubelet="), "E: broken", errFakeApt, -1)
		dir := filepath.Join(upgradeKubeadmTmpDir, "kubeadm-backup-manifests-2026-12-01-08-00-05")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		at := now.Add(5 * time.Second)
		if err := os.Chtimes(dir, at, at); err != nil {
			t.Fatal(err)
		}
	case "retained_retry":
		seedSnapshot(t, rec, seededFacts("1.35.9", true, false), "first attempt")
	}
	resp, err := handleUpgradeNodeK8s(upgradeInstruction(t, req), &ProgressTagger{})
	if err != nil {
		t.Fatal(err)
	}
	data, err := base64.StdEncoding.DecodeString(resp.JsonB64)
	if err != nil {
		t.Fatal(err)
	}
	var pretty bytes.Buffer
	if err := json.Indent(&pretty, data, "", "  "); err != nil {
		t.Fatal(err)
	}
	return []byte(strings.ReplaceAll(pretty.String(), rec.root, "/ROOT") + "\n")
}

var goldenReplyNames = []string{"cp_success", "worker_success", "snapshot_failure", "kubelet_package_failure", "retained_retry"}

// T7, criterion 2: golden files pin the K7 reply. A consumer of the old shape
// still decodes each reply, and the snapshot decodes into the carrier types.
func TestUpgradeReplyGolden(t *testing.T) {
	for _, name := range goldenReplyNames {
		t.Run(name, func(t *testing.T) {
			got := goldenReply(t, name)
			path := filepath.Join("testdata", "upgrade_reply", name+".json")
			if os.Getenv("UPDATE_GOLDEN") == "1" {
				if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, got, 0o644); err != nil {
					t.Fatal(err)
				}
			}
			want, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("golden file: %v (run with UPDATE_GOLDEN=1 to create it)", err)
			}
			if !bytes.Equal(got, want) {
				t.Errorf("reply differs from %s:\n%s\nwant:\n%s", path, got, want)
			}

			var old oldUpgradeReply
			if err := json.Unmarshal(want, &old); err != nil {
				t.Fatalf("an old consumer cannot decode the reply: %v", err)
			}
			var all map[string]any
			_ = json.Unmarshal(want, &all)
			if old.Success != all["success"] || old.Message != all["message"] ||
				old.PreviousVersion != all["previousVersion"] || old.NewVersion != all["newVersion"] {
				t.Errorf("old shape values %+v differ from the reply %v", old, all)
			}

			dec := json.NewDecoder(bytes.NewReader(want))
			dec.DisallowUnknownFields()
			var carrier carrierReply
			if err := dec.Decode(&carrier); err != nil {
				t.Fatalf("the reply does not decode into the carrier types: %v", err)
			}
		})
	}
}

// T8: the parsers read the etcdctl JSON output, with the deprecation line that
// etcdctl 3.5 prints before the snapshot status, and refuse anything else.
func TestEtcdStatusParsers(t *testing.T) {
	ep, err := parseEtcdEndpointStatus(fakeEndpointStatus)
	if err != nil || ep.revision != 1000 || ep.dbSize != 4194304 {
		t.Errorf("endpoint status = %+v, %v", ep, err)
	}
	for _, bad := range []string{"", "[]", "not json", `[{"Endpoint":"x"}]`,
		`[{"Endpoint":"https://127.0.0.1:2379","Status":{"header":{"revision":0},"dbSize":10}}]`} {
		if _, err := parseEtcdEndpointStatus(bad); err == nil {
			t.Errorf("endpoint status %q parsed", bad)
		}
	}
	withWarning := "Deprecated: Use `etcdutl snapshot status` instead.\n\n" + fakeSnapshotStatus + "\n"
	st, err := parseEtcdSnapshotStatus(withWarning)
	if err != nil || st.Hash != 3456789012 || st.Revision != 1005 || st.TotalKey != 812 || st.TotalSize != 4190208 {
		t.Errorf("snapshot status = %+v, %v", st, err)
	}
	for _, bad := range []string{"", "Error: x", "{}", `{"hash":1}`, `{"hash":1,"revision":1,"totalKey":1}`} {
		if _, err := parseEtcdSnapshotStatus(bad); err == nil {
			t.Errorf("snapshot status %q parsed", bad)
		}
	}
}

// T8, live captures: the outputs captured on a RunOS control plane parse to
// the values read on the node (testdata/etcdctl/README.md names the origin).
func TestEtcdStatusParsersReadTheLiveCaptures(t *testing.T) {
	// The lab control plane (host etcdctl 3.4.30), and etcdctl 3.3.25 of Ubuntu
	// 22.04 in API v3 mode (objective finding 433).
	for _, dir := range []string{filepath.Join("testdata", "etcdctl"), filepath.Join("testdata", "etcdctl", "v3.3.25")} {
		t.Run(dir, func(t *testing.T) { checkEtcdCaptures(t, dir) })
	}
}

func checkEtcdCaptures(t *testing.T, dir string) {
	t.Helper()
	var want struct {
		EndpointRevision int64  `json:"endpointRevision"`
		EndpointDBSize   int64  `json:"endpointDbSize"`
		SnapshotHash     uint64 `json:"snapshotHash"`
		SnapshotRevision int64  `json:"snapshotRevision"`
		SnapshotTotalKey int64  `json:"snapshotTotalKey"`
		SnapshotSize     int64  `json:"snapshotTotalSize"`
	}
	if err := json.Unmarshal(readFile(t, filepath.Join(dir, "expected.json")), &want); err != nil {
		t.Fatal(err)
	}
	ep, err := parseEtcdEndpointStatus(string(readFile(t, filepath.Join(dir, "endpoint_status.out"))))
	if err != nil || ep.revision != want.EndpointRevision || ep.dbSize != want.EndpointDBSize {
		t.Errorf("endpoint status = %+v, %v; want %+v", ep, err, want)
	}
	st, err := parseEtcdSnapshotStatus(string(readFile(t, filepath.Join(dir, "snapshot_status.out"))))
	if err != nil || st.Hash != want.SnapshotHash || st.Revision != want.SnapshotRevision ||
		st.TotalKey != want.SnapshotTotalKey || st.TotalSize != want.SnapshotSize {
		t.Errorf("snapshot status = %+v, %v; want %+v", st, err, want)
	}
}

// T11 and criterion 6: a retry for the same target, after an attempt that
// reached the kubeadm step, keeps the first snapshot byte for byte.
func TestUpgradeRetryKeepsTheFirstSnapshot(t *testing.T) {
	firstAttempts := map[string]func(rec *upgradeRecorder, req *upgradeNodeK8sRequest){
		"kubeadm_upgrade": func(rec *upgradeRecorder, req *upgradeNodeK8sRequest) {
			req.IsFirstCp = false
			injectOn(rec, "argv: kubeadm [upgrade] [node]", "error execution phase", errFakeEtcd, -1)
		},
		"kubelet_package": func(rec *upgradeRecorder, _ *upgradeNodeK8sRequest) {
			injectOn(rec, commons.AptGetShell("install -y 'kubelet="), "E: broken", errFakeApt, -1)
		},
		"ready_wait": func(rec *upgradeRecorder, _ *upgradeNodeK8sRequest) {
			answerOn(rec, "kubeletVersion", "v1.35.4")
		},
		"": func(*upgradeRecorder, *upgradeNodeK8sRequest) {}, // attempt one succeeds (criterion 6)
	}
	for step, fail := range firstAttempts {
		t.Run("after "+step, func(t *testing.T) {
			rec := &upgradeRecorder{target: "1.35.9"}
			rec.install(t)
			now := installUpgradeFakeClock(t)
			req := validUpgradeRequest()
			fail(rec, &req)
			first := runUpgrade(t, req)
			if first.FailedStep != step || first.PreUpgradeSnapshot == nil {
				t.Fatalf("attempt one = %+v, want failedStep %q with a snapshot", first, step)
			}
			if step == "" && !readFacts(t, rec).UpgradeCompleted {
				t.Fatal("attempt one succeeded but the facts do not say upgradeCompleted")
			}
			before := readFile(t, rec.snapshotFile())

			*now = now.Add(3 * time.Hour)
			rec.inject = nil
			rec.commands = nil
			second := runUpgrade(t, validUpgradeRequest())
			if !second.Success {
				t.Fatalf("attempt two = %+v", second)
			}
			s := second.PreUpgradeSnapshot
			if s == nil || !s.Retained || s.TakenAt != first.PreUpgradeSnapshot.TakenAt {
				t.Fatalf("attempt two snapshot = %+v, want retained with takenAt %s", s, first.PreUpgradeSnapshot.TakenAt)
			}
			if indexOf(rec.commands, "[snapshot] [save]") >= 0 || indexOf(rec.commands, "[endpoint] [status]") >= 0 {
				t.Errorf("attempt two called the live etcd:\n%s", strings.Join(rec.commands, "\n"))
			}
			if indexOf(rec.commands, "[snapshot] [status] ["+rec.snapshotFile()+"]") < 0 {
				t.Errorf("attempt two did not verify the kept file")
			}
			if after := readFile(t, rec.snapshotFile()); !bytes.Equal(before, after) {
				t.Errorf("the kept snapshot changed: %q -> %q", before, after)
			}
		})
	}
}

// T12 and criterion 6: every other case replaces the snapshot.
func TestUpgradeRetryReplacesTheSnapshot(t *testing.T) {
	cases := []struct {
		name         string
		first        func(rec *upgradeRecorder, req *upgradeNodeK8sRequest)
		firstStep    string
		secondTarget string
		between      func(rec *upgradeRecorder)
	}{
		{"after a failure at repo", func(rec *upgradeRecorder, _ *upgradeNodeK8sRequest) {
			injectOn(rec, "argv: mkdir", "denied", errFakeEtcd, -1)
		}, "repo", "1.35.9", nil},
		{"after a failure at kubeadm_package", func(rec *upgradeRecorder, _ *upgradeNodeK8sRequest) {
			injectOn(rec, commons.AptGetShell("install -y 'kubeadm="), "E: broken", errFakeApt, -1)
		}, "kubeadm_package", "1.35.9", nil},
		{"another target after a failure at kubeadm_upgrade", func(rec *upgradeRecorder, req *upgradeNodeK8sRequest) {
			req.IsFirstCp = false
			injectOn(rec, "argv: kubeadm [upgrade] [node]", "error", errFakeEtcd, -1)
		}, "kubeadm_upgrade", "1.35.10", nil},
		{"another target after a completed upgrade", func(*upgradeRecorder, *upgradeNodeK8sRequest) {}, "", "1.35.10", nil},
		{"same target with kubeadm back on the previous version", func(rec *upgradeRecorder, req *upgradeNodeK8sRequest) {
			req.IsFirstCp = false
			injectOn(rec, "argv: kubeadm [upgrade] [node]", "error", errFakeEtcd, -1)
		}, "kubeadm_upgrade", "1.35.9", func(rec *upgradeRecorder) { rec.kubeadmInstalled = "1.35.4-1.1" }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := &upgradeRecorder{target: "1.35.9"}
			rec.install(t)
			now := installUpgradeFakeClock(t)
			req := validUpgradeRequest()
			tc.first(rec, &req)
			first := runUpgrade(t, req)
			if first.FailedStep != tc.firstStep {
				t.Fatalf("attempt one = %+v, want failedStep %q", first, tc.firstStep)
			}
			before := readFile(t, rec.snapshotFile())

			*now = now.Add(time.Hour)
			rec.inject = nil
			rec.commands = nil
			rec.target = tc.secondTarget
			if tc.between != nil {
				tc.between(rec)
			}
			req2 := validUpgradeRequest()
			req2.TargetKubernetesVersion = tc.secondTarget
			second := runUpgrade(t, req2)
			s := second.PreUpgradeSnapshot
			if s == nil || s.Retained || s.TargetVersion != tc.secondTarget || s.TakenAt == first.PreUpgradeSnapshot.TakenAt {
				t.Fatalf("attempt two snapshot = %+v, want a new snapshot for %s", s, tc.secondTarget)
			}
			if indexOf(rec.commands, "[snapshot] [save]") < 0 {
				t.Errorf("attempt two took no snapshot")
			}
			if after := readFile(t, rec.snapshotFile()); bytes.Equal(before, after) {
				t.Errorf("the snapshot file was not replaced")
			}
		})
	}
}

// T13: a kept file that fails its check stops the upgrade with nothing changed
// and leaves the file and the facts as they were. D3: facts that cannot be
// read stop it the same way. D4: an unreadable kubeadm version does too.
func TestUpgradeKeptSnapshotThatFailsItsCheckStops(t *testing.T) {
	cases := []struct {
		name  string
		facts string
		setup func(rec *upgradeRecorder)
	}{
		{"status read fails", "", func(rec *upgradeRecorder) {
			injectOn(rec, "[snapshot] [status]", "Error: snapshot file has wrong CRC", errFakeEtcd, -1)
		}},
		{"hash differs", "", func(rec *upgradeRecorder) {
			rec.snapshotStatus = `{"hash":1,"revision":1005,"totalKey":812,"totalSize":4190208}`
		}},
		{"revision differs", "", func(rec *upgradeRecorder) {
			rec.snapshotStatus = `{"hash":3456789012,"revision":1006,"totalKey":812,"totalSize":4190208}`
		}},
		{"key count differs", "", func(rec *upgradeRecorder) {
			rec.snapshotStatus = `{"hash":3456789012,"revision":1005,"totalKey":813,"totalSize":4190208}`
		}},
		{"size differs", "", func(rec *upgradeRecorder) {
			rec.snapshotStatus = `{"hash":3456789012,"revision":1005,"totalKey":812,"totalSize":4190209}`
		}},
		{"facts not JSON", "{not json", func(*upgradeRecorder) {}},
		{"facts without a hash", `{"takenAt":"2026-11-30T07:00:00Z","targetVersion":"1.35.9","reachedKubeadmUpgrade":true}`,
			func(*upgradeRecorder) {}},
		{"kubeadm version unreadable", "", func(rec *upgradeRecorder) {
			injectOn(rec, "argv: dpkg-query [-W] [-f=${Version}] [kubeadm]", "dpkg-query: no packages found matching kubeadm", errFakeEtcd, -1)
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := &upgradeRecorder{target: "1.35.9"}
			rec.install(t)
			seedSnapshot(t, rec, seededFacts("1.35.9", true, false), "first attempt")
			if tc.facts != "" {
				if err := os.WriteFile(rec.factsFile(), []byte(tc.facts), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			factsBefore := readFile(t, rec.factsFile())
			tc.setup(rec)
			got := runUpgrade(t, validUpgradeRequest())
			if got.Success || got.FailedStep != "snapshot" || got.ChangesMade || got.PreUpgradeSnapshot != nil {
				t.Fatalf("result = %+v, want failedStep snapshot with nothing changed", got)
			}
			for _, c := range rec.commands {
				if isPackageCommand(c) || strings.Contains(c, "[snapshot] [save]") || strings.Contains(c, "[endpoint] [status]") ||
					strings.HasPrefix(c, "facts:") || strings.Contains(c, "mkdir") {
					t.Errorf("%q ran after a failed kept snapshot check", c)
				}
			}
			if b := readFile(t, rec.snapshotFile()); string(b) != etcdFile("first attempt") {
				t.Errorf("the kept snapshot changed: %q", b)
			}
			if b := readFile(t, rec.factsFile()); !bytes.Equal(b, factsBefore) {
				t.Errorf("the facts changed: %s", b)
			}
			if !strings.Contains(got.Message, rec.snapshotFile()) && !strings.Contains(got.Message, rec.factsFile()) &&
				!strings.Contains(got.Message, "kubeadm") {
				t.Errorf("message %q names neither file nor kubeadm", got.Message)
			}
		})
	}
}

// T14: the facts writes around the kubeadm step.
func TestUpgradeFactsWritesAroundTheKubeadmStep(t *testing.T) {
	t.Run("reached is written directly before kubeadm", func(t *testing.T) {
		rec := &upgradeRecorder{target: "1.35.9"}
		rec.install(t)
		if got := runUpgrade(t, validUpgradeRequest()); !got.Success {
			t.Fatalf("%+v", got)
		}
		k := indexOf(rec.commands, "argv: kubeadm [upgrade]")
		if k < 1 || rec.commands[k-1] != "facts: reached=true completed=false" {
			t.Errorf("the command before kubeadm is %q, want the reached facts write", rec.commands[k-1])
		}
		if f := readFacts(t, rec); !f.UpgradeCompleted {
			t.Errorf("facts after success = %+v, want upgradeCompleted", f)
		}
	})
	t.Run("a failed reached write starts no kubeadm", func(t *testing.T) {
		rec := &upgradeRecorder{target: "1.35.9"}
		rec.install(t)
		injectOn(rec, "facts: reached=true", "", errors.New("disk full"), -1)
		got := runUpgrade(t, validUpgradeRequest())
		if got.Success || got.FailedStep != "kubeadm_upgrade" || !got.ChangesMade || !strings.Contains(got.Message, "kubeadm did not start") {
			t.Fatalf("result = %+v", got)
		}
		if indexOf(rec.commands, "argv: kubeadm") >= 0 {
			t.Errorf("kubeadm ran after a failed facts write")
		}
		if f := readFacts(t, rec); f.ReachedKubeadmUpgrade {
			t.Errorf("facts = %+v, want reached false", f)
		}
	})
	t.Run("a failed completed write still reports success", func(t *testing.T) {
		rec := &upgradeRecorder{target: "1.35.9"}
		rec.install(t)
		injectOn(rec, "facts: reached=true completed=true", "", errors.New("disk full"), -1)
		progress, logs := upgradeLogCapture()
		resp, _ := handleUpgradeNodeK8s(upgradeInstruction(t, validUpgradeRequest()), progress)
		if got := upgradeResult(t, resp); !got.Success || got.FailedStep != "" {
			t.Fatalf("result = %+v", got)
		}
		warned := false
		for _, l := range *logs {
			warned = warned || (l.Severity == 2 && strings.Contains(l.Message, preUpgradeFactsName))
		}
		if !warned {
			t.Errorf("no severity 2 line for the failed facts write: %+v", *logs)
		}
	})
}

// T15 and criterion 6: the keep decision as a pure table. upgradeCompleted
// plays no part: exactly the two rows with facts, the same target, the kubeadm
// step reached and kubeadm on the target answer keep.
func TestDecideSnapshotKeep(t *testing.T) {
	keeps := 0
	for _, present := range []bool{false, true} {
		for _, sameTarget := range []bool{false, true} {
			for _, reached := range []bool{false, true} {
				for _, completed := range []bool{false, true} {
					for _, kubeadmOnTarget := range []bool{false, true} {
						var facts *preUpgradeFacts
						if present {
							target := "1.35.9"
							if !sameTarget {
								target = "1.35.8"
							}
							f := seededFacts(target, reached, completed)
							facts = &f
						}
						installed := "1.35.9-1.1"
						if !kubeadmOnTarget {
							installed = "1.35.4-1.1"
						}
						got, err := decideSnapshotKeep(facts, "1.35.9", installed)
						if err != nil {
							t.Fatalf("decideSnapshotKeep: %v", err)
						}
						want := present && sameTarget && reached && kubeadmOnTarget
						if got != want {
							t.Errorf("present=%t same=%t reached=%t completed=%t kubeadmOnTarget=%t: keep=%t, want %t",
								present, sameTarget, reached, completed, kubeadmOnTarget, got, want)
						}
						if got {
							keeps++
						}
					}
				}
			}
		}
	}
	if keeps != 2 {
		t.Errorf("%d rows keep, want 2 (upgradeCompleted true and false)", keeps)
	}
	// The row the ruling of 2026-11-30 names.
	f := seededFacts("1.35.9", true, true)
	if keep, _ := decideSnapshotKeep(&f, "1.35.9", "1.35.9-1.1"); !keep {
		t.Error("same target, reached, completed, kubeadm on the target: want keep")
	}
	// D4: an unreadable kubeadm version is an error, not a replace.
	f = seededFacts("1.35.9", true, false)
	if _, err := decideSnapshotKeep(&f, "1.35.9", ""); err == nil {
		t.Error("an unreadable kubeadm version must be an error")
	}
}

// T9: the uninstall step removes the snapshot folder and proves it is gone.
func TestUninstallRemovesTheSnapshotFolder(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "etcd-snapshots")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "pre-upgrade.db"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	label, command := commons.EtcdSnapshotWipeStep(dir)
	if !strings.Contains(label, dir) {
		t.Errorf("label %q does not name the folder", label)
	}
	if out, err := commons.ExecuteCommandGetResponse2(command); err != nil {
		t.Fatalf("%s: %v (%s)", command, err, out)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Errorf("the folder is still there: %v", err)
	}
	if label, _ := commons.EtcdSnapshotWipeStep(commons.EtcdSnapshotDir); label != "wipe /var/lib/runos/etcd-snapshots" {
		t.Errorf("label = %q", label)
	}
}

// Finding 2151: the save bound kills etcdctl, and etcdctl then leaves its
// staging file <path>.part (etcd clientv3/snapshot/v3_snapshot.go). The free
// space here counts every file in the snapshot folder, so a stale staging file
// of 100 MiB makes the check fail unless the handler removes it first. The
// published pair stays as it was.
func TestUpgradeSnapshotClearsStagingFilesOfAKilledSave(t *testing.T) {
	const stale = 100 << 20
	need := uint64(4194304)*12/10 + snapshotSpareBytes
	setup := func(t *testing.T) *upgradeRecorder {
		rec := &upgradeRecorder{target: "1.35.9"}
		rec.install(t)
		dir := filepath.Dir(rec.snapshotFile())
		upgradeFreeBytes = func(string) (uint64, error) {
			used := uint64(0)
			entries, _ := os.ReadDir(dir)
			for _, e := range entries {
				if info, err := e.Info(); err == nil {
					used += uint64(info.Size())
				}
			}
			budget := need + 50<<20
			if used > budget {
				return 0, nil
			}
			return budget - used + uint64(len("earlier snapshot")) + 4096, nil
		}
		seedSnapshot(t, rec, seededFacts("1.35.4", true, true), "earlier snapshot")
		return rec
	}
	partFile := func(rec *upgradeRecorder) string { return rec.snapshotFile() + ".new.part" }
	writeSparse := func(t *testing.T, path string) {
		f, err := os.Create(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := f.Truncate(stale); err != nil {
			t.Fatal(err)
		}
		_ = f.Close()
	}

	t.Run("a killed save, then a retry", func(t *testing.T) {
		rec := setup(t)
		factsBefore := readFile(t, rec.factsFile())
		prev := rec.inject
		rec.inject = func(c string) (string, error, bool) {
			if strings.Contains(c, "[snapshot] [save]") {
				writeSparse(t, partFile(rec))
				return "", errors.New("etcdctl did not finish within 5m0s: context deadline exceeded"), true
			}
			if prev != nil {
				return prev(c)
			}
			return "", nil, false
		}
		first := runUpgrade(t, validUpgradeRequest())
		if first.FailedStep != "snapshot" || first.ChangesMade {
			t.Fatalf("attempt one = %+v, want a snapshot failure", first)
		}
		if _, err := os.Stat(partFile(rec)); !os.IsNotExist(err) {
			t.Errorf("the staging file of the killed save stayed: %v", err)
		}
		if b := readFile(t, rec.snapshotFile()); string(b) != etcdFile("earlier snapshot") {
			t.Errorf("the published snapshot changed: %q", b)
		}
		if b := readFile(t, rec.factsFile()); !bytes.Equal(b, factsBefore) {
			t.Errorf("the published facts changed: %s", b)
		}

		rec.inject = nil
		second := runUpgrade(t, validUpgradeRequest())
		if !second.Success || second.PreUpgradeSnapshot == nil || second.PreUpgradeSnapshot.Retained {
			t.Fatalf("the retry = %+v, want a success with a new snapshot", second)
		}
	})

	t.Run("staging files left by a crashed agent", func(t *testing.T) {
		rec := setup(t)
		writeSparse(t, partFile(rec))
		if err := os.WriteFile(rec.snapshotFile()+".new", []byte("half"), 0o600); err != nil {
			t.Fatal(err)
		}
		tmp := filepath.Join(filepath.Dir(rec.factsFile()), "."+preUpgradeFactsName+".123.tmp")
		if err := os.WriteFile(tmp, []byte("{"), 0o600); err != nil {
			t.Fatal(err)
		}
		got := runUpgrade(t, validUpgradeRequest())
		if !got.Success || got.PreUpgradeSnapshot == nil {
			t.Fatalf("result = %+v, want a success", got)
		}
		for _, p := range []string{partFile(rec), rec.snapshotFile() + ".new", tmp} {
			if _, err := os.Stat(p); !os.IsNotExist(err) {
				t.Errorf("%s stayed: %v", p, err)
			}
		}
	})

	t.Run("a kept snapshot leaves the folder as it is", func(t *testing.T) {
		rec := &upgradeRecorder{target: "1.35.9"}
		rec.install(t)
		seedSnapshot(t, rec, seededFacts("1.35.9", true, false), "first attempt")
		got := runUpgrade(t, validUpgradeRequest())
		if !got.Success || got.PreUpgradeSnapshot == nil || !got.PreUpgradeSnapshot.Retained {
			t.Fatalf("result = %+v, want a kept snapshot", got)
		}
		if b := readFile(t, rec.snapshotFile()); string(b) != etcdFile("first attempt") {
			t.Errorf("the kept snapshot changed: %q", b)
		}
	})
}

// Objective finding 433: etcdctl 3.3.25 (the Ubuntu 22.04 etcd-client) uses
// API v2 unless ETCDCTL_API=3 is set, and then refuses every call of the
// snapshot section ("Incorrect Usage", measured). The three calls go through
// the production runner to a real child process here, a fake etcdctl on PATH
// that records the environment it got.
func TestUpgradeSnapshotEtcdctlRunsWithAPI3(t *testing.T) {
	for _, parent := range []string{"unset", "2"} {
		t.Run("parent ETCDCTL_API "+parent, func(t *testing.T) {
			rec := &upgradeRecorder{target: "1.35.9"}
			rec.install(t)
			upgradeRunEtcdctl = commons.ExecuteEtcdctlTimeout // the production runner

			bin := t.TempDir()
			logFile := filepath.Join(bin, "calls.log")
			script := "#!/bin/sh\n" +
				"echo \"${ETCDCTL_API-unset}|${RUNOS_TEST_MARK-missing}|$*\" >> " + logFile + "\n" +
				"case \" $* \" in\n" +
				"  *\" endpoint status \"*) echo '" + fakeEndpointStatus + "';;\n" +
				"  *\" snapshot save \"*) for a; do last=$a; done; cp " + filepath.Join(bin, "saved.db") + " \"$last\"; echo saved;;\n" +
				"  *\" snapshot status \"*) echo '" + fakeSnapshotStatus + "';;\n" +
				"  *) exit 3;;\n" +
				"esac\n"
			if err := os.WriteFile(filepath.Join(bin, "saved.db"), []byte(etcdFile("etcd snapshot")), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(bin, "etcdctl"), []byte(script), 0o755); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
			t.Setenv("RUNOS_TEST_MARK", "kept")
			t.Setenv("ETCDCTL_API", "2")
			if parent == "unset" {
				if err := os.Unsetenv("ETCDCTL_API"); err != nil {
					t.Fatal(err)
				}
			}

			got := runUpgrade(t, validUpgradeRequest())
			calls := strings.Split(strings.TrimSpace(string(readFile(t, logFile))), "\n")
			if len(calls) != 3 {
				t.Fatalf("want 3 etcdctl calls, got %d: %q (result %+v)", len(calls), calls, got)
			}
			for i, want := range []string{"endpoint status", "snapshot save", "snapshot status"} {
				if !strings.HasPrefix(calls[i], "3|kept|") || !strings.Contains(calls[i], want) {
					t.Errorf("call %d = %q, want ETCDCTL_API=3, the parent environment, and %q", i, calls[i], want)
				}
			}
			if !got.Success || got.PreUpgradeSnapshot == nil {
				t.Errorf("result = %+v, want a success with a snapshot", got)
			}
		})
	}
}
