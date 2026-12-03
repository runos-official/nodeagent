package status

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/runos-official/nodeagent/k8s"
)

// `runos status` asks the same question as the heartbeat: is Kubernetes
// installed on this node. A masked kubelet unit does not change the answer.

// fakeStatusNode builds a node that holds the given files. systemctl says that
// the kubelet unit is masked, and kubectl cannot reach the API server.
func fakeStatusNode(t *testing.T, files ...string) {
	t.Helper()
	root, bin := t.TempDir(), t.TempDir()
	for _, file := range files {
		full := filepath.Join(root, file)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for name, body := range map[string]string{
		"systemctl": "echo masked-runtime; exit 1",
		"kubectl":   "exit 1",
	} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}

	original := k8s.StatPath
	t.Cleanup(func() { k8s.StatPath = original })
	k8s.StatPath = func(path string) (os.FileInfo, error) { return os.Stat(filepath.Join(root, path)) }
	t.Setenv("PATH", bin)
}

func TestStatusSaysInstalledForAControlPlaneWithAMaskedKubelet(t *testing.T) {
	fakeStatusNode(t,
		"/usr/bin/kubectl", "/usr/bin/kubeadm", "/usr/bin/kubelet", "/var/lib/kubelet/config.yaml",
		"/etc/kubernetes/kubelet.conf", "/etc/kubernetes/admin.conf",
		"/etc/kubernetes/manifests/kube-apiserver.yaml")

	got := kubernetesStatus()

	if !got.Installed {
		t.Fatal("installed = false for a node that has its Kubernetes files")
	}
	if got.NodeType != "control-plane (dedicated)" {
		t.Errorf("nodeType = %q, want the control plane that the API server manifest proves", got.NodeType)
	}
	if got.Status != k8s.StatusUnknown {
		t.Errorf("status = %q, want %q when the node object cannot be read", got.Status, k8s.StatusUnknown)
	}
}

func TestStatusSaysNotInstalledWithNoKubernetesFile(t *testing.T) {
	fakeStatusNode(t, "/usr/bin/kubectl", "/usr/bin/kubeadm", "/usr/bin/kubelet")

	if got := kubernetesStatus(); got != (k8sStatus{}) {
		t.Errorf("kubernetes status = %+v, want not installed and nothing else", got)
	}
}
