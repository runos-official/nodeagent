package k8s

import (
	"context"
	"os"
	"os/exec"
	"time"
)

// StatPath reads the facts of one path of the node, for the Kubernetes file
// tests of this package. A test replaces it, so that it reads a temporary folder
// in place of the node.
var StatPath = os.Stat

// IsInstalled reports whether Kubernetes appears to be installed on this node.
func IsInstalled() bool {
	// Check if kubectl binary exists
	if _, err := StatPath("/usr/bin/kubectl"); os.IsNotExist(err) {
		return false
	}

	// Check if kubeadm binary exists
	if _, err := StatPath("/usr/bin/kubeadm"); os.IsNotExist(err) {
		return false
	}

	// Check if kubelet binary exists
	if _, err := StatPath("/usr/bin/kubelet"); os.IsNotExist(err) {
		return false
	}

	// Check if kubernetes config directory exists
	if _, err := StatPath("/etc/kubernetes"); os.IsNotExist(err) {
		return false
	}

	// Check if kubelet data directory exists
	if _, err := StatPath("/var/lib/kubelet"); os.IsNotExist(err) {
		return false
	}

	// Check if kubelet service exists and is enabled (with timeout)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "systemctl", "is-enabled", "kubelet")
	err := cmd.Run()
	if err != nil {
		return false
	}

	return true
}
