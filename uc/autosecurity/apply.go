package autosecurity

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/runos-official/nodeagent/uc/installstate"
	"github.com/runos-official/nodeagent/uc/patchfacts"
)

// The results of contract K2.
const (
	ResultApplied = "applied"
	ResultRefused = "refused_set_outside_runos"
	ResultFailed  = "failed"
)

// The reason codes of a failed result. A reason is "<code>: <one sentence>".
// A refused result carries no reason: the result says it all.
const (
	ReasonInvalidPayload          = "invalid_payload"
	ReasonBusy                    = "busy"
	ReasonNotInstalled            = "unattended_upgrades_not_installed"
	ReasonUnmarkedFile            = "unmarked_file_at_runos_path"
	ReasonStateUnknown            = "state_unknown"
	ReasonStateUnreadable         = "state_unreadable"
	ReasonWriteFailed             = "write_failed"
	ReasonEffectiveConfigMismatch = "effective_config_mismatch"
	ReasonUnitChangeFailed        = "unit_change_failed"
	ReasonMaskFailed              = "mask_failed"
	ReasonReadbackMismatch        = "readback_mismatch"
	ReasonInstallRunning          = "install_running"
	ReasonNodeInstallIncomplete   = "node_install_incomplete"
)

// The kubeconfig files of a Kubernetes install: a worker has the first, a
// control plane has both.
const (
	kubeletKubeconfig = "/etc/kubernetes/kubelet.conf"
	adminKubeconfig   = "/etc/kubernetes/admin.conf"
)

// Request is the payload of contract K2.
type Request struct {
	Enabled              bool
	ForceKernelExclusion bool
}

// Reply is the reply of contract K2. AutomaticUpdateUnitState and
// KernelPackagesExcluded come from a fresh read after the last step.
type Reply struct {
	Result                   string `json:"result"`
	Reason                   string `json:"reason,omitempty"`
	AutomaticUpdateUnitState string `json:"automaticUpdateUnitState"`
	KernelPackagesExcluded   *bool  `json:"kernelPackagesExcluded"`
}

// Status is what `runos maintenance auto-security status` prints. It changes
// nothing on the node.
type Status struct {
	AutomaticUpdateUnitState string `json:"automaticUpdateUnitState"`
	Reason                   string `json:"reason,omitempty"`
	AutoUpdatePolicyVersion  *int   `json:"autoUpdatePolicyVersion"`
	KernelPackagesExcluded   *bool  `json:"kernelPackagesExcluded"`
	KernelExclusionForced    *bool  `json:"kernelExclusionForced"`
	GPUPresence              string `json:"gpuPresence"`
	AutoUpdateCapability     int    `json:"autoUpdateCapability"`
}

// ErrBusy is the lock refusal: another apply held the lock past the bound.
var ErrBusy = errors.New("another automatic security change holds the lock")

// units are the five automatic package units, in the order the classifier
// reads them. "Off" masks all five; "on" unmasks all five.
var units = []string{
	"apt-daily.timer",
	"apt-daily.service",
	"apt-daily-upgrade.timer",
	"apt-daily-upgrade.service",
	"unattended-upgrades.service",
}

// timers are the two units that start the automatic runs. Only these are
// stopped and enabled. A running apt-daily-upgrade.service is never stopped
// and never masked: either one interrupts dpkg (see applyLocked).
var timers = []string{"apt-daily.timer", "apt-daily-upgrade.timer"}

// LockPath is the lock file that the daemon handler, the start check, the
// local command and the uninstall share. The local command is a second
// process, so the lock is a file lock.
const LockPath = "/run/runos/auto-security.lock"

// LockBound is how long an apply waits for the lock before it answers busy.
const LockBound = 30 * time.Second

// CommandTimeout bounds one command.
const CommandTimeout = 20 * time.Second

