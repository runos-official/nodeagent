package agentstream

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/runos-official/nodeagent/commons"
	"github.com/runos-official/nodeagent/k8s"
	"github.com/runos-official/nodeagent/l2sec"
)

// These tests send a real heartbeat over a fake stream and read the message that
// left the agent. The node is a temporary folder. systemctl and kubectl are
// stubs, and they are the only programs on PATH.
//
// The rule: a control plane with a masked or disabled kubelet unit can still
// have a serving API server, so its heartbeat must not report not_installed.

// The paths of a node after a Kubernetes install. A name that ends in a slash is
// a folder.
var (
	packagePaths = []string{
		"/usr/bin/kubectl", "/usr/bin/kubeadm", "/usr/bin/kubelet",
		"/etc/kubernetes/", "/var/lib/kubelet/",
	}
	workerPaths       = append([]string{"/etc/kubernetes/kubelet.conf"}, packagePaths...)
	controlPlanePaths = append([]string{
		"/etc/kubernetes/admin.conf", "/etc/kubernetes/manifests/kube-apiserver.yaml",
	}, workerPaths...)
)

// The stubs of systemctl, as shell script bodies. An empty body means that no
// systemctl exists on PATH.
const (
	systemctlEnabled       = "echo enabled; exit 0"
	systemctlMasked        = "echo masked; exit 1"
	systemctlMaskedRuntime = "echo masked-runtime; exit 1"
	systemctlDisabled      = "echo disabled; exit 1"
	systemctlAbsent        = ""
)

// Node objects, one line each, so that a shell builtin can print them.
const (
	nodeReadyControlPlane    = `{"metadata":{"labels":{"node-role.kubernetes.io/control-plane":""}},"spec":{"taints":[{"key":"node-role.kubernetes.io/control-plane","effect":"NoSchedule"}]},"status":{"conditions":[{"type":"Ready","status":"True"}]}}`
	nodeNotReadyControlPlane = `{"metadata":{"labels":{"node-role.kubernetes.io/control-plane":""}},"spec":{},"status":{"conditions":[{"type":"Ready","status":"False"}]}}`
	nodeCordonedWorker       = `{"metadata":{"labels":{}},"spec":{"unschedulable":true},"status":{"conditions":[{"type":"Ready","status":"True"}]}}`
	nodeReadyWorker          = `{"metadata":{"labels":{}},"spec":{},"status":{"conditions":[{"type":"Ready","status":"True"}]}}`
	// A fresh read that shows no role: the control plane taint without the
	// control plane label, on a node with no API server manifest.
	nodeWithoutRole = `{"metadata":{"labels":{}},"spec":{"taints":[{"key":"node-role.kubernetes.io/control-plane","effect":"NoSchedule"}]},"status":{"conditions":[{"type":"Ready","status":"True"}]}}`
)

type fakeKubeNode struct {
	t   *testing.T
	bin string
}

