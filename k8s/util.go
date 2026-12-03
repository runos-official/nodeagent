package k8s

import (
	"errors"
	"io/fs"
	"os"
)

// StatPath reads the facts of one path of the node, for the Kubernetes file
// tests of this package. A test replaces it, so that it reads a temporary folder
// in place of the node.
var StatPath = os.Stat

// kubeletKubeconfigPath holds the credentials of the kubelet. kubeadm writes it
// on every node that is part of a cluster.
const kubeletKubeconfigPath = "/etc/kubernetes/kubelet.conf"

// KubernetesFilesPresent reports whether Kubernetes is installed on this node:
// /etc/kubernetes/kubelet.conf or /etc/kubernetes/admin.conf exists. It is false
// only when both files do not exist. Any other fault of the read counts as
// present, because that fault does not show that the node has no Kubernetes.
//
// The state of the kubelet unit is not evidence. A masked or disabled kubelet
// does not remove the node from its cluster, and the API server of a control
// plane can still answer.
func KubernetesFilesPresent() bool {
	for _, path := range []string{kubeletKubeconfigPath, adminKubeconfigPath} {
		if _, err := StatPath(path); !errors.Is(err, fs.ErrNotExist) {
			return true
		}
	}
	return false
}