// Node is the node the apply code changes. Every field is replaceable, so a
// test drives the code over a fake file system and a fake command runner.
type Node struct {
	// Run runs one program with its arguments and returns its combined output.
	Run func(ctx context.Context, name string, args ...string) (string, error)
	// ReadFile, ReadDir and Lstat read the node.
	ReadFile func(path string) ([]byte, error)
	ReadDir  func(path string) ([]os.DirEntry, error)
	Lstat    func(path string) (fs.FileInfo, error)
	// WriteFile replaces path with data in one rename, mode 0644.
	WriteFile func(path string, data []byte) error
	// Remove removes one file.
	Remove func(path string) error
	// MkdirAll creates a folder and its parents, mode 0755.
	MkdirAll func(path string) error
	// LookPath finds a program.
	LookPath func(file string) (string, error)
	// ProbeGPU returns patchfacts.GPUPresent, GPUAbsent or GPUUnknown. Nil
	// uses the PCI probe of the patch facts record over ReadFile and ReadDir.
	ProbeGPU func() string
	// Lock takes the apply lock and returns its release.
	Lock func(ctx context.Context) (func(), error)
	// InstallState reads the two node install facts: an install process runs,
	// and the last install that changed the node did not complete.
	InstallState func() (installstate.State, error)
	// CommandTimeout bounds one command; zero means the package default.
	CommandTimeout time.Duration
}

// SystemNode returns the Node of the machine the agent runs on.
func SystemNode() *Node {
	return &Node{
		Run:          runCommand,
		ReadFile:     os.ReadFile,
		ReadDir:      os.ReadDir,
		Lstat:        os.Lstat,
		WriteFile:    writeFileAtomic,
		Remove:       os.Remove,
		MkdirAll:     func(p string) error { return os.MkdirAll(p, 0o755) },
		LookPath:     exec.LookPath,
		Lock:         NewFileLock(LockPath, LockBound),
		InstallState: installstate.Read,
	}
}

func runCommand(ctx context.Context, name string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Env = append(os.Environ(), "LC_ALL=C")
	out, err := cmd.CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

// writeFileAtomic writes a temporary file in the same folder and renames it
// over path, so a reader sees the old file or the new one, never a part.
func writeFileAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(path)+".runos-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer os.Remove(name) // a no-op after the rename
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(0o644); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(name, path); err != nil {
		return err
	}
	if d, err := os.Open(dir); err == nil {
		_ = d.Sync()
		d.Close()
	}
	return nil
}

func (n *Node) timeout() time.Duration {
	if n.CommandTimeout > 0 {
		return n.CommandTimeout
	}
	return CommandTimeout
}

// command runs one command under ctx and the command timeout.
func (n *Node) command(ctx context.Context, name string, args ...string) (string, error) {
	cctx, cancel := context.WithTimeout(ctx, n.timeout())
	defer cancel()
	out, err := n.Run(cctx, name, args...)
	if err != nil {
		return out, fmt.Errorf("%s %s: %w: %s", name, strings.Join(args, " "), err, firstLine(out))
	}
	return out, nil
}

// read is the classifier read of the patch facts record. It runs on its own
// timeout, not the request context, so the reply after a timed-out request
// still carries a fresh state.
func (n *Node) read() patchfacts.AutomaticUpdates {
	return n.collector().ReadAutomaticUpdates()
}

func (n *Node) collector() *patchfacts.Collector {
	return patchfacts.NewFrom(patchfacts.Sources{
		Run: func(name string, args ...string) (string, error) {
			ctx, cancel := context.WithTimeout(context.Background(), n.timeout())
			defer cancel()
			return n.Run(ctx, name, args...)
		},
		ReadFile: n.ReadFile,
		ReadDir:  n.ReadDir,
	})
}

func (n *Node) probeGPU() string {
	if n.ProbeGPU != nil {
		return n.ProbeGPU()
	}
	presence, _ := n.collector().ProbeGPU()
	return presence
}

// reply builds a K2 reply with a fresh read.
func (n *Node) reply(result, reason string) Reply {
	r := n.read()
	return Reply{Result: result, Reason: reason, AutomaticUpdateUnitState: r.State, KernelPackagesExcluded: r.KernelPackagesExcluded}
}

func failed(code, format string, args ...any) string {
	return code + ": " + fmt.Sprintf(format, args...)
}

