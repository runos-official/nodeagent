package commons

import (
	"os"
	"strings"
	"testing"
)

// FCR 3133: an upgrade that still ran writes its record until the agent stops,
// so the folders go once more after the stop. Uninstall changes the machine, so
// this reads its order.
func TestUninstallWipesTheUpgradeDataAfterTheAgentStops(t *testing.T) {
	src, err := os.ReadFile("uninstall.go")
	if err != nil {
		t.Fatal(err)
	}
	_, body, found := strings.Cut(string(src), "\nfunc Uninstall(full bool) error {")
	if !found {
		t.Fatal("func Uninstall is not in uninstall.go")
	}
	_, after, found := strings.Cut(body, `step("timeout 30 systemctl stop runos || true")`)
	if !found {
		t.Fatal("Uninstall does not stop the agent")
	}
	after, _, _ = strings.Cut(after, "\n}\n")
	if !strings.Contains(after, "range upgradeDataWipeSteps()") {
		t.Error("Uninstall does not wipe the upgrade data after it stopped the agent")
	}
}
