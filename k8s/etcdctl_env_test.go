package k8s

import (
	"os"
	"path/filepath"
	"testing"
)

// Objective finding 433: the host etcdctl calls of this package run with
// ETCDCTL_API=3 when the parent has it set to 2. The fake etcdctl answers
// healthy only under API v3, as etcdctl 3.3.25 accepts the call only then.
func TestHostEtcdctlCallRunsWithAPI3(t *testing.T) {
	bin := t.TempDir()
	script := "#!/bin/sh\n[ \"$ETCDCTL_API\" = 3 ] || { echo 'Incorrect Usage.'; exit 1; }\n" +
		"echo 'https://127.0.0.1:2379 is healthy: successfully committed proposal: took = 2ms'\n"
	if err := os.WriteFile(filepath.Join(bin, "etcdctl"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	t.Setenv("ETCDCTL_API", "2")
	healthy, err := checkEtcdHealthDirect()
	if err != nil || !healthy {
		t.Fatalf("checkEtcdHealthDirect = %t, %v; want healthy under ETCDCTL_API=3", healthy, err)
	}
}