// installGate refuses "on" while the node install is not complete: an install
// process runs, the last install that changed the node did not complete, or
// the node has no Kubernetes install. An "on" in the middle of an install
// unmasks the automatic update units, and an unattended run then takes the
// package lock from the install. It changes nothing. "Off" passes, because it
// only masks and removes. Like gate, it runs before the lock and again inside
// it: an install takes its own lock first and then waits for the apply lock,
// so no "on" can change the node after the install has started.
func (n *Node) installGate(enabled bool) (string, string) {
	if !enabled {
		return "", ""
	}
	state, err := n.InstallState()
	if err != nil {
		return ResultFailed, failed(ReasonStateUnreadable, "cannot read the node install state: %v; nothing changed", err)
	}
	switch {
	case state.Running:
		return ResultFailed, failed(ReasonNodeInstallIncomplete, "a node install runs on this node now; nothing changed. Wait for the install to end; RunOS then sends the setting again.")
	case state.Incomplete:
		return ResultFailed, failed(ReasonNodeInstallIncomplete, `the last node install on this node did not complete; nothing changed. If this node never became ready in RunOS, run "sudo runos install" again. If it runs in its cluster, run "sudo runos install k8s": RunOS then does not install Kubernetes again, and it ends this state.`)
	}
	installed := false
	for _, path := range []string{kubeletKubeconfig, adminKubeconfig} {
		switch _, err := n.Lstat(path); {
		case err == nil:
			installed = true
		case !errors.Is(err, fs.ErrNotExist):
			return ResultFailed, failed(ReasonStateUnreadable, "cannot read %s: %v; nothing changed", path, err)
		}
	}
	if !installed {
		return ResultFailed, failed(ReasonNodeInstallIncomplete, `this node has no Kubernetes install yet; nothing changed. Run "sudo runos install" (or "sudo runos install k8s" after the WireGuard phase).`)
	}
	return "", ""
}

// gate decides, before any write, whether the node may be changed. It returns
// an empty result when the change may go on, and otherwise the K2 result and
// its reason. It is pure, and both the instruction and the local command run
// it, before the lock and again inside it.
//
// RunOS never replaces or removes a file it does not own, so an unmarked file
// at a RunOS path refuses the change whatever the units say.
func gate(r patchfacts.AutomaticUpdates) (string, string) {
	if r.State == patchfacts.UnitStateEnabledOutsideRunOS {
		return ResultRefused, ""
	}
	anyMarked := false
	for _, f := range r.Files {
		switch f.Kind {
		case patchfacts.PolicyFileUnmarked:
			return ResultFailed, failed(ReasonUnmarkedFile, "%s has no RunOS ownership line, and RunOS never replaces a file it does not own (%s)", f.Path, f.Detail)
		case patchfacts.PolicyFileUnreadable:
			return ResultFailed, failed(ReasonStateUnreadable, "cannot read %s: %s", f.Path, f.Detail)
		}
		if f.Marked() {
			anyMarked = true
		}
	}
	if !r.UnitsRead {
		return ResultFailed, failed(ReasonStateUnreadable, "cannot read the automatic update units: %s", r.Reason)
	}
	if r.State == patchfacts.UnitStateUnknown && !anyMarked {
		return ResultFailed, failed(ReasonStateUnknown, "the node matches no automatic update state that RunOS can change: %s", r.Reason)
	}
	return "", ""
}

// check runs the install gate and then the node gate. The install gate comes
// first: the unit state during an install is a passing state, and the reply
// must name the install, not a state that the install is about to change.
func (n *Node) check(req Request) (string, string) {
	if result, reason := n.installGate(req.Enabled); result != "" {
		return result, reason
	}
	return gate(n.read())
}

// Apply runs one K2 request: the gates, the lock, the gates again, then on or
// off. It never returns without a reply.
func (n *Node) Apply(ctx context.Context, req Request) Reply {
	if result, reason := n.check(req); result != "" {
		return n.reply(result, reason)
	}
	unlock, err := n.Lock(ctx)
	if err != nil {
		return n.reply(ResultFailed, failed(ReasonBusy, "%v for more than %s", err, LockBound))
	}
	defer unlock()
	return n.applyLocked(ctx, req)
}

