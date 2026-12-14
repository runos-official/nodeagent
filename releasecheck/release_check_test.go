package releasecheck

import (
	"os/exec"
	"path/filepath"
	"testing"
)

// The release gate is tested against a local bare repository standing in for
// origin, with go, gofmt and gh stubbed. It covers baseline mode (an empty
// version with --check) and the refusals that a real version keeps.
func TestReleaseCheckScript(t *testing.T) {
	for _, tool := range []string{"git", "python3"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s is not installed", tool)
		}
	}
	out, err := exec.Command("bash", filepath.Join("..", "scripts", "release-check-test.sh")).CombinedOutput()
	if err != nil {
		t.Fatalf("release-check-test.sh failed: %v\n%s", err, out)
	}
}
