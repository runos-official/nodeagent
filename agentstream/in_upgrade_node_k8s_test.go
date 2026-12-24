package agentstream

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/runos-official/nodeagent/commons"
	pb "github.com/runos-official/nodeagent/l2sec"
	"github.com/runos-official/nodeagent/uc/patchfacts"
)

// The UPGRADE_NODE_K8S handler runs as root. Its version fields must never
// reach a shell as code (FCR 1648). These tests replace every command runner
// with a recorder, so no test runs a real command.

// upgradeRecorder records each command the upgrade runs and answers like a
// healthy node at the target version.
type upgradeRecorder struct {
	target   string
	commands []string
	files    map[string]string

	// The node the recorder stands for. root holds every node path the
	// upgrade reads or writes. worker leaves out the control plane manifests.
	root   string
	worker bool
	// kubeadmInstalled is the dpkg version of kubeadm; empty means the target.
	kubeadmInstalled string
	// endpointStatus and snapshotStatus replace the etcdctl answers when set.
	endpointStatus string
	snapshotStatus string
	freeBytes      uint64
	saves          int
	// inject, when set, answers a recorded command instead of the recorder.
	inject func(command string) (string, error, bool)
}

func captureUpgradePatchFacts(t *testing.T) <-chan patchfacts.Options {
	t.Helper()
	collected := make(chan patchfacts.Options, 1)
	reporter := newPatchFactsReporter(
		patchFactsCollectorFunc(func(opts patchfacts.Options) (patchfacts.Record, error) {
			collected <- opts
			return patchfacts.Record{}, nil
		}),
		func(context.Context, patchfacts.Record) patchFactsSendResult {
			return patchFactsSendResult{kind: patchFactsAccepted}
		},
		func(time.Duration) <-chan time.Time { return make(chan time.Time) },
	)
	setActivePatchFactsReporter(reporter)
	t.Cleanup(func() { clearActivePatchFactsReporter(reporter) })
	return collected
}

func requireImmediateUpgradePatchFacts(t *testing.T, collected <-chan patchfacts.Options) {
	t.Helper()
	select {
	case opts := <-collected:
		if opts.SlowPass {
			t.Error("the Kubernetes upgrade trigger used a slow pass")
		}
	case <-time.After(time.Second):
		t.Fatal("the Kubernetes upgrade did not trigger patch facts")
	}
}

func (r *upgradeRecorder) answer(command string) string {
	switch {
	case strings.HasPrefix(command, "argv: dpkg-query") && strings.Contains(command, "[kubeadm]"):
		if r.kubeadmInstalled != "" {
			return r.kubeadmInstalled
		}
		return r.target + "-1.1"
	case strings.HasPrefix(command, "argv: etcdctl") && strings.Contains(command, "[endpoint] [status]"):
		if r.endpointStatus != "" {
			return r.endpointStatus
		}
		return fakeEndpointStatus
	case strings.HasPrefix(command, "argv: etcdctl") && strings.Contains(command, "[snapshot] [status]"):
		if r.snapshotStatus != "" {
			return r.snapshotStatus
		}
		return fakeSnapshotStatus
	case strings.Contains(command, "kubeletVersion"):
		return "v" + r.target
	case strings.Contains(command, `"Ready"`):
		return "True"
	case strings.HasPrefix(command, "sh: kubelet --version"):
		return "Kubernetes v1.35.4"
	case strings.Contains(command, "dpkg-query"):
		return "2.2.1-0ubuntu1"
	case strings.HasPrefix(command, "sh: helm version"):
		return "v3.22.0+g1234567"
	}
	return ""
}

func (r *upgradeRecorder) record(command string) (string, error) {
	r.commands = append(r.commands, command)
	if r.inject != nil {
		if out, err, ok := r.inject(command); ok {
			return out, err
		}
	}
	return r.answer(command), nil
}

// install replaces the upgrade runners for the length of the test.
func (r *upgradeRecorder) install(t *testing.T) {
	t.Helper()
	r.files = map[string]string{}
	if r.root == "" {
		r.root = t.TempDir()
	}
	prepareUpgradeRoot(t, r)
	saved := saveUpgradeRunners()
	t.Cleanup(func() { restoreUpgradeRunners(saved) })
	installUpgradeRecorder(r)
}