func (n *Node) applyLocked(ctx context.Context, req Request) Reply {
	if result, reason := n.check(req); result != "" {
		return n.reply(result, reason)
	}
	// NO CHANGE WHILE AN INSTALL RUNS. A masked unit loads as /dev/null, so
	// systemd gives the running oneshot install the default 90 second start
	// timeout and kills it mid-dpkg (measured: TimeoutStartUSec is infinity
	// unmasked and 1min 30s masked). Removing the needrestart drop-in during
	// a run would also let the rest of the run restart the RunOS services.
	// Conductor sends its value again after the run.
	running, err := n.installRunning(ctx)
	if err != nil {
		return n.reply(ResultFailed, failed(ReasonStateUnreadable, "cannot read %s: %v; nothing changed", upgradeService, err))
	}
	if running {
		return n.reply(ResultFailed, failed(ReasonInstallRunning, "%s runs an install now; nothing changed, try again after the run", upgradeService))
	}
	if req.Enabled {
		return n.on(ctx, req.ForceKernelExclusion)
	}
	return n.off(ctx)
}

// The maskAll errors after which no file may change.
var (
	// errInstallRunning: an install runs, so upgradeService stays unmasked.
	errInstallRunning = errors.New(upgradeService + " runs an install, so it stays unmasked until the run ends")
	// errInstallUnknown: the activity read failed, so RunOS cannot tell
	// whether an install runs.
	errInstallUnknown = errors.New("RunOS cannot tell whether " + upgradeService + " runs an install")
	// errUnitsUnreadable: the unit states could not be read before any
	// change, so nothing changed.
	errUnitsUnreadable = errors.New("cannot read the automatic package units before the change")
	// errRestoreFailed: an aborted apply could not put the units back as it
	// found them. The node changed, so the reply is not retryable.
	errRestoreFailed = errors.New("the units could not be put back as the apply found them")
)

// unitSnap is the state of one unit before an apply changes it.
type unitSnap struct{ loadState, activeState, fileState string }

// unitStates reads the load, active and unit file state of the five units.
func (n *Node) unitStates(ctx context.Context) (map[string]unitSnap, error) {
	out, err := n.command(ctx, "systemctl", append([]string{"show", "--property=Id,LoadState,ActiveState,UnitFileState"}, units...)...)
	if err != nil {
		return nil, err
	}
	// systemctl show prints one block per unit, separated by a blank line,
	// with the properties in its own order, so each block is read whole.
	states := map[string]unitSnap{}
	for _, block := range strings.Split(strings.ReplaceAll(out, "\r", ""), "\n\n") {
		props := map[string]string{}
		for _, line := range strings.Split(block, "\n") {
			if key, value, ok := strings.Cut(strings.TrimSpace(line), "="); ok {
				props[key] = value
			}
		}
		if id := props["Id"]; id != "" {
			states[id] = unitSnap{loadState: props["LoadState"], activeState: props["ActiveState"], fileState: props["UnitFileState"]}
		}
	}
	for _, u := range units {
		if states[u].loadState == "" {
			return nil, fmt.Errorf("systemctl show printed no LoadState for %s", u)
		}
		if states[u].activeState == "" {
			return nil, fmt.Errorf("systemctl show printed no ActiveState for %s", u)
		}
	}
	return states, nil
}

