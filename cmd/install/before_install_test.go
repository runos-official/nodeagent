package install

import (
	"errors"
	"testing"

	"github.com/runos-official/nodeagent/uc/patchfacts"
)

// A failed record does not fail the install: the step logs and returns.
func TestAFailedRecordDoesNotStopTheInstall(t *testing.T) {
	restore := recordBeforeInstall
	recordBeforeInstall = func(string) (patchfacts.BeforeInstallOutcome, error) {
		return 0, errors.New("read-only file system")
	}
	defer func() { recordBeforeInstall = restore }()

	var logged []error
	restoreLog := logBeforeInstallFailure
	logBeforeInstallFailure = func(err error) { logged = append(logged, err) }
	defer func() { logBeforeInstallFailure = restoreLog }()

	recordStateBeforeInstall()
	if len(logged) != 1 || logged[0].Error() != "read-only file system" {
		t.Errorf("logged = %v, want the one record error", logged)
	}
}
