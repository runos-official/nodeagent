package install

import (
	"github.com/runos-official/nodeagent/roslog"
	"github.com/runos-official/nodeagent/uc/patchfacts"
	"github.com/runos-official/nodeagent/version"
	"github.com/spf13/cobra"
)

// recordBeforeInstall records the automatic update state of the node before
// the install changes it. It is a variable so a test can replace it.
var recordBeforeInstall = patchfacts.RecordAutomaticUpdatesBeforeInstall

// logBeforeInstallFailure reports a failed record. It is a variable so a test
// can replace it.
var logBeforeInstallFailure = func(err error) {
	roslog.W("Could not record the automatic update state before the install", err)
	roslog.InstallWarning("Could not record the automatic update state before the install; the install continues")
}

// recordStateBeforeInstall is the PreRun of every install entry point. Cobra
// runs it before RunE, so it runs before the entry point fetches a command list
// from Nodeward, and so before the first list masks the automatic update units.
// A failure never fails the install.
func recordStateBeforeInstall(cmd *cobra.Command, args []string) {
	outcome, err := recordBeforeInstall(version.Version)
	if err != nil {
		logBeforeInstallFailure(err)
		return
	}
	roslog.I("Automatic update state before the install", "outcome", outcome.String())
}