// maskAll stops the timers and masks the units. It skips a running install.
// A second activity check protects an install that starts during the mask.
// That check and recovery have their own timeouts, even if the request ends.
// The first mask of on or off restores the prior state on any failure.
// The re-mask after a policy failure keeps the masks it applies.
func (n *Node) maskAll(ctx context.Context, restore bool) error {
	var before map[string]unitSnap
	if restore {
		b, err := n.unitStates(ctx)
		if err != nil {
			return fmt.Errorf("%w: %v", errUnitsUnreadable, err)
		}
		before = b
	}
	if _, err := n.command(ctx, "systemctl", append([]string{"stop"}, timers...)...); err != nil {
		if restore {
			return n.restoreUnits(before, nil, err)
		}
		return err
	}
	running, err := n.installRunning(ctx)
	if err != nil || (running && restore) {
		// Nothing is masked yet; only the timers stopped.
		cause := errInstallRunning
		if err != nil {
			cause = fmt.Errorf("%w: %v", errInstallUnknown, err)
		}
		if restore {
			return n.restoreUnits(before, nil, cause)
		}
		return cause
	}
	toMask := units
	if running {
		toMask = nil
		for _, u := range units {
			if u != upgradeService {
				toMask = append(toMask, u)
			}
		}
	}
	_, maskErr := n.command(ctx, "systemctl", append([]string{"mask"}, toMask...)...)
	if running {
		if maskErr != nil {
			return fmt.Errorf("%w; the mask of the other units failed: %v", errInstallRunning, maskErr)
		}
		return errInstallRunning
	}

	rctx, cancel := context.WithTimeout(context.Background(), 2*n.timeout())
	defer cancel()
	running, err = n.installRunning(rctx)
	cause := maskErr
	recoveredUpgrade := false
	if err != nil || running {
		cause = errInstallRunning
		if err != nil {
			cause = fmt.Errorf("%w: %v", errInstallUnknown, err)
		}
		// Keep an inherited mask when the read fails. If this attempt masked
		// the service, unmask it before restoring the other units.
		if !restore || running || before[upgradeService].loadState != "masked" {
			if uerr := n.unmaskUpgrade(rctx); uerr != nil {
				cause = fmt.Errorf("%w; %w: the unmask of %s failed: %v", cause, errRestoreFailed, upgradeService, uerr)
			} else {
				recoveredUpgrade = true
			}
		}
	}
	if restore && cause != nil {
		var unmask []string
		for _, u := range toMask {
			if u == upgradeService && recoveredUpgrade {
				continue
			}
			// Plain unmask removes only the persistent mask. A runtime
			// mask remains in place.
			if snap := before[u]; snap.loadState != "masked" || snap.fileState == "masked-runtime" {
				unmask = append(unmask, u)
			}
		}
		return n.restoreUnits(before, unmask, cause)
	}
	return cause
}

// How often and how far apart maskAll tries to unmask a running install.
var (
	unmaskTries = 3
	unmaskPause = time.Second
)

// unmaskUpgrade unmasks the upgrade service and tries again after a failure:
// systemd can stop an install that stays masked, and a package then stays half
// configured.
func (n *Node) unmaskUpgrade(ctx context.Context) error {
	for try := 1; ; try++ {
		_, err := n.command(ctx, "systemctl", "unmask", upgradeService)
		if err == nil || try == unmaskTries {
			return err
		}
		select {
		case <-ctx.Done():
			return err
		case <-time.After(unmaskPause):
		}
	}
}

// restoreUnits removes the new masks and restarts the timers that were active.
// It adds errRestoreFailed to the cause if recovery fails.
func (n *Node) restoreUnits(before map[string]unitSnap, unmask []string, cause error) error {
	ctx, cancel := context.WithTimeout(context.Background(), 2*n.timeout())
	defer cancel()
	var start []string
	for _, t := range timers {
		if before[t].activeState == "active" {
			start = append(start, t)
		}
	}
	if len(unmask) > 0 {
		if _, err := n.command(ctx, "systemctl", append([]string{"unmask"}, unmask...)...); err != nil {
			return fmt.Errorf("%w; %w: %v", cause, errRestoreFailed, err)
		}
	}
	if len(start) > 0 {
		if _, err := n.command(ctx, "systemctl", append([]string{"start"}, start...)...); err != nil {
			return fmt.Errorf("%w; %w: %v", cause, errRestoreFailed, err)
		}
	}
	return cause
}

// maskFailure is the reply of a maskAll error before any file changed. After
// one of the maskAll errors that guard a run it does not mask again, because
// a mask could kill the run. Of the codes of this reply only install_running
// is retryable, and maskAll answers it only after it restored the units.
func (n *Node) maskFailure(code string, err error) Reply {
	switch {
	case errors.Is(err, errRestoreFailed):
		return n.reply(ResultFailed, failed(ReasonUnitChangeFailed, "%v; no file changed", err))
	case errors.Is(err, errInstallRunning):
		return n.reply(ResultFailed, failed(ReasonInstallRunning, "%v; the units are as the apply found them and no file changed", err))
	case errors.Is(err, errInstallUnknown), errors.Is(err, errUnitsUnreadable):
		return n.reply(ResultFailed, failed(ReasonStateUnreadable, "%v; no file changed", err))
	}
	return n.reply(ResultFailed, failed(code, "%v; no file changed", err))
}

