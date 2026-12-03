package k8s

import (
	"io/fs"
	"os"
	"testing"
)

func TestKubernetesFilesPresent(t *testing.T) {
	for _, tc := range []struct {
		name  string
		stats map[string]error // a path that is not in the map does not exist
		want  bool
	}{
		{"no kubeconfig file", nil, false},
		{"a worker has kubelet.conf only", map[string]error{"/etc/kubernetes/kubelet.conf": nil}, true},
		{"admin.conf only", map[string]error{"/etc/kubernetes/admin.conf": nil}, true},
		// A fault of the read must not turn an installed node into a node
		// with no Kubernetes.
		{"kubelet.conf cannot be read", map[string]error{"/etc/kubernetes/kubelet.conf": fs.ErrPermission}, true},
		{"admin.conf cannot be read", map[string]error{"/etc/kubernetes/admin.conf": fs.ErrPermission}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			original := StatPath
			t.Cleanup(func() { StatPath = original })
			StatPath = func(path string) (os.FileInfo, error) {
				err, found := tc.stats[path]
				if !found {
					err = fs.ErrNotExist
				}
				if err != nil {
					return nil, &fs.PathError{Op: "stat", Path: path, Err: err}
				}
				return nil, nil
			}

			if got := KubernetesFilesPresent(); got != tc.want {
				t.Errorf("KubernetesFilesPresent() = %v, want %v", got, tc.want)
			}
		})
	}
}
