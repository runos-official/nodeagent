package install

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/runos-official/nodeagent/agentstream"
	"github.com/runos-official/nodeagent/backend"
	"github.com/runos-official/nodeagent/roslog"
	"github.com/runos-official/nodeagent/uc/autosecurity"
	"github.com/runos-official/nodeagent/uc/install"
	"github.com/runos-official/nodeagent/uc/installstate"
	"github.com/runos-official/nodeagent/uc/sync"
	"github.com/runos-official/nodeagent/version"
)

// defaultApplyWaitBound is how long an install waits for an automatic security change
// in flight. The longest apply is the 60 second handler bound plus the unit
// restore and the re-mask, each with its own 40 second bound.
const defaultApplyWaitBound = 150 * time.Second

// The steps and the node parts of the install entry points. They are
// variables so a test can run each command over stubs.
var (
	installVpn       = install.InstallVpn
	forceVpnSync     = sync.ForceVpnSync
	installK8s       = install.K8s
	recordCompletion = func() error {
		return backend.AddNodelog(3, "NodeInstallation", "Installation completed successfully")
	}
	markPatchFacts = agentstream.MarkNodePatchFactsAfterInstall
	installStore   = installstate.System()
	applyLockPath  = autosecurity.LockPath
	applyWaitBound = defaultApplyWaitBound
)

// errRecordStart: the install could not record that it starts to change the
// node, so it runs no command. Without the record, a killed install would
// leave the node open to an "on".
var errRecordStart = errors.New("cannot record on this node that the install starts to change it")

const recordStartRemedy = "fix the cause above, then run 'sudo runos install' again"

// entryPoint is one install command.
type entryPoint struct {
	// command is what the operator typed.
	command string
	// completesNode is true for an entry point that installs Kubernetes. It
	// records the incomplete install fact before its first command, and its
	// success removes the fact. The WireGuard phase alone does neither.
	completesNode bool
	// run runs the steps. Each step that fetches a command list calls
	// beforeCommands after the fetch and before the first command.
	run func(beforeCommands func() error) error
	// completed runs after a successful install, when set.
	completed func()
}

// runEntryPoint runs one install command. The process holds the running
// install fact for its whole run, so no automatic security "on" changes the
// node meanwhile (finding 439).
func runEntryPoint(e entryPoint) error {
	ctx := context.Background()
	session, err := installStore.Begin(ctx, waitForSecurityApply)
	if err != nil {
		return roslog.Fail("Start the install", err.Error(),
			fmt.Sprintf("run 'sudo %s' again when the cause above is gone", e.command))
	}
	// Deferred calls run last first: the report trigger is written while the
	// running fact still holds, and the daemon reports when the fact ends.
	defer session.End()
	defer markPatchFacts()
	recordStateBeforeInstall()

	beforeCommands := func() error {
		if !e.completesNode {
			return nil
		}
		if err := session.MarkChanging(version.Version, e.command); err != nil {
			return fmt.Errorf("%w: %w; run `sudo runos install` again", errRecordStart, err)
		}
		return nil
	}
	if err := e.run(beforeCommands); err != nil {
		return err
	}
	if e.completesNode {
		if err := session.Complete(); err != nil {
			return roslog.Fail("Record the completed install",
				err.Error()+"; RunOS keeps automatic security updates off until an install records its completion",
				"fix the cause above, then run 'sudo runos install' again")
		}
	}
	if e.completed != nil {
		e.completed()
	}
	return nil
}

// stepFailed reports the failure of one install step. A step that could not
// record its start has its own remedy: the step itself never ran.
func stepFailed(step string, err error, remedy string) error {
	if errors.Is(err, errRecordStart) {
		remedy = recordStartRemedy
	}
	return roslog.Fail(step, err.Error(), remedy)
}

// waitForSecurityApply returns once no automatic security change runs on the
// node: it takes the apply lock and releases it at once. The install already
// holds the running fact, so every later "on" is refused inside that lock.
func waitForSecurityApply(ctx context.Context) error {
	unlock, err := autosecurity.NewFileLock(applyLockPath, 0)(ctx)
	if errors.Is(err, autosecurity.ErrBusy) {
		roslog.InstallInfo("Waiting for an automatic security change on this node to end")
		unlock, err = autosecurity.NewFileLock(applyLockPath, applyWaitBound)(ctx)
	}
	switch {
	case errors.Is(err, autosecurity.ErrBusy):
		return fmt.Errorf("an automatic security change still runs on this node after %s; wait two minutes and run `sudo runos install` again", applyWaitBound)
	case err != nil:
		return fmt.Errorf("cannot take the automatic security lock before the install: %w; run `sudo runos install` again", err)
	}
	unlock()
	return nil
}
