package agentstream

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/runos-official/nodeagent/commons"
	"github.com/runos-official/nodeagent/l2sec"
	"golang.org/x/sys/unix"
)

// Story 598, contract K10: the node keeps the outcome of each Kubernetes upgrade
// run in a record, and holds a lock for as long as the run is alive, so a reply
// that never arrives does not lose the facts a recovery needs.

// The two example records of the contract. A kubelet restart failure on a first
// control plane, and a pre-flight failure on a node with no readable version.
const (
	exampleKubeletRestartRecord = `{"schema":1,"runId":"0b6f5d0e-6a52-4c58-9d0b-2f4a8f1c7e11","targetVersion":"1.36.5","isFirstCp":true,"startedAt":"2026-01-01T10:00:00Z","state":"finished","step":"kubelet_restart","etcdImageAtStart":"registry.k8s.io/etcd:3.5.21-0","finishedAt":"2026-01-01T10:09:00Z","success":false,"changesMade":true,"failedStep":"kubelet_restart","kubeadmBackupDir":"/etc/kubernetes/tmp/kubeadm-backup-manifests-2026-01-01-10-04-00","preUpgradeSnapshot":{"path":"/var/lib/runos/etcd-snapshots/pre-upgrade.db","takenAt":"2026-01-01T10:01:00Z","revision":1200,"hash":"123456","totalKey":900,"sizeBytes":4096,"retained":false,"targetVersion":"1.36.5"},"previousVersion":"1.35.9"}`
	examplePreflightRecord      = `{"schema":1,"runId":"5a0c1d2e-0f3b-4b7a-8c9d-1e2f3a4b5c6d","targetVersion":"1.36.5","isFirstCp":true,"startedAt":"2026-01-01T10:00:00Z","state":"finished","step":"preflight","finishedAt":"2026-01-01T10:00:05Z","success":false,"changesMade":false,"failedStep":"preflight"}`
)

const (
	firstEtcdImage  = "registry.k8s.io/etcd:3.5.21-0"
	secondEtcdImage = "registry.k8s.io/etcd:3.6.4-0"
)

func etcdManifest(image string) string {
	return "apiVersion: v1\nkind: Pod\nmetadata:\n  name: etcd\nspec:\n  containers:\n  - name: etcd\n    image: " +
		image + "\n    command:\n    - etcd\n"
}

func writeEtcdManifest(t *testing.T, content string) {
	t.Helper()
	if err := os.WriteFile(upgradeEtcdManifest, []byte(content), 0o600); err != nil {
		t.Error(err)
	}
}

// onCommand runs fn when a recorded command contains match, and leaves the
// answer of the command as it was.
func onCommand(rec *upgradeRecorder, match string, fn func()) {
	prev := rec.inject
	rec.inject = func(c string) (string, error, bool) {
		if strings.Contains(c, match) {
			fn()
		}
		if prev != nil {
			return prev(c)
		}
		return "", nil, false
	}
}

// kubeadmWritesABackup makes the kubeadm step leave a manifest backup folder.
func kubeadmWritesABackup(t *testing.T, rec *upgradeRecorder) string {
	t.Helper()
	dir := filepath.Join(upgradeKubeadmTmpDir, "kubeadm-backup-manifests-2026-12-01-08-00-01")
	onCommand(rec, "argv: kubeadm [upgrade]", func() {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Error(err)
		}
		at := time.Now().Add(time.Minute)
		if err := os.Chtimes(dir, at, at); err != nil {
			t.Error(err)
		}
	})
	return dir
}

func failKubeletRestart(rec *upgradeRecorder) {
	injectOn(rec, "systemctl restart kubelet", "Failed to restart kubelet.service: Unit kubelet.service is masked.", errFakeEtcd, -1)
}

// readRecord reads the outcome record as plain JSON, so each test sees the
// names and types that a reader on the node sees.
func readRecord(t *testing.T, path string) map[string]any {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Errorf("the outcome record: %v", err)
		return map[string]any{}
	}
	out := map[string]any{}
	if err := json.Unmarshal(data, &out); err != nil {
		t.Errorf("the outcome record %q: %v", data, err)
	}
	return out
}

func names(m map[string]any) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func jsonObject(t *testing.T, v any) map[string]any {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]any{}
	if err := json.Unmarshal(data, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func replyObject(t *testing.T, msg *l2sec.FromNodeAgent) map[string]any {
	t.Helper()
	return jsonObject(t, upgradeResult(t, msg))
}

func sameJSON(a, b any) bool {
	x, _ := json.Marshal(a)
	y, _ := json.Marshal(b)
	return string(x) == string(y)
}

// lockIsHeld tries the lock from a second open of the file, as a reader does.
func lockIsHeld(t *testing.T, path string) bool {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Errorf("the lock file: %v", err)
		return false
	}
	defer f.Close()
	err = unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB)
	if err == nil {
		_ = unix.Flock(int(f.Fd()), unix.LOCK_UN)
		return false
	}
	if !errors.Is(err, unix.EWOULDBLOCK) {
		t.Errorf("flock: %v", err)
	}
	return true
}

// holdLock takes the upgrade lock as another holder would. The returned
// function releases it.
func holdLock(t *testing.T, path string) func() {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if err := unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	var once sync.Once
	release := func() {
		once.Do(func() {
			_ = unix.Flock(int(f.Fd()), unix.LOCK_UN)
			_ = f.Close()
		})
	}
	t.Cleanup(release)
	return release
}

// outcomeWrite is one write of the outcome record.
type outcomeWrite struct {
	state string
	step  string
}

// onOutcomeWrite wraps the atomic writer for the writes of the outcome record.
// before can refuse a write, and after runs when a write succeeded.
func onOutcomeWrite(t *testing.T, before func(outcomeWrite) error, after func(outcomeWrite)) *[]outcomeWrite {
	t.Helper()
	writes := &[]outcomeWrite{}
	prev := upgradeWriteAtomic
	upgradeWriteAtomic = func(path string, data []byte, mode os.FileMode) error {
		if filepath.Base(path) != upgradeOutcomeName {
			return prev(path, data, mode)
		}
		var raw struct{ State, Step string }
		if err := json.Unmarshal(data, &raw); err != nil {
			t.Errorf("outcome write %q: %v", data, err)
		}
		w := outcomeWrite{raw.State, raw.Step}
		*writes = append(*writes, w)
		if before != nil {
			if err := before(w); err != nil {
				return err
			}
		}
		if err := prev(path, data, mode); err != nil {
			return err
		}
		if after != nil {
			after(w)
		}
		return nil
	}
	return writes
}

