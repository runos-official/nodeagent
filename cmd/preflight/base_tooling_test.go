package preflight

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// onlyTheseTools makes a PATH that holds nothing but the named programs. Without dpkg on it, the check
// looks at programs only and not at the packages of the machine that runs the test.
func onlyTheseTools(t *testing.T, names ...string) {
	t.Helper()
	dir := t.TempDir()
	for _, name := range names {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", dir)
}

var baseTools = []string{"curl", "ip", "modprobe", "iptables", "ss", "sed", "swapoff", "systemctl", "sha256sum", "gpg"}

// The package lock check of the preflight and the upgrade checks of RunOS look for running processes with pgrep.
// Without it the lock check finds nothing and passes.
func TestBaseToolingAsksForPgrep(t *testing.T) {
	onlyTheseTools(t, baseTools...)
	err := checkCurlAndBaseTooling()
	if err == nil {
		t.Fatal("a node without pgrep passed")
	}
	for _, want := range []string{"commands: pgrep)", "apt-get install -y procps\n"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the refusal does not hold %q:\n%s", want, err)
		}
	}
}

func TestBaseToolingPassesWithEveryTool(t *testing.T) {
	onlyTheseTools(t, append([]string{"pgrep"}, baseTools...)...)
	if err := checkCurlAndBaseTooling(); err != nil {
		t.Fatal(err)
	}
}
