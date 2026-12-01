package commons

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

// Objective finding 433: every host etcdctl call runs with ETCDCTL_API=3,
// whatever the parent environment holds, and keeps the rest of it.
func TestEtcdctlRunsWithAPI3(t *testing.T) {
	for _, parent := range []string{"unset", "2", "3"} {
		t.Run("parent "+parent, func(t *testing.T) {
			bin := t.TempDir()
			script := "#!/bin/sh\necho \"${ETCDCTL_API-unset}|${RUNOS_TEST_MARK-missing}|$(env | grep -c '^ETCDCTL_API=')\"\n"
			if err := os.WriteFile(filepath.Join(bin, "etcdctl"), []byte(script), 0o755); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
			t.Setenv("RUNOS_TEST_MARK", "kept")
			t.Setenv("ETCDCTL_API", parent)
			if parent == "unset" {
				if err := os.Unsetenv("ETCDCTL_API"); err != nil {
					t.Fatal(err)
				}
			}
			out, err := ExecuteEtcdctlTimeout(10*time.Second, "endpoint", "health")
			if err != nil || strings.TrimSpace(out) != "3|kept|1" {
				t.Errorf("bounded runner: out = %q, err = %v, want 3|kept|1", out, err)
			}
			b, err := EtcdctlCommand("endpoint", "health").CombinedOutput()
			if err != nil || strings.TrimSpace(string(b)) != "3|kept|1" {
				t.Errorf("EtcdctlCommand: out = %q, err = %v, want 3|kept|1", b, err)
			}
		})
	}
}

// No Go file outside this helper starts the host etcdctl by itself, so no call
// can miss ETCDCTL_API=3. etcdctl inside the etcd pod (kubectl exec) is the
// server's own build, whose default is API v3, and is not a host call.
func TestNoDirectHostEtcdctlCall(t *testing.T) {
	direct := regexp.MustCompile(`exec\.Command(Context)?\(\s*(\w+,\s*)?"etcdctl"`)
	err := filepath.WalkDir("..", func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && (d.Name() == ".git" || d.Name() == "vendor" || d.Name() == "testdata") {
			return filepath.SkipDir
		}
		if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") ||
			filepath.Clean(path) == filepath.Join("..", "commons", "etcdctl.go") {
			return nil
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if loc := direct.FindIndex(b); loc != nil {
			t.Errorf("%s starts etcdctl directly; use commons.EtcdctlCommand or commons.ExecuteEtcdctlTimeout", path)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