// remask masks the units again after a failure. It runs on its own timeout,
// so a request that ran out of time still leaves the node masked.
func (n *Node) remask(reason string) string {
	ctx, cancel := context.WithTimeout(context.Background(), 2*n.timeout())
	defer cancel()
	if err := n.maskAll(ctx, false); err != nil {
		return reason + "; the units could not all be masked again: " + err.Error()
	}
	return reason
}

// on writes the three RunOS files, proves the effective apt configuration, and
// then lets the units run. A failure after the mask leaves the five units
// masked; the files that were written stay, and the next "on" repairs them.
func (n *Node) on(ctx context.Context, force bool) Reply {
	if _, err := n.LookPath("unattended-upgrade"); err != nil {
		return n.reply(ResultFailed, failed(ReasonNotInstalled, "the unattended-upgrade program is not on this node: %v", err))
	}
	gpu := n.probeGPU()
	excluded := force || gpu != patchfacts.GPUAbsent
	files, err := Render(excluded, force)
	if err != nil {
		return n.reply(ResultFailed, failed(ReasonWriteFailed, "cannot render the policy: %v", err))
	}

	if err := n.maskAll(ctx, true); err != nil {
		return n.maskFailure(ReasonUnitChangeFailed, err)
	}

	for _, path := range patchfacts.RunOSPolicyPaths {
		info, err := n.Lstat(path)
		switch {
		case errors.Is(err, fs.ErrNotExist):
		case err != nil:
			return n.reply(ResultFailed, n.remask(failed(ReasonWriteFailed, "cannot read the type of %s: %v; no file changed", path, err)))
		case info.Mode()&fs.ModeSymlink != 0:
			return n.reply(ResultFailed, n.remask(failed(ReasonWriteFailed, "%s is a symbolic link, and RunOS writes only a regular file there", path)))
		}
	}
	if err := n.MkdirAll(filepath.Dir(patchfacts.PathRunOSNeedrestart)); err != nil {
		return n.reply(ResultFailed, n.remask(failed(ReasonWriteFailed, "cannot create %s: %v", filepath.Dir(patchfacts.PathRunOSNeedrestart), err)))
	}
	for _, path := range patchfacts.RunOSPolicyPaths {
		if err := n.WriteFile(path, files[path]); err != nil {
			return n.reply(ResultFailed, n.remask(failed(ReasonWriteFailed, "cannot write %s: %v", path, err)))
		}
	}

	dump, err := n.command(ctx, "apt-config", "dump", "Unattended-Upgrade", "APT::Periodic")
	if err != nil {
		return n.reply(ResultFailed, n.remask(failed(ReasonEffectiveConfigMismatch, "cannot read the effective apt configuration: %v", err)))
	}
	if err := CheckEffective(dump, excluded); err != nil {
		return n.reply(ResultFailed, n.remask(failed(ReasonEffectiveConfigMismatch, "%v", err)))
	}

	if _, err := n.command(ctx, "systemctl", append([]string{"unmask"}, units...)...); err != nil {
		return n.reply(ResultFailed, n.remask(failed(ReasonUnitChangeFailed, "%v", err)))
	}
	if _, err := n.command(ctx, "systemctl", append([]string{"enable", "--now"}, timers...)...); err != nil {
		return n.reply(ResultFailed, n.remask(failed(ReasonUnitChangeFailed, "%v", err)))
	}

	r := n.read()
	if r.State != patchfacts.UnitStateRunOSManaged {
		return n.reply(ResultFailed, n.remask(failed(ReasonReadbackMismatch, "the node reads %s after the apply, want %s: %s", r.State, patchfacts.UnitStateRunOSManaged, r.Reason)))
	}
	if r.KernelPackagesExcluded == nil || *r.KernelPackagesExcluded != excluded {
		return n.reply(ResultFailed, n.remask(failed(ReasonReadbackMismatch, "the kernel exclusion reads %s after the apply, want %t", boolText(r.KernelPackagesExcluded), excluded)))
	}
	return Reply{Result: ResultApplied, AutomaticUpdateUnitState: r.State, KernelPackagesExcluded: r.KernelPackagesExcluded}
}

