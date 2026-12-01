package install

import (
	"errors"
	"testing"

	"github.com/runos-official/nodeagent/uc/patchfacts"
	"github.com/spf13/cobra"
)

// Each of the three install entry points records the automatic update state
// before it fetches a command list: cobra runs PreRun before RunE.
func TestEveryInstallEntryPointRecordsTheStateFirst(t *testing.T) {
	for _, cmd := range []*cobra.Command{RootCmd, wireguardCmd, k8sCmd} {
		t.Run(cmd.Name(), func(t *testing.T) {
			calls := 0
			restore := recordBeforeInstall
			recordBeforeInstall = func(string) (patchfacts.BeforeInstallOutcome, error) {
				calls++
				return patchfacts.BeforeInstallRecorded, nil
			}
			defer func() { recordBeforeInstall = restore }()

			if cmd.PreRun == nil {
				t.Fatalf("%s has no PreRun, so it does not record the state before the install", cmd.Name())
			}
			if cmd.PersistentPreRun != nil || cmd.PersistentPreRunE != nil || cmd.PreRunE != nil {
				t.Fatalf("%s carries another pre-run hook, which cobra would run instead of or beside the record", cmd.Name())
			}
			cmd.PreRun(cmd, nil)
			if calls != 1 {
				t.Errorf("the record ran %d times, want once", calls)
			}
		})
	}
}

// A failed record does not fail the install: the hook logs and returns.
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

	recordStateBeforeInstall(RootCmd, nil)
	if len(logged) != 1 || logged[0].Error() != "read-only file system" {
		t.Errorf("logged = %v, want the one record error", logged)
	}
}