// runUpgradeDelivered runs the handler core with a delivery step, as the stream
// does, and returns the delivered reply.
func runUpgradeDelivered(t *testing.T, req upgradeNodeK8sRequest, during func(*l2sec.FromNodeAgent)) *l2sec.FromNodeAgent {
	t.Helper()
	var delivered []*l2sec.FromNodeAgent
	left, err := upgradeNodeK8s(upgradeInstruction(t, req), &ProgressTagger{}, func(reply *l2sec.FromNodeAgent) {
		delivered = append(delivered, reply)
		if during != nil {
			during(reply)
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	if left != nil {
		t.Errorf("the handler returned a reply after it delivered one: %v", left)
	}
	if len(delivered) != 1 {
		t.Fatalf("%d replies delivered, want 1", len(delivered))
	}
	return delivered[0]
}

// Criterion 1: the upgrade fails at the kubelet restart after kubeadm, and the
// stream of the instruction ends before the reply is sent. The record on the
// node holds every fact of the dropped reply.
func TestUpgradeOutcomeSurvivesALostStream(t *testing.T) {
	rec := &upgradeRecorder{target: "1.35.9"}
	rec.install(t)
	backup := kubeadmWritesABackup(t, rec)
	failKubeletRestart(rec)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stream := &reconnectStream{incoming: make(chan *l2sec.ToNodeAgent), sent: make(chan *l2sec.FromNodeAgent, 100)}
	var done <-chan struct{}
	started := make(chan struct{})
	onCommand(rec, "systemctl restart kubelet", func() {
		<-started
		close(stream.incoming) // the stream ends while the upgrade runs
		<-done
	})
	var dropped *l2sec.FromNodeAgent
	finished := make(chan struct{})
	done = startInstructionStreamHandler(ctx, stream, func(in *l2sec.ToNodeAgent, send func(*l2sec.FromNodeAgent) error) *l2sec.FromNodeAgent {
		defer close(finished)
		return handleInstructionWithSend(in, func(msg *l2sec.FromNodeAgent) error {
			if msg.Type == UpgradeNodeK8sResponseType {
				dropped = msg
			}
			return send(msg)
		})
	})
	defer SetGlobalStream(nil)
	close(started)
	stream.incoming <- upgradeInstruction(t, validUpgradeRequest())
	select {
	case <-finished:
	case <-time.After(10 * time.Second):
		t.Fatal("the upgrade did not finish")
	}

	got := readRecord(t, rec.outcomeFile())
	for name, want := range map[string]any{"state": "finished", "success": false, "failedStep": "kubelet_restart",
		"changesMade": true, "kubeadmBackupDir": backup, "step": "kubelet_restart"} {
		if got[name] != want {
			t.Errorf("record %s = %v, want %v", name, got[name], want)
		}
	}
	for len(stream.sent) > 0 {
		if msg := <-stream.sent; msg.Type == UpgradeNodeK8sResponseType {
			t.Fatalf("the reply reached the ended stream: %v", msg)
		}
	}
	if dropped == nil {
		t.Fatal("the handler offered no reply to the stream")
	}
	reply := replyObject(t, dropped)
	for _, name := range []string{"success", "failedStep", "changesMade", "kubeadmBackupDir", "preUpgradeSnapshot", "previousVersion"} {
		if reply[name] == nil || !sameJSON(got[name], reply[name]) {
			t.Errorf("record %s = %v, the dropped reply has %v", name, got[name], reply[name])
		}
	}
	if lockIsHeld(t, rec.lockFile()) {
		t.Error("the lock is still held after the run")
	}
}

// The stream sends the reply of an upgrade once, from inside the handler, with
// the tag of the instruction.
func TestUpgradeReplyIsSentOnceOnTheOriginatingStream(t *testing.T) {
	rec := &upgradeRecorder{target: "1.35.9"}
	rec.install(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stream := &reconnectStream{incoming: make(chan *l2sec.ToNodeAgent), sent: make(chan *l2sec.FromNodeAgent, 100)}
	handled := make(chan *l2sec.FromNodeAgent, 1)
	heldAtSend := make(chan bool, 1)
	done := startInstructionStreamHandler(ctx, stream, func(in *l2sec.ToNodeAgent, send func(*l2sec.FromNodeAgent) error) *l2sec.FromNodeAgent {
		left := handleInstructionWithSend(in, func(msg *l2sec.FromNodeAgent) error {
			if msg.Type == UpgradeNodeK8sResponseType {
				heldAtSend <- lockIsHeld(t, rec.lockFile())
			}
			return send(msg)
		})
		handled <- left
		return left
	})
	defer SetGlobalStream(nil)
	stream.incoming <- upgradeInstruction(t, validUpgradeRequest())
	select {
	case left := <-handled:
		if left != nil {
			t.Errorf("the pool got a second reply to send: %v", left)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the upgrade did not finish")
	}
	select {
	case held := <-heldAtSend:
		if !held {
			t.Error("the lock was free while the reply was sent")
		}
	default:
		t.Error("no reply was sent from the handler")
	}
	time.Sleep(50 * time.Millisecond)
	replies := 0
	for len(stream.sent) > 0 {
		if msg := <-stream.sent; msg.Type == UpgradeNodeK8sResponseType {
			replies++
			if msg.Tag != "t1" {
				t.Errorf("reply tag %q, want t1", msg.Tag)
			}
			if !upgradeResult(t, msg).Success {
				t.Errorf("reply = %+v", upgradeResult(t, msg))
			}
		}
	}
	if replies != 1 {
		t.Errorf("%d upgrade replies on the stream, want 1", replies)
	}
	cancel()
	close(stream.incoming)
	<-done
}

// Criterion 2: the records of the real handler have exactly the names of the two
// example records.
func TestUpgradeOutcomeHasTheNamesOfTheContractExamples(t *testing.T) {
	example := func(s string) map[string]any {
		out := map[string]any{}
		if err := json.Unmarshal([]byte(s), &out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	t.Run("kubelet restart failure", func(t *testing.T) {
		rec := &upgradeRecorder{target: "1.35.9"}
		rec.install(t)
		writeEtcdManifest(t, etcdManifest(firstEtcdImage))
		kubeadmWritesABackup(t, rec)
		failKubeletRestart(rec)
		runUpgrade(t, validUpgradeRequest())
		got, want := readRecord(t, rec.outcomeFile()), example(exampleKubeletRestartRecord)
		if !slices.Equal(names(got), names(want)) {
			t.Errorf("record names %q, want %q", names(got), names(want))
		}
		snap, _ := got["preUpgradeSnapshot"].(map[string]any)
		wantSnap := want["preUpgradeSnapshot"].(map[string]any)
		if !slices.Equal(names(snap), names(wantSnap)) {
			t.Errorf("snapshot names %q, want %q", names(snap), names(wantSnap))
		}
		for name, v := range wantSnap {
			if fmt.Sprintf("%T", snap[name]) != fmt.Sprintf("%T", v) {
				t.Errorf("preUpgradeSnapshot.%s is %T, want %T", name, snap[name], v)
			}
		}
		for name, v := range want {
			if fmt.Sprintf("%T", got[name]) != fmt.Sprintf("%T", v) {
				t.Errorf("%s is %T, want %T", name, got[name], v)
			}
		}
	})
	t.Run("preflight failure with no readable version", func(t *testing.T) {
		rec := &upgradeRecorder{target: "1.35.9", worker: true}
		rec.install(t)
		injectOn(rec, "kubelet --version", "kubelet: not found", errFakeEtcd, -1)
		injectOn(rec, "[https://pkgs.k8s.io]", "curl: (6) Could not resolve host", errFakeEtcd, -1)
		installUpgradeFakeClock(t)
		runUpgrade(t, validUpgradeRequest())
		got, want := readRecord(t, rec.outcomeFile()), example(examplePreflightRecord)
		if !slices.Equal(names(got), names(want)) {
			t.Errorf("record names %q, want %q", names(got), names(want))
		}
		for name, v := range want {
			if fmt.Sprintf("%T", got[name]) != fmt.Sprintf("%T", v) {
				t.Errorf("%s is %T, want %T", name, got[name], v)
			}
		}
	})
}

// Criterion 2: every present result field equals the reply of the same run, an
// empty reply value has no name, and neither the reply message nor command
// output reaches the file.
func TestUpgradeOutcomeEqualsTheReply(t *testing.T) {
	const marker = "MARKER-command-output-7f3a"
	cases := []struct {
		name    string
		setup   func(t *testing.T, rec *upgradeRecorder)
		success bool
		step    string
	}{
		{"success", func(_ *testing.T, rec *upgradeRecorder) {
			answerOn(rec, commons.AptGetShell("update"), marker)
		}, true, "ready_wait"},
		{"failure before any change", func(_ *testing.T, rec *upgradeRecorder) {
			injectOn(rec, "[endpoint] [status]", marker, errFakeEtcd, -1)
		}, false, "snapshot"},
		{"failure after kubeadm", func(t *testing.T, rec *upgradeRecorder) {
			kubeadmWritesABackup(t, rec)
			injectOn(rec, commons.AptGetShell("install -y 'kubelet="), marker, errFakeApt, -1)
		}, false, "kubelet_package"},
	}
	optional := []string{"previousVersion", "newVersion", "failedStep", "reason", "kubeadmBackupDir", "preUpgradeSnapshot"}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := &upgradeRecorder{target: "1.35.9"}
			rec.install(t)
			tc.setup(t, rec)
			var raw []byte
			msg := runUpgradeDelivered(t, validUpgradeRequest(), func(*l2sec.FromNodeAgent) {
				raw, _ = os.ReadFile(rec.outcomeFile())
			})
			reply := replyObject(t, msg)
			got := readRecord(t, rec.outcomeFile())
			if reply["success"] != tc.success {
				t.Fatalf("reply = %v", reply)
			}
			if got["schema"] != float64(1) || got["state"] != "finished" || got["step"] != tc.step ||
				got["targetVersion"] != "1.35.9" || got["isFirstCp"] != true {
				t.Errorf("record = %v", got)
			}
			if id, _ := got["runId"].(string); uuid.Validate(id) != nil {
				t.Errorf("runId %v is not a UUID", got["runId"])
			}
			for _, name := range []string{"startedAt", "finishedAt"} {
				s, _ := got[name].(string)
				at, err := time.Parse(time.RFC3339, s)
				if err != nil || at.UTC().Format("2006-01-02T15:04:05Z") != s {
					t.Errorf("%s %q is not RFC 3339 UTC with whole seconds", name, s)
				}
			}
			for _, name := range []string{"success", "changesMade"} {
				if got[name] != reply[name] {
					t.Errorf("record %s = %v, reply %v", name, got[name], reply[name])
				}
			}
			for _, name := range optional {
				want := reply[name]
				value, present := got[name]
				if want == nil || want == "" {
					if present {
						t.Errorf("record has %s = %v, the reply value is empty", name, value)
					}
					continue
				}
				if !sameJSON(value, want) {
					t.Errorf("record %s = %v, reply %v", name, value, want)
				}
			}
			if strings.Contains(string(raw), `""`) {
				t.Errorf("the record writes an empty string: %s", raw)
			}
			message, _ := reply["message"].(string)
			if !tc.success && !strings.Contains(message, marker) {
				t.Fatalf("the test is void: the reply message %q lacks the marker", message)
			}
			if strings.Contains(string(raw), marker) || strings.Contains(string(raw), message) || strings.Contains(string(raw), `"message"`) {
				t.Errorf("the record holds message text or command output: %s", raw)
			}
			final, _ := os.ReadFile(rec.outcomeFile())
			if string(final) != string(raw) {
				t.Errorf("the record changed after the delivery: %s", final)
			}
		})
	}
}

// Criterion 3: W1 is on the node before the first command, and each run has its
// own runId.
func TestUpgradeOutcomeIsWrittenBeforeTheFirstCommand(t *testing.T) {
	ids := map[string]bool{}
	for run := 0; run < 2; run++ {
		rec := &upgradeRecorder{target: "1.35.9"}
		rec.install(t)
		writeEtcdManifest(t, etcdManifest(firstEtcdImage))
		seen := 0
		rec.inject = func(string) (string, error, bool) {
			if seen++; seen == 1 {
				got := readRecord(t, rec.outcomeFile())
				want := []string{"etcdImageAtStart", "isFirstCp", "runId", "schema", "startedAt", "state", "step", "targetVersion"}
				if !slices.Equal(names(got), want) {
					t.Errorf("W1 names %q, want %q", names(got), want)
				}
				if got["state"] != "running" || got["step"] != "preflight" || got["etcdImageAtStart"] != firstEtcdImage {
					t.Errorf("W1 = %v", got)
				}
				id, _ := got["runId"].(string)
				ids[id] = true
			}
			return "", nil, false
		}
		runUpgrade(t, validUpgradeRequest())
		if seen == 0 {
			t.Fatal("no command ran")
		}
	}
	if len(ids) != 2 {
		t.Errorf("run ids %v, want two different ids", ids)
	}
}

// Ruling G12: every later write keeps the etcd image of W1, whatever the
// manifest says by then.
func TestUpgradeOutcomeKeepsTheEtcdImageOfTheStart(t *testing.T) {
	rec := &upgradeRecorder{target: "1.35.9"}
	rec.install(t)
	writeEtcdManifest(t, etcdManifest(firstEtcdImage))
	onCommand(rec, "kubelet --version", func() { writeEtcdManifest(t, etcdManifest(secondEtcdImage)) })
	var images []any
	writes := onOutcomeWrite(t, nil, func(outcomeWrite) {
		images = append(images, readRecord(t, rec.outcomeFile())["etcdImageAtStart"])
	})
	if got := runUpgrade(t, validUpgradeRequest()); !got.Success {
		t.Fatalf("result = %+v", got)
	}
	if len(*writes) != 11 {
		t.Errorf("%d writes %v, want W1, nine W2 and W3", len(*writes), *writes)
	}
	for i, image := range images {
		if image != firstEtcdImage {
			t.Errorf("write %d holds etcdImageAtStart %v, want %s", i, image, firstEtcdImage)
		}
	}
}

// Ruling G12: a node with no readable etcd image has no etcdImageAtStart, and
// the upgrade goes on.
func TestUpgradeOutcomeOmitsAnUnreadableEtcdImage(t *testing.T) {
	cases := []struct {
		name   string
		worker bool
		setup  func(t *testing.T)
	}{
		{"no manifest", true, func(*testing.T) {}},
		{"not YAML", false, func(t *testing.T) { writeEtcdManifest(t, "spec: [unclosed\n\t:::") }},
		{"no etcd container", false, func(t *testing.T) {
			writeEtcdManifest(t, "spec:\n  containers:\n  - name: other\n    image: "+firstEtcdImage+"\n")
		}},
		{"etcd container with no image", false, func(t *testing.T) {
			writeEtcdManifest(t, "spec:\n  containers:\n  - name: etcd\n")
		}},
		{"manifest cannot be read", false, func(t *testing.T) {
			if err := os.Remove(upgradeEtcdManifest); err != nil {
				t.Fatal(err)
			}
			if err := os.Mkdir(upgradeEtcdManifest, 0o700); err != nil {
				t.Fatal(err)
			}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := &upgradeRecorder{target: "1.35.9", worker: tc.worker}
			rec.install(t)
			tc.setup(t)
			req := validUpgradeRequest()
			req.IsFirstCp = !tc.worker
			if got := runUpgrade(t, req); !got.Success {
				t.Fatalf("result = %+v", got)
			}
			got := readRecord(t, rec.outcomeFile())
			if v, present := got["etcdImageAtStart"]; present || got["state"] != "finished" {
				t.Errorf("record etcdImageAtStart = %v (present %t), state %v", v, present, got["state"])
			}
		})
	}
}

// The first command of each step of the handler.
func firstCommandOfStep() map[string]string {
	return map[string]string{
		"preflight":       "sh: kubelet --version",
		"snapshot":        "[endpoint] [status]",
		"repo":            "argv: mkdir [-p] [/etc/apt/keyrings]",
		"kubeadm_package": "sh: " + commons.AptMarkPresentCommand("unhold", commons.UpgradeMovedPackages),
		"kubeadm_upgrade": "argv: kubeadm [upgrade] [apply]",
		"kubelet_package": "sh: apt-mark unhold kubelet kubectl",
		"containerd":      "sh: dpkg-query -W -f='${Version}' containerd",
		"helm":            "sh: helm version --short --client",
		"kubelet_restart": "sh: systemctl daemon-reload && systemctl restart kubelet",
		"ready_wait":      "kubeletVersion",
	}
}

// Criteria 4 and 7: while each step runs, the record names that step and the
// lock is held.
func TestUpgradeOutcomeNamesEachStepWhileItRuns(t *testing.T) {
	commandsOf := firstCommandOfStep()
	if len(commandsOf) != len(upgradeFailedSteps) {
		t.Fatalf("%d step commands for %d steps", len(commandsOf), len(upgradeFailedSteps))
	}
	for _, step := range upgradeFailedSteps {
		t.Run(step, func(t *testing.T) {
			rec := &upgradeRecorder{target: "1.35.9"}
			rec.install(t)
			seen := false
			onCommand(rec, commandsOf[step], func() {
				if seen {
					return
				}
				seen = true
				got := readRecord(t, rec.outcomeFile())
				if got["step"] != step || got["state"] != "running" {
					t.Errorf("while %q runs the record says state %v step %v, want running %s",
						commandsOf[step], got["state"], got["step"], step)
				}
				if !lockIsHeld(t, rec.lockFile()) {
					t.Errorf("the lock is free in step %s", step)
				}
			})
			if got := runUpgrade(t, validUpgradeRequest()); !got.Success {
				t.Fatalf("result = %+v", got)
			}
			if !seen {
				t.Fatalf("%q did not run; commands:\n%s", commandsOf[step], strings.Join(rec.commands, "\n"))
			}
			if lockIsHeld(t, rec.lockFile()) {
				t.Error("the lock is held after the run")
			}
		})
	}
}

// Criterion 5: a failed W1 ends the upgrade before any command.
func TestUpgradeFailedFirstWriteRunsNoCommand(t *testing.T) {
	cases := []struct {
		name  string
		setup func(t *testing.T, rec *upgradeRecorder)
		// finished is true when W3 can still write.
		finished bool
	}{
		{"the first write fails once", func(t *testing.T, _ *upgradeRecorder) {
			n := 0
			onOutcomeWrite(t, func(outcomeWrite) error {
				if n++; n == 1 {
					return errors.New("disk full")
				}
				return nil
			}, nil)
		}, true},
		{"the record folder cannot be made", func(t *testing.T, _ *upgradeRecorder) {
			if err := os.MkdirAll(filepath.Dir(upgradeOutcomeDir), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(upgradeOutcomeDir, []byte("not a folder"), 0o600); err != nil {
				t.Fatal(err)
			}
		}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := &upgradeRecorder{target: "1.35.9"}
			rec.install(t)
			tc.setup(t, rec)
			got := upgradeResult(t, runUpgradeDelivered(t, validUpgradeRequest(), nil))
			if got.Success || got.FailedStep != "preflight" || got.ChangesMade || got.Reason != "outcome_record_failed" {
				t.Fatalf("result = %+v, want preflight, no change, outcome_record_failed", got)
			}
			if len(rec.commands) != 0 {
				t.Errorf("commands ran after a failed first write:\n%s", strings.Join(rec.commands, "\n"))
			}
			if tc.finished {
				r := readRecord(t, rec.outcomeFile())
				if r["state"] != "finished" || r["reason"] != "outcome_record_failed" || r["failedStep"] != "preflight" {
					t.Errorf("record = %v", r)
				}
			}
			if lockIsHeld(t, rec.lockFile()) {
				t.Error("the lock is held after the run")
			}
		})
	}
}

// Criterion 5: when the record cannot name the kubeadm step, kubeadm does not
// start, and no node fact says that it did.
func TestUpgradeFailedKubeadmStepWriteStopsBeforeKubeadm(t *testing.T) {
	for _, first := range []bool{true, false} {
		t.Run(fmt.Sprintf("isFirstCp=%t", first), func(t *testing.T) {
			rec := &upgradeRecorder{target: "1.35.9"}
			rec.install(t)
			onOutcomeWrite(t, func(w outcomeWrite) error {
				if w.state == "running" && w.step == "kubeadm_upgrade" {
					return errors.New("disk full")
				}
				return nil
			}, nil)
			req := validUpgradeRequest()
			req.IsFirstCp = first
			got := runUpgrade(t, req)
			if got.Success || got.FailedStep != "kubeadm_package" || !got.ChangesMade ||
				got.Reason != "outcome_record_failed" || got.KubeadmBackupDir != "" {
				t.Fatalf("result = %+v, want kubeadm_package, outcome_record_failed", got)
			}
			if indexOf(rec.commands, "argv: kubeadm [upgrade]") >= 0 || indexOf(rec.commands, "facts: reached=true") >= 0 {
				t.Errorf("kubeadm started or the facts say so:\n%s", strings.Join(rec.commands, "\n"))
			}
			if readFacts(t, rec).ReachedKubeadmUpgrade {
				t.Error("pre-upgrade.json says that the kubeadm step was reached")
			}
			// The safety nets still hold the packages.
			if indexOf(rec.commands, commons.AptMarkPresentCommand("hold", commons.KubernetesHeldPackages)) < 0 {
				t.Errorf("kubeadm, kubelet and kubectl were not held again:\n%s", strings.Join(rec.commands, "\n"))
			}
			r := readRecord(t, rec.outcomeFile())
			if r["state"] != "finished" || r["step"] != "kubeadm_package" || r["failedStep"] != "kubeadm_package" ||
				r["reason"] != "outcome_record_failed" {
				t.Errorf("record = %v", r)
			}
		})
	}
}

// Criterion 5: any other failed write is logged and the upgrade completes.
func TestUpgradeOtherFailedWritesDoNotStopTheUpgrade(t *testing.T) {
	failing := []outcomeWrite{{"finished", "ready_wait"}}
	for _, step := range upgradeFailedSteps {
		if step != "preflight" && step != "kubeadm_upgrade" {
			failing = append(failing, outcomeWrite{"running", step})
		}
	}
	for _, bad := range failing {
		t.Run(bad.state+" "+bad.step, func(t *testing.T) {
			rec := &upgradeRecorder{target: "1.35.9"}
			rec.install(t)
			failed := 0
			onOutcomeWrite(t, func(w outcomeWrite) error {
				if w == bad {
					failed++
					return errors.New("disk full")
				}
				return nil
			}, nil)
			var lines []string
			progress := &ProgressTagger{send: func(msg *l2sec.FromNodeAgent) error {
				lines = append(lines, decodeUpgradeLog(t, msg))
				return nil
			}}
			resp, err := handleUpgradeNodeK8s(upgradeInstruction(t, validUpgradeRequest()), progress)
			if err != nil {
				t.Fatal(err)
			}
			if got := upgradeResult(t, resp); !got.Success || got.Reason != "" || failed != 1 {
				t.Fatalf("result = %+v after %d failed writes", got, failed)
			}
			warned := 0
			for _, l := range lines {
				if strings.Contains(l, "upgrade outcome record") && strings.Contains(l, "disk full") {
					warned++
				}
			}
			if warned != 1 {
				t.Errorf("%d warnings in the upgrade log, want 1: %q", warned, lines)
			}
			want := "finished"
			if bad.state == "finished" {
				want = "running"
			}
			if r := readRecord(t, rec.outcomeFile()); r["state"] != want {
				t.Errorf("record = %v, want state %s", r, want)
			}
		})
	}
}

func decodeUpgradeLog(t *testing.T, msg *l2sec.FromNodeAgent) string {
	t.Helper()
	var line upgradeNodeK8sLog
	data, err := base64.StdEncoding.DecodeString(msg.JsonB64)
	if err == nil {
		err = json.Unmarshal(data, &line)
	}
	if err != nil {
		t.Errorf("upgrade log line: %v", err)
	}
	return line.Message
}

// Criterion 6: W3 is on the node before the reply is sent.
func TestUpgradeOutcomeIsFinishedBeforeTheReplyIsSent(t *testing.T) {
	rec := &upgradeRecorder{target: "1.35.9"}
	rec.install(t)
	failKubeletRestart(rec)
	runUpgradeDelivered(t, validUpgradeRequest(), func(*l2sec.FromNodeAgent) {
		if r := readRecord(t, rec.outcomeFile()); r["state"] != "finished" || r["failedStep"] != "kubelet_restart" {
			t.Errorf("record at the send = %v", r)
		}
		if !lockIsHeld(t, rec.lockFile()) {
			t.Error("the lock is free during the send")
		}
	})
	if lockIsHeld(t, rec.lockFile()) {
		t.Error("the lock is held after the run")
	}
}

// Criterion 6: a send that fails changes nothing in the record.
func TestUpgradeOutcomeIsWrittenWhenTheSendFails(t *testing.T) {
	rec := &upgradeRecorder{target: "1.35.9"}
	rec.install(t)
	attempts := 0
	left := handleInstructionWithSend(upgradeInstruction(t, validUpgradeRequest()), func(msg *l2sec.FromNodeAgent) error {
		if msg.Type == UpgradeNodeK8sResponseType {
			attempts++
		}
		return errors.New("transport is closing")
	})
	if left != nil || attempts != 1 {
		t.Errorf("left = %v after %d send attempts, want one attempt and no second reply", left, attempts)
	}
	if r := readRecord(t, rec.outcomeFile()); r["state"] != "finished" || r["success"] != true {
		t.Errorf("record = %v", r)
	}
	if lockIsHeld(t, rec.lockFile()) {
		t.Error("the lock is held after a failed send")
	}
}

// Criterion 7: the lock is free after a panic in the handler, and the record
// stays at running, which a reader derives as interrupted.
func TestUpgradeLockIsFreeAfterAPanic(t *testing.T) {
	rec := &upgradeRecorder{target: "1.35.9"}
	rec.install(t)
	onCommand(rec, "argv: mkdir", func() { panic("runner broke") })
	delivered := 0
	func() {
		defer func() {
			if recover() == nil {
				t.Error("the panic did not reach the caller")
			}
		}()
		_, _ = upgradeNodeK8s(upgradeInstruction(t, validUpgradeRequest()), &ProgressTagger{},
			func(*l2sec.FromNodeAgent) { delivered++ })
	}()
	if delivered != 0 {
		t.Error("a panicked run delivered a reply")
	}
	if lockIsHeld(t, rec.lockFile()) {
		t.Error("the lock is held after a panic")
	}
	if r := readRecord(t, rec.outcomeFile()); r["state"] != "running" || r["step"] != "repo" {
		t.Errorf("record = %v, want running at repo", r)
	}
}

// Criterion 7: the lock is free after a failed run.
func TestUpgradeLockIsFreeAfterAFailedRun(t *testing.T) {
	rec := &upgradeRecorder{target: "1.35.9"}
	rec.install(t)
	failKubeletRestart(rec)
	runUpgrade(t, validUpgradeRequest())
	if lockIsHeld(t, rec.lockFile()) {
		t.Error("the lock is held after a failed run")
	}
}

// Criterion 7: a second upgrade is refused while the first one runs, and leaves
// the record of the first one as it is.
func TestUpgradeSecondRunIsRefusedWhileTheFirstRuns(t *testing.T) {
	rec := &upgradeRecorder{target: "1.35.9"}
	rec.install(t)
	if upgradeLockWait != 10*time.Second {
		t.Errorf("lock wait %s, want 10s", upgradeLockWait)
	}
	upgradeLockWait = 100 * time.Millisecond
	entered, release := make(chan struct{}), make(chan struct{})
	var blocked atomic.Bool
	onCommand(rec, "argv: mkdir", func() {
		if blocked.CompareAndSwap(false, true) {
			close(entered)
			<-release
		}
	})
	first := make(chan upgradeNodeK8sResponse, 1)
	go func() {
		resp, _ := handleUpgradeNodeK8s(upgradeInstruction(t, validUpgradeRequest()), &ProgressTagger{})
		first <- upgradeResult(t, resp)
	}()
	select {
	case <-entered:
	case <-time.After(10 * time.Second):
		t.Fatal("the first upgrade did not reach the repo step")
	}
	before := readFile(t, rec.outcomeFile())
	ran := len(rec.commands)

	req := validUpgradeRequest()
	req.TargetKubernetesVersion = "1.35.10"
	got := upgradeResult(t, runUpgradeDelivered(t, req, nil))
	if got.Success || got.FailedStep != "preflight" || got.ChangesMade || got.Reason != "upgrade_already_running" {
		t.Errorf("second run = %+v, want preflight, upgrade_already_running", got)
	}
	if len(rec.commands) != ran {
		t.Errorf("the refused run ran commands: %q", rec.commands[ran:])
	}
	if after := readFile(t, rec.outcomeFile()); string(after) != string(before) {
		t.Errorf("the refused run changed the record:\n%s\n%s", before, after)
	}
	close(release)
	select {
	case r := <-first:
		if !r.Success {
			t.Errorf("the first run = %+v", r)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the first upgrade did not finish")
	}
}

// Criterion 7: a reader holds the lock for a moment. The upgrade waits and runs.
func TestUpgradeWaitsForAShortLockHolder(t *testing.T) {
	rec := &upgradeRecorder{target: "1.35.9"}
	rec.install(t)
	release := holdLock(t, rec.lockFile())
	timer := time.AfterFunc(300*time.Millisecond, release)
	defer timer.Stop()
	start := time.Now()
	if got := runUpgrade(t, validUpgradeRequest()); !got.Success {
		t.Fatalf("result = %+v", got)
	}
	if time.Since(start) < 250*time.Millisecond {
		t.Error("the upgrade did not wait for the lock")
	}
}

// Criterion 7: an unusable lock file refuses the upgrade with no command.
func TestUpgradeRefusesAnUnusableLockFile(t *testing.T) {
	rec := &upgradeRecorder{target: "1.35.9"}
	rec.install(t)
	if err := os.MkdirAll(rec.lockFile(), 0o755); err != nil {
		t.Fatal(err)
	}
	got := upgradeResult(t, runUpgradeDelivered(t, validUpgradeRequest(), nil))
	if got.Success || got.FailedStep != "preflight" || got.ChangesMade || got.Reason != "outcome_record_failed" {
		t.Fatalf("result = %+v, want preflight, outcome_record_failed", got)
	}
	if !strings.Contains(got.Message, upgradeLockPath) {
		t.Errorf("message %q does not name the lock file", got.Message)
	}
	if len(rec.commands) != 0 {
		t.Errorf("commands ran: %q", rec.commands)
	}
	if _, err := os.Stat(rec.outcomeFile()); !os.IsNotExist(err) {
		t.Errorf("a refused run wrote a record: %v", err)
	}
}

// A payload that the agent does not accept takes no lock and writes no record.
func TestUpgradeMalformedPayloadWritesNoRecord(t *testing.T) {
	rec := &upgradeRecorder{target: "1.35.9"}
	rec.install(t)
	req := validUpgradeRequest()
	req.TargetHelmVersion = "x;id"
	delivered := 0
	reply, err := upgradeNodeK8s(upgradeInstruction(t, req), &ProgressTagger{}, func(*l2sec.FromNodeAgent) { delivered++ })
	if err != nil || reply == nil || delivered != 0 {
		t.Fatalf("reply = %v, err %v, %d deliveries; want the reply returned to the caller", reply, err, delivered)
	}
	for _, path := range []string{rec.outcomeFile(), rec.lockFile()} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Errorf("%s exists after a malformed payload: %v", path, err)
		}
	}
}

// Criterion 8: private modes, also on a folder that existed with other modes.
func TestUpgradeOutcomeModes(t *testing.T) {
	rec := &upgradeRecorder{target: "1.35.9"}
	rec.install(t)
	if err := os.MkdirAll(upgradeOutcomeDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(upgradeOutcomeDir, 0o755); err != nil {
		t.Fatal(err)
	}
	runUpgrade(t, validUpgradeRequest())
	for path, want := range map[string]os.FileMode{upgradeOutcomeDir: 0o700, rec.outcomeFile(): 0o600} {
		st, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if st.Mode().Perm() != want {
			t.Errorf("%s mode %o, want %o", path, st.Mode().Perm(), want)
		}
	}
	// A new parent folder keeps the usual mode: other RunOS files live in it.
	st, err := os.Stat(filepath.Dir(upgradeOutcomeDir))
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm()&0o055 != 0o055 {
		t.Errorf("parent folder mode %o", st.Mode().Perm())
	}
}

// Criterion 8: a write that stops between the temporary file and the rename
// leaves the previous record readable, and the next run removes what it left.
func TestUpgradeOutcomeWriteIsAtomic(t *testing.T) {
	rec := &upgradeRecorder{target: "1.35.9"}
	rec.install(t)
	runUpgrade(t, validUpgradeRequest())
	previous := readFile(t, rec.outcomeFile())

	realRename := atomicRename
	stopped := false
	atomicRename = func(from, to string) error {
		if filepath.Base(to) != upgradeOutcomeName {
			return realRename(from, to)
		}
		stopped = true
		if _, err := os.Stat(from); err != nil {
			t.Errorf("no temporary file before the rename: %v", err)
		}
		panic("the process stops here")
	}
	func() {
		defer func() { _ = recover() }()
		runUpgrade(t, validUpgradeRequest())
	}()
	if !stopped {
		t.Fatal("the record is not published by a rename")
	}
	if got := readFile(t, rec.outcomeFile()); string(got) != string(previous) {
		t.Errorf("the previous record changed:\n%s\n%s", previous, got)
	}
	leftovers := func() []string {
		m, _ := filepath.Glob(filepath.Join(upgradeOutcomeDir, ".outcome.json.*.tmp"))
		return m
	}
	if len(leftovers()) != 1 {
		t.Fatalf("temporary files %q, want the one of the stopped write", leftovers())
	}
	if lockIsHeld(t, rec.lockFile()) {
		t.Error("the lock is held after the stopped write")
	}
	atomicRename = realRename
	runUpgrade(t, validUpgradeRequest())
	if len(leftovers()) != 0 {
		t.Errorf("temporary files stayed: %q", leftovers())
	}
}

// The environment of the helper process.
const (
	helperModeEnv = "NODEAGENT_TEST_UPGRADE_HELPER"
	helperRootEnv = "NODEAGENT_TEST_UPGRADE_ROOT"
	helperReady   = "ready"
	readerPrefix  = "READER:"
)

// readerView is what a reader of the record learns.
type readerView struct {
	State string `json:"state"`
	// LockHeld is nil when the reader cannot know.
	LockHeld *bool  `json:"lockHeld"`
	LockFile string `json:"lockFile"`
}

// readAsAReader is the reader protocol that docs/maintenance.md states: try the
// lock, read while holding it, release. It never creates the lock file.
func readAsAReader(lockPath, recordPath string) readerView {
	state := func() string {
		data, err := os.ReadFile(recordPath)
		if errors.Is(err, os.ErrNotExist) {
			return "none"
		}
		var r struct {
			State string `json:"state"`
		}
		if err != nil || json.Unmarshal(data, &r) != nil {
			return "unreadable"
		}
		return r.State
	}
	held, free := true, false
	for round := 0; round < 3; round++ {
		f, err := os.Open(lockPath)
		if errors.Is(err, os.ErrNotExist) {
			s := state()
			if _, err := os.Stat(lockPath); errors.Is(err, os.ErrNotExist) {
				return readerView{State: s, LockHeld: &free, LockFile: "absent"}
			}
			continue
		}
		if err != nil {
			return readerView{State: state()}
		}
		defer f.Close()
		switch err := unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB); {
		case err == nil:
			s := state()
			_ = unix.Flock(int(f.Fd()), unix.LOCK_UN)
			return readerView{State: s, LockHeld: &free, LockFile: "present"}
		case errors.Is(err, unix.EWOULDBLOCK):
			return readerView{State: state(), LockHeld: &held, LockFile: "present"}
		default:
			return readerView{State: state()}
		}
	}
	return readerView{State: state()}
}

// TestUpgradeOutcomeHelperProcess is not a test. The tests below start the test
// binary again to get a second process: a reader, or an agent that is killed.
func TestUpgradeOutcomeHelperProcess(t *testing.T) {
	root := os.Getenv(helperRootEnv)
	switch os.Getenv(helperModeEnv) {
	case "reader":
		rec := &upgradeRecorder{root: root}
		data, _ := json.Marshal(readAsAReader(rec.lockFile(), rec.outcomeFile()))
		fmt.Println(readerPrefix + string(data))
	case "agent":
		rec := &upgradeRecorder{target: "1.35.9", root: root}
		rec.install(t)
		onCommand(rec, "argv: kubeadm [upgrade] [apply]", func() {
			if err := os.WriteFile(filepath.Join(root, helperReady), nil, 0o600); err != nil {
				t.Error(err)
			}
			time.Sleep(time.Minute) // the parent kills this process long before
			os.Exit(1)
		})
		runUpgrade(t, validUpgradeRequest())
	default:
		t.Skip("helper process of the upgrade outcome tests")
	}
}

func helperCommand(ctx context.Context, mode, root string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestUpgradeOutcomeHelperProcess$", "-test.timeout=90s")
	cmd.Env = append(os.Environ(), helperModeEnv+"="+mode, helperRootEnv+"="+root)
	return cmd
}

// readFromASecondProcess runs the reader protocol in another process.
func readFromASecondProcess(t *testing.T, root string) readerView {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	out, err := helperCommand(ctx, "reader", root).CombinedOutput()
	if err != nil {
		t.Errorf("reader process: %v (%s)", err, out)
		return readerView{}
	}
	for _, line := range strings.Split(string(out), "\n") {
		if data, ok := strings.CutPrefix(line, readerPrefix); ok {
			var v readerView
			if err := json.Unmarshal([]byte(data), &v); err != nil {
				t.Errorf("reader answer %q: %v", data, err)
			}
			return v
		}
	}
	t.Errorf("the reader process printed no answer: %s", out)
	return readerView{}
}

func (v readerView) String() string {
	held := "unknown"
	if v.LockHeld != nil {
		held = fmt.Sprint(*v.LockHeld)
	}
	return fmt.Sprintf("state %s, lockHeld %s, lockFile %s", v.State, held, v.LockFile)
}

// Criterion 13: a reader in a second process sees a held lock at W1, between
// steps and after W3, and never state running with a granted lock while the run
// is alive. Before any run, and after it, the lock is free.
func TestUpgradeReaderProtocolFromASecondProcess(t *testing.T) {
	rec := &upgradeRecorder{target: "1.35.9"}
	rec.install(t)

	before := readFromASecondProcess(t, rec.root)
	if before.State != "none" || before.LockHeld == nil || *before.LockHeld || before.LockFile != "absent" {
		t.Errorf("before any run: %s; want none, a free lock and no lock file", before)
	}
	if _, err := os.Stat(rec.lockFile()); !os.IsNotExist(err) {
		t.Errorf("the reader created the lock file: %v", err)
	}

	alive := func(where, wantState string) {
		v := readFromASecondProcess(t, rec.root)
		if v.LockHeld == nil || !*v.LockHeld || v.State != wantState {
			t.Errorf("%s: %s; want %s with a held lock", where, v, wantState)
		}
	}
	// Directly after W1, directly after a middle W2 (between two steps) and
	// directly after W3, then during a later command and during the send.
	read := map[outcomeWrite]string{
		{"running", "preflight"}:   "after W1",
		{"running", "repo"}:        "between two steps",
		{"finished", "ready_wait"}: "directly after W3",
	}
	reads := 0
	onOutcomeWrite(t, nil, func(w outcomeWrite) {
		if where, ok := read[w]; ok {
			reads++
			alive(where, w.state)
		}
	})
	onCommand(rec, "argv: kubeadm [upgrade] [apply]", func() { alive("during kubeadm", "running") })
	runUpgradeDelivered(t, validUpgradeRequest(), func(*l2sec.FromNodeAgent) { alive("during the send", "finished") })
	if reads != 3 {
		t.Errorf("%d reads at the writes, want 3", reads)
	}

	after := readFromASecondProcess(t, rec.root)
	if after.State != "finished" || after.LockHeld == nil || *after.LockHeld {
		t.Errorf("after the run: %s; want finished with a free lock", after)
	}
}

// Ruling G9a: a record at running with no lock file is a run that ended without
// its last write, for example a reboot that cleared /run.
func TestUpgradeReaderSeesAFreeLockWithNoLockFile(t *testing.T) {
	rec := &upgradeRecorder{target: "1.35.9"}
	rec.install(t)
	onCommand(rec, "argv: mkdir", func() { panic("the run ends here") })
	func() {
		defer func() { _ = recover() }()
		runUpgrade(t, validUpgradeRequest())
	}()
	if err := os.Remove(rec.lockFile()); err != nil {
		t.Fatal(err)
	}
	v := readFromASecondProcess(t, rec.root)
	if v.State != "running" || v.LockHeld == nil || *v.LockHeld || v.LockFile != "absent" {
		t.Errorf("%s; want running with a free lock and no lock file", v)
	}
}

// Criterion 7: the kernel frees the lock when the agent process is killed in the
// middle of an upgrade, and the record stays at the step that ran.
func TestUpgradeLockIsFreeAfterTheAgentIsKilled(t *testing.T) {
	root := t.TempDir()
	rec := &upgradeRecorder{target: "1.35.9", root: root}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	cmd := helperCommand(ctx, "agent", root)
	var out strings.Builder
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()
	deadline := time.After(30 * time.Second)
	for {
		if _, err := os.Stat(filepath.Join(root, helperReady)); err == nil {
			break
		}
		select {
		case err := <-exited:
			t.Fatalf("the agent process ended early: %v (%s)", err, out.String())
		case <-deadline:
			_ = cmd.Process.Kill()
			t.Fatal("the agent process did not reach kubeadm")
		case <-time.After(20 * time.Millisecond):
		}
	}
	if !lockIsHeld(t, rec.lockFile()) {
		t.Error("the lock is free while the agent process runs kubeadm")
	}
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	<-exited
	if lockIsHeld(t, rec.lockFile()) {
		t.Error("the lock is held after the agent process was killed")
	}
	v := readFromASecondProcess(t, root)
	if v.State != "running" || v.LockHeld == nil || *v.LockHeld {
		t.Errorf("%s; want running with a free lock", v)
	}
	if r := readRecord(t, rec.outcomeFile()); r["step"] != "kubeadm_upgrade" {
		t.Errorf("record = %v, want step kubeadm_upgrade", r)
	}
}