// off masks the units and then removes the RunOS files. It removes a file only
// when the file carries an ownership line, and it changes no Ubuntu file.
func (n *Node) off(ctx context.Context) Reply {
	if err := n.maskAll(ctx, true); err != nil {
		return n.maskFailure(ReasonMaskFailed, err)
	}
	r := n.read()
	if r.State != patchfacts.UnitStateMasked {
		return n.reply(ResultFailed, failed(ReasonMaskFailed, "the node reads %s after the mask, want %s; no file was removed", r.State, patchfacts.UnitStateMasked))
	}
	for _, f := range r.Files {
		if !f.Marked() {
			continue
		}
		if err := n.Remove(f.Path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return n.reply(ResultFailed, failed(ReasonWriteFailed, "cannot remove %s: %v; the units stay masked", f.Path, err))
		}
	}
	r = n.read()
	if r.State != patchfacts.UnitStateMasked {
		return n.reply(ResultFailed, failed(ReasonReadbackMismatch, "the node reads %s after the removal, want %s", r.State, patchfacts.UnitStateMasked))
	}
	for _, f := range r.Files {
		if f.Kind != patchfacts.PolicyFileAbsent {
			return n.reply(ResultFailed, failed(ReasonReadbackMismatch, "%s is still %s after the removal", f.Path, f.Kind))
		}
	}
	return Reply{Result: ResultApplied, AutomaticUpdateUnitState: r.State, KernelPackagesExcluded: r.KernelPackagesExcluded}
}

// upgradeService is the unit that runs an automatic install.
const upgradeService = "apt-daily-upgrade.service"

// installRunning reports whether upgradeService runs now.
func (n *Node) installRunning(ctx context.Context) (bool, error) {
	out, err := n.command(ctx, "systemctl", "show", "--property=ActiveState", upgradeService)
	if err != nil {
		return false, err
	}
	for _, line := range strings.Split(out, "\n") {
		if v, ok := strings.CutPrefix(strings.TrimSpace(line), "ActiveState="); ok {
			switch v {
			case "active", "activating", "deactivating", "reloading":
				return true, nil
			}
			return false, nil
		}
	}
	return false, fmt.Errorf("systemctl printed no ActiveState line")
}