// newFakeKubeNode builds a node that holds the given paths and the given
// systemctl stub. Its kubectl fails until a test gives it a node object.
func newFakeKubeNode(t *testing.T, systemctl string, paths ...string) *fakeKubeNode {
	t.Helper()
	root, bin := t.TempDir(), t.TempDir()
	for _, path := range paths {
		full := filepath.Join(root, path)
		if strings.HasSuffix(path, "/") {
			if err := os.MkdirAll(full, 0o755); err != nil {
				t.Fatal(err)
			}
			continue
		}
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	original := k8s.StatPath
	t.Cleanup(func() { k8s.StatPath = original })
	k8s.StatPath = func(path string) (os.FileInfo, error) { return os.Stat(filepath.Join(root, path)) }
	t.Setenv("PATH", bin)

	node := &fakeKubeNode{t: t, bin: bin}
	if systemctl != systemctlAbsent {
		node.stub("systemctl", systemctl)
	}
	node.apiDown()
	return node
}

func (n *fakeKubeNode) stub(name, body string) {
	n.t.Helper()
	if err := os.WriteFile(filepath.Join(n.bin, name), []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
		n.t.Fatal(err)
	}
}

func (n *fakeKubeNode) nodeObject(object string) { n.stub("kubectl", "echo '"+object+"'") }

func (n *fakeKubeNode) apiDown() {
	n.stub("kubectl", "echo 'The connection to the server was refused' >&2; exit 1")
}

// sentHeartbeat runs one NodeAgentHeartbeat and returns the heartbeat that it
// sent.
func sentHeartbeat(t *testing.T) heartbeatRequest {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	stream := &reconnectStream{incoming: make(chan *l2sec.ToNodeAgent), sent: make(chan *l2sec.FromNodeAgent, 10)}
	done := startInstructionStreamHandler(ctx, stream, handleInstructionWithSend)
	defer func() {
		close(stream.incoming)
		<-done
		cancel()
		SetGlobalStream(nil)
	}()

	result := make(chan error, 1)
	go func() { result <- NodeAgentHeartbeat() }()

	var message *l2sec.FromNodeAgent
	select {
	case message = <-stream.sent:
	case <-time.After(15 * time.Second):
		t.Fatal("no heartbeat was sent")
	}
	reply, err := commons.JSONB64Encode(map[string]any{"isHealthy": true})
	if err != nil {
		t.Fatal(err)
	}
	stream.incoming <- &l2sec.ToNodeAgent{Tag: message.Tag, JsonB64: reply}
	if err := <-result; err != nil {
		t.Fatalf("heartbeat: %v", err)
	}

	var heartbeat heartbeatRequest
	if err := commons.JSONB64Decode(message.JsonB64, &heartbeat); err != nil {
		t.Fatalf("decode heartbeat: %v", err)
	}
	return heartbeat
}

type nodeFields struct {
	isCp, isWorker bool
	status         string
	rolesKnown     bool
}

func assertHeartbeat(t *testing.T, want nodeFields) {
	t.Helper()
	sent := sentHeartbeat(t)
	got := nodeFields{sent.IsCp, sent.IsWorker, sent.Status, sent.RolesKnown}
	if got != want {
		t.Errorf("heartbeat = %+v, want %+v", got, want)
	}
}

var notInstalled = nodeFields{status: "not_installed", rolesKnown: true}

// The enabled state of the kubelet unit is not evidence. The "enabled" row is the
// control: every other row must send the same heartbeats as that row.
func TestHeartbeatOfAControlPlaneDoesNotDependOnTheKubeletUnit(t *testing.T) {
	for _, unit := range []struct{ name, systemctl string }{
		{"enabled", systemctlEnabled},
		{"masked", systemctlMasked},
		{"masked-runtime", systemctlMaskedRuntime},
		{"disabled", systemctlDisabled},
		{"systemctl cannot be run", systemctlAbsent},
	} {
		t.Run(unit.name, func(t *testing.T) {
			node := newFakeKubeNode(t, unit.systemctl, controlPlanePaths...)

			node.nodeObject(nodeReadyControlPlane)
			assertHeartbeat(t, nodeFields{isCp: true, status: "ready", rolesKnown: true})

			// The node object cannot be read: the manifest still settles
			// isCp, the status is the last known one, and the roles are not
			// known.
			node.apiDown()
			assertHeartbeat(t, nodeFields{isCp: true, status: "ready", rolesKnown: false})
		})
	}
}

// A worker has kubelet.conf and no admin.conf.
func TestHeartbeatOfAWorkerWithAMaskedKubeletReadsTheNodeObject(t *testing.T) {
	node := newFakeKubeNode(t, systemctlMasked, workerPaths...)

	node.nodeObject(nodeReadyWorker)
	assertHeartbeat(t, nodeFields{isWorker: true, status: "ready", rolesKnown: true})

	node.apiDown()
	assertHeartbeat(t, nodeFields{isWorker: true, status: "ready", rolesKnown: false})
}

func TestHeartbeatStatusOfAMaskedKubeletComesFromTheNodeObject(t *testing.T) {
	for _, tc := range []struct {
		name, object string
		paths        []string
		want         nodeFields
	}{
		{"not ready control plane that runs workloads", nodeNotReadyControlPlane, controlPlanePaths,
			nodeFields{isCp: true, isWorker: true, status: "not_ready", rolesKnown: true}},
		{"cordoned worker", nodeCordonedWorker, workerPaths,
			nodeFields{isWorker: true, status: "cordoned", rolesKnown: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			node := newFakeKubeNode(t, systemctlMaskedRuntime, tc.paths...)
			node.nodeObject(tc.object)
			assertHeartbeat(t, tc.want)
		})
	}
}

func TestHeartbeatNeverSendsKnownRolesWithNoRoleForAnInstalledNode(t *testing.T) {
	node := newFakeKubeNode(t, systemctlEnabled, workerPaths...)
	node.nodeObject(nodeWithoutRole)

	assertHeartbeat(t, nodeFields{status: "ready", rolesKnown: false})
}

func TestHeartbeatBeforeTheFirstInstallIsNotInstalled(t *testing.T) {
	newFakeKubeNode(t, systemctlAbsent)

	assertHeartbeat(t, notInstalled)
}

// The packages are on the node and kubeadm did not run yet.
func TestHeartbeatDuringAnInstallBeforeKubeadmIsNotInstalled(t *testing.T) {
	newFakeKubeNode(t, systemctlEnabled, packagePaths...)

	assertHeartbeat(t, notInstalled)
}

// runos uninstall removes /etc/kubernetes. Packages and the unit can stay.
func TestHeartbeatAfterAnUninstallIsNotInstalled(t *testing.T) {
	newFakeKubeNode(t, systemctlEnabled, "/usr/bin/kubectl", "/usr/bin/kubeadm", "/usr/bin/kubelet")

	assertHeartbeat(t, notInstalled)
}

// A provider of the external IP that hangs does not hold the heartbeat back.
// The heartbeat carries the last known address (FCR 1245).
func TestHeartbeatDoesNotWaitForAHangingExternalIPLookup(t *testing.T) {
	node := newFakeKubeNode(t, systemctlEnabled, workerPaths...)
	node.nodeObject(nodeReadyWorker)
	hang := filepath.Join(node.bin, "hang")
	node.stub("curl", "[ -e '"+hang+"' ] && /bin/sleep 3; echo 203.0.113.7")
	original := nodeExternalIP
	nodeExternalIP = &externalIPSource{lookup: original.lookup, firstWait: 10 * time.Second}
	t.Cleanup(func() {
		// Let the last lookup end before the stubs go away.
		nodeExternalIP.mu.Lock()
		running := nodeExternalIP.running
		nodeExternalIP.mu.Unlock()
		if running != nil {
			<-running
		}
		nodeExternalIP = original
	})

	if got := sentHeartbeat(t).ExternalIpAddress; got != "203.0.113.7" {
		t.Fatalf("external IP of the first heartbeat = %q", got)
	}
	if err := os.WriteFile(hang, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	got := sentHeartbeat(t).ExternalIpAddress
	if elapsed := time.Since(started); elapsed > 2*time.Second {
		t.Errorf("the heartbeat took %s, so it waited for the lookup", elapsed)
	}
	if got != "203.0.113.7" {
		t.Errorf("external IP while the lookup hangs = %q, want the last known address", got)
	}
}