func upgradeInstruction(t *testing.T, req upgradeNodeK8sRequest) *pb.ToNodeAgent {
	t.Helper()
	data, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	return &pb.ToNodeAgent{Type: UpgradeNodeK8sRequestType, Tag: "t1", JsonB64: base64.StdEncoding.EncodeToString(data)}
}

func upgradeResult(t *testing.T, resp *pb.FromNodeAgent) upgradeNodeK8sResponse {
	t.Helper()
	data, err := base64.StdEncoding.DecodeString(resp.JsonB64)
	if err != nil {
		t.Fatal(err)
	}
	var out upgradeNodeK8sResponse
	if err := json.Unmarshal(data, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func validUpgradeRequest() upgradeNodeK8sRequest {
	return upgradeNodeK8sRequest{
		TargetKubernetesVersion: "1.35.9",
		TargetContainerdVersion: "2.2.1",
		TargetHelmVersion:       "3.22.0",
		KubeRepoVersion:         "v1.35",
		IsFirstCp:               true,
	}
}

var upgradeInjectionPayloads = []string{
	"$(id)",
	"`id`",
	"1.35.9;id",
	"1.35.9\nid",
	"1.35.9'id",
	`1.35.9"id`,
	`1.35.9\`,
	"1.35.9 id",
	"1.35.9|id",
	"1.35.9&id",
	"1.35.9$HOME",
	"",
}

func TestUpgradeNodeK8sRefusesMalformedVersionFields(t *testing.T) {
	fields := map[string]func(*upgradeNodeK8sRequest, string){
		"targetKubernetesVersion": func(r *upgradeNodeK8sRequest, v string) { r.TargetKubernetesVersion = v },
		"targetContainerdVersion": func(r *upgradeNodeK8sRequest, v string) { r.TargetContainerdVersion = v },
		"targetHelmVersion":       func(r *upgradeNodeK8sRequest, v string) { r.TargetHelmVersion = v },
		"kubeRepoVersion":         func(r *upgradeNodeK8sRequest, v string) { r.KubeRepoVersion = v },
	}
	for field, set := range fields {
		for _, payload := range upgradeInjectionPayloads {
			req := validUpgradeRequest()
			set(&req, payload)
			rec := &upgradeRecorder{target: req.TargetKubernetesVersion}
			rec.install(t)

			resp, err := handleUpgradeNodeK8s(upgradeInstruction(t, req), &ProgressTagger{})
			if err != nil {
				t.Fatalf("%s=%q: handler error: %v", field, payload, err)
			}
			if upgradeResult(t, resp).Success {
				t.Errorf("%s=%q: upgrade reported success, want refusal", field, payload)
			}
			if len(rec.commands) != 0 {
				t.Errorf("%s=%q: %d commands ran before the refusal, want 0; first: %q", field, payload, len(rec.commands), rec.commands[0])
			}
			if payload != "" {
				for _, c := range rec.commands {
					if strings.Contains(c, payload) {
						t.Errorf("%s=%q: the value reached a command: %q", field, payload, c)
					}
				}
			}
		}
	}
}

// The apt repo version must name the same minor as the target version.
func TestUpgradeNodeK8sRefusesARepoVersionForAnotherMinor(t *testing.T) {
	for _, repo := range []string{"v1.34", "1.35", "v1.35.9", "v1", "v1.3"} {
		rec := &upgradeRecorder{target: "1.35.9"}
		rec.install(t)
		req := validUpgradeRequest()
		req.KubeRepoVersion = repo
		resp, _ := handleUpgradeNodeK8s(upgradeInstruction(t, req), &ProgressTagger{})
		if upgradeResult(t, resp).Success || len(rec.commands) != 0 {
			t.Errorf("kubeRepoVersion=%q: want refusal before any command, got success=%v commands=%d",
				repo, upgradeResult(t, resp).Success, len(rec.commands))
		}
	}
}

// etcdTLS is the recorded form of the etcdctl client flags for the local member.
const etcdTLS = "[--endpoints=https://127.0.0.1:2379] [--cacert=/etc/kubernetes/pki/etcd/ca.crt] " +
	"[--cert=/etc/kubernetes/pki/etcd/server.crt] [--key=/etc/kubernetes/pki/etcd/server.key] [--dial-timeout=5s]"

// A valid request from nodeward runs the same steps as before, with each
// request value passed as one argument or as one quoted shell word. On a
// control plane the snapshot calls and the facts writes are the only
// additions (T10).
func TestUpgradeNodeK8sRunsTheExpectedCommandsForAValidRequest(t *testing.T) {
	collected := captureUpgradePatchFacts(t)

	rec := &upgradeRecorder{target: "1.35.9"}
	rec.install(t)
	req := validUpgradeRequest()
	req.TargetContainerdVersion = "2.2.2"
	req.TargetHelmVersion = "3.22.1"

	resp, err := handleUpgradeNodeK8s(upgradeInstruction(t, req), &ProgressTagger{})
	if err != nil {
		t.Fatal(err)
	}
	if got := upgradeResult(t, resp); !got.Success || got.NewVersion != "1.35.9" || got.PreviousVersion != "1.35.4" {
		t.Fatalf("result = %+v, want success 1.35.4 -> 1.35.9", got)
	}
	want := []string{
		"sh: kubelet --version",
		"argv: curl [-sS] [-o] [/dev/null] [https://pkgs.k8s.io]",
		"argv: dpkg-query [-W] [-f=${db:Status-Status}] [dpkg]",
		"argv: etcdctl " + etcdTLS + " [--command-timeout=30s] [--write-out=json] [endpoint] [status]",
		"argv: etcdctl " + etcdTLS + " [--command-timeout=5m0s] [snapshot] [save] [" + rec.snapshotFile() + ".new]",
		"argv: etcdctl [--write-out=json] [snapshot] [status] [" + rec.snapshotFile() + ".new]",
		"facts: reached=false completed=false",
		"argv: mkdir [-p] [/etc/apt/keyrings]",
		"argv: curl [-fsSL] [https://pkgs.k8s.io/core:/stable:/v1.35/deb/Release.key] [-o] [/tmp/kubernetes-release.key]",
		"argv: gpg [--batch] [--yes] [--dearmor] [-o] [/etc/apt/keyrings/kubernetes-apt-keyring.gpg] [/tmp/kubernetes-release.key]",
		"write: /etc/apt/sources.list.d/kubernetes.list",
		"sh: " + commons.AptGetShell("update"),
		"sh: " + commons.AptMarkPresentCommand("unhold", commons.UpgradeMovedPackages),
		"sh: apt-mark unhold kubeadm",
		"sh: " + commons.AptGetShell("install -y 'kubeadm=1.35.9-*'"),
		"sh: apt-mark hold kubeadm",
		"facts: reached=true completed=false",
		"argv: kubeadm [upgrade] [apply] [v1.35.9] [--yes]",
		"sh: apt-mark unhold kubelet kubectl",
		"sh: " + commons.AptGetShell("install -y 'kubelet=1.35.9-*' 'kubectl=1.35.9-*'"),
		"sh: apt-mark hold kubelet kubectl",
		"sh: dpkg-query -W -f='${Version}' containerd",
		"sh: " + commons.AptGetShell("install -y 'containerd=2.2.2-*'"),
		"sh: " + commons.AptMarkPresentCommand("hold", commons.UpgradeMovedPackages),
		"sh: helm version --short --client",
		"sh: curl -fsSL https://raw.githubusercontent.com/helm/helm/main/scripts/get-helm-3 | DESIRED_VERSION='v3.22.1' bash",
		"sh: systemctl daemon-reload && systemctl restart kubelet",
		"argv: kubectl [get] [node] [node-a] [-o] [jsonpath={.status.nodeInfo.kubeletVersion}]",
		`argv: kubectl [get] [node] [node-a] [-o] [jsonpath={.status.conditions[?(@.type=="Ready")].status}]`,
		"facts: reached=true completed=true",
	}
	if strings.Join(rec.commands, "\n") != strings.Join(want, "\n") {
		t.Errorf("commands:\n%s\nwant:\n%s", strings.Join(rec.commands, "\n"), strings.Join(want, "\n"))
	}
	wantSource := "deb [signed-by=/etc/apt/keyrings/kubernetes-apt-keyring.gpg] https://pkgs.k8s.io/core:/stable:/v1.35/deb/ /\n"
	if got := rec.files["/etc/apt/sources.list.d/kubernetes.list"]; got != wantSource {
		t.Errorf("kubernetes.list = %q, want %q", got, wantSource)
	}
	requireImmediateUpgradePatchFacts(t, collected)
}

// A worker node runs `kubeadm upgrade node`, not `upgrade apply`.
func TestUpgradeNodeK8sOnAWorkerRunsUpgradeNode(t *testing.T) {
	rec := &upgradeRecorder{target: "1.35.9"}
	rec.install(t)
	req := validUpgradeRequest()
	req.IsFirstCp = false
	resp, _ := handleUpgradeNodeK8s(upgradeInstruction(t, req), &ProgressTagger{})
	if !upgradeResult(t, resp).Success {
		t.Fatalf("worker upgrade failed: %+v", upgradeResult(t, resp))
	}
	found := false
	for _, c := range rec.commands {
		if c == "argv: kubeadm [upgrade] [node]" {
			found = true
		}
		if strings.Contains(c, "upgrade] [apply") {
			t.Errorf("a worker must not run kubeadm upgrade apply")
		}
	}
	if !found {
		t.Errorf("a worker must run kubeadm upgrade node; got %q", rec.commands)
	}
}

// The values nodeward ships today pass the check (config/node_dependency_versions.go).
func TestUpgradeValidationAcceptsTheNodewardMatrixValues(t *testing.T) {
	for _, req := range []upgradeNodeK8sRequest{
		{TargetKubernetesVersion: "1.33.4", TargetContainerdVersion: "2.2.1", TargetHelmVersion: "3.22.0", KubeRepoVersion: "v1.33"},
		{TargetKubernetesVersion: "1.34.12", TargetContainerdVersion: "2.2.1", TargetHelmVersion: "3.22.0", KubeRepoVersion: "v1.34"},
		{TargetKubernetesVersion: "1.35.9", TargetContainerdVersion: "2.2.2", TargetHelmVersion: "3.22.0", KubeRepoVersion: "v1.35"},
		{TargetKubernetesVersion: "1.36.5", TargetContainerdVersion: "2.2.2", TargetHelmVersion: "3.22.0", KubeRepoVersion: "v1.36"},
	} {
		if err := validateUpgradeNodeK8sRequest(req); err != nil {
			t.Errorf("%+v: %v", req, err)
		}
	}
}

func TestShellQuote(t *testing.T) {
	for in, want := range map[string]string{
		"kubeadm=1.35.9-*": "'kubeadm=1.35.9-*'",
		"a'b":              `'a'\''b'`,
		"":                 "''",
	} {
		if got := shellQuote(in); got != want {
			t.Errorf("shellQuote(%q) = %q, want %q", in, got, want)
		}
	}
}

func init() {
	// No test may wait on a real clock.
	upgradeSleep = func(time.Duration) {}
}

// FCR 933: node install holds containerd, cri-tools and kubernetes-cni, so the
// explicit Kubernetes upgrade must release them before it installs and hold
// them again afterwards.
func TestUpgradeNodeK8sReleasesAndRestoresTheRuntimeHolds(t *testing.T) {
	rec := &upgradeRecorder{target: "1.35.9"}
	rec.install(t)
	req := validUpgradeRequest()
	req.TargetContainerdVersion = "2.2.2"

	resp, _ := handleUpgradeNodeK8s(upgradeInstruction(t, req), &ProgressTagger{})
	if !upgradeResult(t, resp).Success {
		t.Fatalf("upgrade failed: %+v", upgradeResult(t, resp))
	}
	unhold := "sh: " + commons.AptMarkPresentCommand("unhold", commons.UpgradeMovedPackages)
	hold := "sh: " + commons.AptMarkPresentCommand("hold", commons.UpgradeMovedPackages)
	idx := func(want string) []int {
		var at []int
		for i, c := range rec.commands {
			if c == want {
				at = append(at, i)
			}
		}
		return at
	}
	firstInstall := -1
	containerdInstall := -1
	for i, c := range rec.commands {
		if strings.HasPrefix(c, "sh: "+commons.AptGetShell("install")) && firstInstall < 0 {
			firstInstall = i
		}
		if strings.HasPrefix(c, "sh: "+commons.AptGetShell("install -y 'containerd=")) {
			containerdInstall = i
		}
	}
	u, h := idx(unhold), idx(hold)
	if len(u) != 1 || len(h) != 1 {
		t.Fatalf("want one unhold and one hold, got %d and %d in %q", len(u), len(h), rec.commands)
	}
	if !(u[0] < firstInstall) {
		t.Errorf("the hold must be released before the first apt-get install (unhold %d, install %d)", u[0], firstInstall)
	}
	if !(h[0] > containerdInstall) {
		t.Errorf("the hold must come back after the containerd install (hold %d, install %d)", h[0], containerdInstall)
	}
}

// A containerd that is already at the target still gets its hold back.
func TestUpgradeNodeK8sHoldsAgainWhenContainerdIsAlreadyAtTarget(t *testing.T) {
	rec := &upgradeRecorder{target: "1.35.9"}
	rec.install(t)
	req := validUpgradeRequest() // containerd 2.2.1 equals the recorder's installed 2.2.1
	resp, _ := handleUpgradeNodeK8s(upgradeInstruction(t, req), &ProgressTagger{})
	if !upgradeResult(t, resp).Success {
		t.Fatalf("upgrade failed: %+v", upgradeResult(t, resp))
	}
	hold := "sh: " + commons.AptMarkPresentCommand("hold", commons.UpgradeMovedPackages)
	for _, c := range rec.commands {
		if strings.HasPrefix(c, "sh: "+commons.AptGetShell("install -y 'containerd=")) {
			t.Fatalf("containerd must not be installed when already at target: %q", rec.commands)
		}
	}
	found := false
	for _, c := range rec.commands {
		found = found || c == hold
	}
	if !found {
		t.Errorf("hold missing in %q", rec.commands)
	}
}

// A failure in the middle of the upgrade must not leave the runtime packages
// open: the hold comes back on the way out.
func TestUpgradeNodeK8sRestoresTheHoldWhenTheUpgradeFails(t *testing.T) {
	collected := captureUpgradePatchFacts(t)
	rec := &upgradeRecorder{target: "1.35.9"}
	rec.install(t)
	record := upgradeRunShell
	upgradeRunShell = func(c string) (string, error) {
		if strings.Contains(c, commons.AptGetShell("install -y 'kubeadm=")) {
			rec.commands = append(rec.commands, "sh: "+c)
			return "E: unable to locate package", errFakeApt
		}
		return record(c)
	}
	resp, _ := handleUpgradeNodeK8s(upgradeInstruction(t, validUpgradeRequest()), &ProgressTagger{})
	if upgradeResult(t, resp).Success {
		t.Fatal("expected the upgrade to fail")
	}
	hold := "sh: " + commons.AptMarkPresentCommand("hold", commons.UpgradeMovedPackages)
	if last := rec.commands[len(rec.commands)-1]; last != hold {
		t.Fatalf("the last command must put the hold back, got %q", last)
	}
	requireImmediateUpgradePatchFacts(t, collected)
}

// If the hold cannot be released the upgrade stops before it installs anything.
func TestUpgradeNodeK8sStopsWhenTheHoldCannotBeReleased(t *testing.T) {
	rec := &upgradeRecorder{target: "1.35.9"}
	rec.install(t)
	record := upgradeRunShell
	upgradeRunShell = func(c string) (string, error) {
		if strings.Contains(c, "apt-mark unhold \"$p\"") {
			rec.commands = append(rec.commands, "sh: "+c)
			return "E: boom", errFakeApt
		}
		return record(c)
	}
	resp, _ := handleUpgradeNodeK8s(upgradeInstruction(t, validUpgradeRequest()), &ProgressTagger{})
	if upgradeResult(t, resp).Success {
		t.Fatal("expected the upgrade to fail")
	}
	for _, c := range rec.commands {
		if strings.HasPrefix(c, "sh: "+commons.AptGetShell("install")) {
			t.Fatalf("nothing may be installed after a failed unhold: %q", rec.commands)
		}
	}
}

type fakeAptError struct{}

func (fakeAptError) Error() string { return "exit status 100" }

var errFakeApt error = fakeAptError{}

// fakeAptMarkShell runs the apt-mark loop commands in a real /bin/sh with a
// fake dpkg-query (every name is installed) and a fake apt-mark that logs its
// arguments and fails for the names in failFor. It returns the runner and the
// log file.
func fakeAptMarkShell(t *testing.T, failFor ...string) (func(string) (string, error), string) {
	t.Helper()
	dir := t.TempDir()
	logFile := filepath.Join(dir, "apt-mark.log")
	// The node starts with every RunOS package held. showhold prints the
	// selections and is not logged.
	heldFile := filepath.Join(dir, "held")
	held := append(append([]string{}, commons.UpgradeMovedPackages...), commons.KubernetesHeldPackages...)
	if err := os.WriteFile(heldFile, []byte(strings.Join(held, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	scripts := map[string]string{
		"dpkg-query": "#!/bin/sh\nprintf installed\n",
		"apt-mark": "#!/bin/sh\n" +
			"if [ \"$1\" = showhold ]; then cat " + heldFile + "; exit 0; fi\n" +
			"echo \"$@\" >> " + logFile + "\n" +
			"case \" " + strings.Join(failFor, " ") + " \" in *\" $2 \"*) exit 100;; esac\n" +
			"grep -vx \"$2\" " + heldFile + " > " + heldFile + ".new; mv " + heldFile + ".new " + heldFile + "\n" +
			"if [ \"$1\" = hold ]; then echo \"$2\" >> " + heldFile + "; fi\nexit 0\n",
	}
	for name, body := range scripts {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return func(command string) (string, error) {
		cmd := exec.Command("/bin/sh", "-c", command)
		cmd.Env = append(os.Environ(), "PATH="+dir+":"+os.Getenv("PATH"))
		out, err := cmd.CombinedOutput()
		return string(out), err
	}, logFile
}

// The unhold loop stops at the first apt-mark failure. When containerd is
// released and the cri-tools release then fails, the upgrade stops, but it must
// not leave containerd open to a plain apt-get upgrade: it holds the runtime
// packages again before it returns.
func TestUpgradeNodeK8sHoldsContainerdAgainWhenALaterUnholdFails(t *testing.T) {
	rec := &upgradeRecorder{target: "1.35.9"}
	rec.install(t)
	record := upgradeRunShell
	shell, logFile := fakeAptMarkShell(t, "cri-tools")
	upgradeRunShell = func(c string) (string, error) {
		if strings.Contains(c, `apt-mark unhold "$p"`) || strings.Contains(c, `apt-mark hold "$p"`) {
			rec.commands = append(rec.commands, "sh: "+c)
			return shell(c)
		}
		return record(c)
	}

	resp, _ := handleUpgradeNodeK8s(upgradeInstruction(t, validUpgradeRequest()), &ProgressTagger{})
	if upgradeResult(t, resp).Success {
		t.Fatal("expected the upgrade to fail")
	}
	for _, c := range rec.commands {
		if strings.HasPrefix(c, "sh: "+commons.AptGetShell("install")) {
			t.Fatalf("nothing may be installed after a failed unhold: %q", rec.commands)
		}
	}
	b, err := os.ReadFile(logFile)
	if err != nil {
		t.Fatal(err)
	}
	calls := strings.Split(strings.TrimSpace(string(b)), "\n")
	if len(calls) < 2 || calls[0] != "unhold containerd" || calls[1] != "unhold cri-tools" {
		t.Fatalf("the test needs containerd released before cri-tools fails, apt-mark calls = %q", calls)
	}
	held := false
	for _, c := range calls[2:] {
		held = held || c == "hold containerd"
	}
	if !held {
		t.Fatalf("containerd was released and never held again, apt-mark calls = %q", calls)
	}
}