// ApplyPayload decodes a K2 payload and applies it. It returns an error only
// when the payload is not JSON. Every other outcome is a K2 reply, so a
// payload with no boolean "enabled" gives failed with invalid_payload.
func (n *Node) ApplyPayload(ctx context.Context, raw []byte) (Reply, error) {
	if !json.Valid(raw) {
		return Reply{}, errors.New("the SET_AUTOMATIC_SECURITY_UPDATES payload is not JSON")
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil || fields == nil {
		return n.reply(ResultFailed, failed(ReasonInvalidPayload, "the payload is not a JSON object")), nil
	}
	enabled, ok := jsonBool(fields["enabled"])
	if !ok {
		return n.reply(ResultFailed, failed(ReasonInvalidPayload, "the payload has no boolean enabled")), nil
	}
	force := false
	if v, present := fields["forceKernelExclusion"]; present {
		if force, ok = jsonBool(v); !ok {
			return n.reply(ResultFailed, failed(ReasonInvalidPayload, "forceKernelExclusion is not a boolean")), nil
		}
	}
	return n.Apply(ctx, Request{Enabled: enabled, ForceKernelExclusion: force}), nil
}

func jsonBool(v json.RawMessage) (bool, bool) {
	switch string(bytes.TrimSpace(v)) {
	case "true":
		return true, true
	case "false":
		return false, true
	}
	return false, false
}

// Status reads the node and changes nothing.
func (n *Node) Status() Status {
	r := n.read()
	s := Status{
		AutomaticUpdateUnitState: r.State,
		Reason:                   r.Reason,
		AutoUpdatePolicyVersion:  r.PolicyVersion,
		KernelPackagesExcluded:   r.KernelPackagesExcluded,
		GPUPresence:              n.probeGPU(),
		AutoUpdateCapability:     patchfacts.AutoUpdateCapability,
	}
	if f, ok := aptPolicyFile(r); ok {
		v := forcedFromBody(f.Body)
		s.KernelExclusionForced = &v
	}
	return s
}

// StoredForce is the forced value that the valid apt policy file keeps, and
// false when no valid file exists.
func (n *Node) StoredForce() bool {
	f, ok := aptPolicyFile(n.read())
	return ok && forcedFromBody(f.Body)
}

func aptPolicyFile(r patchfacts.AutomaticUpdates) (patchfacts.PolicyFileStatus, bool) {
	for _, f := range r.Files {
		if f.Path == patchfacts.PathRunOSUnattendedUpgrades && f.Kind == patchfacts.PolicyFileValid {
			return f, true
		}
	}
	return patchfacts.PolicyFileStatus{}, false
}

// forcedFromBody reads the forced declaration from the body of a valid apt
// policy file: the second line after the ownership line.
func forcedFromBody(body []byte) bool {
	return storedForce(append([]byte("\n"), body...))
}

// StartCheck runs at agent start. On a managed node it probes the GPU again,
// and it runs "on" with the stored forced value when the exclusion that
// follows differs from the declared one. In every other state it does
// nothing. It reports whether "on" ran and changed the node, and the reply.
// A reply that is Retryable changed nothing: the caller runs the check again
// later, because no other path repairs the exclusion of a node that stays
// runos_managed.
func (n *Node) StartCheck(ctx context.Context) (bool, Reply) {
	if r := n.read(); r.State != patchfacts.UnitStateRunOSManaged {
		return false, Reply{AutomaticUpdateUnitState: r.State, KernelPackagesExcluded: r.KernelPackagesExcluded}
	}
	unlock, err := n.Lock(ctx)
	if err != nil {
		return false, n.reply(ResultFailed, failed(ReasonBusy, "%v for more than %s", err, LockBound))
	}
	defer unlock()

	r := n.read()
	if r.State != patchfacts.UnitStateRunOSManaged {
		return false, Reply{AutomaticUpdateUnitState: r.State, KernelPackagesExcluded: r.KernelPackagesExcluded}
	}
	f, _ := aptPolicyFile(r)
	forced := forcedFromBody(f.Body)
	want := forced || n.probeGPU() != patchfacts.GPUAbsent
	if r.KernelPackagesExcluded != nil && *r.KernelPackagesExcluded == want {
		return false, Reply{Result: ResultApplied, AutomaticUpdateUnitState: r.State, KernelPackagesExcluded: r.KernelPackagesExcluded}
	}
	reply := n.applyLocked(ctx, Request{Enabled: true, ForceKernelExclusion: forced})
	if reply.Retryable() {
		// Nothing changed. The caller tries again later (finding 2172).
		return false, reply
	}
	return true, reply
}

func boolText(b *bool) string {
	if b == nil {
		return "null"
	}
	return fmt.Sprint(*b)
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i]
	}
	return s
}

// Retryable reports whether the reply is a failure that changed nothing and
// can pass later: an automatic install ran (install_running), another change
// held the lock (busy), or the node install is not complete
// (node_install_incomplete).
func (r Reply) Retryable() bool {
	switch r.failureCode() {
	case ReasonInstallRunning, ReasonBusy, ReasonNodeInstallIncomplete:
		return true
	}
	return false
}

// failureCode is the reason code of a failed reply, and empty otherwise.
func (r Reply) failureCode() string {
	if r.Result != ResultFailed {
		return ""
	}
	code, _, _ := strings.Cut(r.Reason, ":")
	return code
}

// NodeInstallIncomplete reports whether the reply refuses "on" because the
// node install is not complete.
func (r Reply) NodeInstallIncomplete() bool {
	return r.failureCode() == ReasonNodeInstallIncomplete
}
