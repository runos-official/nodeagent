package agentstream

import (
	"fmt"
	"os"
	"os/exec"
	"time"

	"github.com/runos-official/nodeagent/commons"
	pb "github.com/runos-official/nodeagent/l2sec"
	"github.com/runos-official/nodeagent/roslog"
)

// UninstallNodeRequestType is the instruction type that uninstalls the node.
const UninstallNodeRequestType = "UNINSTALL_NODE"

// uninstallStartDelaySeconds is how long the detached unit waits before it starts
// the uninstall, so this response reaches nodeward first.
const uninstallStartDelaySeconds = 3

// HandleUninstallNode schedules the uninstall of Kubernetes, containerd and WireGuard,
// followed by a reboot, in a transient systemd unit that outlives this process, and
// answers at once.
//
// Goal 23 review, F9-c, second pass. The first fix ran commons.Uninstall(true) inline
// and rebooted from a goroutine. That cannot work: Uninstall's last steps are
// `systemctl stop runos`, which SIGTERMs this very process (KillMode=control-group),
// so the response was never sent and the goroutine died before it rebooted. Nodeward
// treated the silence as "offline" and the box kept an orphaned kube-apiserver when
// `kubeadm reset` had failed. Measured on the goal 23 reset of a test cluster, 2026-08-16: every
// machine was wiped, none rebooted by itself.
//
// So the work moves out of the agent's cgroup: `runos uninstall --yes` runs in a
// systemd-run unit (its own scope, not stopped with runos.service) and reboots on
// success and on a partial wipe alike, because only a reboot clears a shim-orphaned
// API server. The reply says "scheduled", which is the truth: the uninstall has not
// happened yet when nodeward reads it, and the node record is deleted regardless.
//
// THE REPLY WAITS WHILE A PACKAGE UPDATE RUNS (FCR 4063). The uninstall can then
// not remove the packages yet, and this reply is the last word that the control
// plane hears from the node. So the handler answers "scheduled" when the update
// has ended, and an error that names the reason and the remedy when it still runs
// after uninstallReplyWindow. The uninstall itself starts at once in every case.
func HandleUninstallNode() (*pb.FromNodeAgent, error) {
	return handleUninstallNode(scheduleDetachedUninstall, systemUpdateWatch())
}

// The values of FromNodeAgent.UninstallState. An ERROR reply does not tell whether the
// uninstall of this request can still run, and the control plane may accept a new
// teardown of the node only when it cannot. A third value, "finished_failed", is
// part of the wire contract; this agent never sends it, because the uninstall ends
// after the reply, in a process that outlives the agent.
const (
	uninstallNotStarted  = "not_started"
	uninstallMayStillRun = "may_still_run"
)

// uninstallError is an error that also tells the control plane, in a field of the
// reply, whether the uninstall can still run.
type uninstallError struct {
	error
	state string
}

func (e *uninstallError) Unwrap() error { return e.error }

// uninstallReplyWindow is the longest the reply waits for a running package
// update. Nodeward takes a late reply for 600 seconds from the delete request,
// and it drains and removes the node in that time, before it asks for the
// uninstall. In the worst case that takes almost all of the time, so the window
// is short. It is also shorter than the time after which unanswered heartbeats end
// the connection (heartbeatFailureLimit). That alone is not enough, because the
// heartbeats can fail before the uninstall request arrives: see keepStream.
const uninstallReplyWindow = 60 * time.Second

// uninstallReplyGrace is how much longer than the window the stream is kept, so
// the reply can leave.
const uninstallReplyGrace = 30 * time.Second

// uninstallReplyPoll is the step between two looks at the running update. The
// uninstall probes the lock every commons.PackageLockPollInterval, so the reply
// leaves before the purge ends and the uninstall stops the agent.
const uninstallReplyPoll = time.Second

// updateWatch finds the process that holds the package lock and tells whether it
// still runs. Every field is a function value, so a test runs it on a fake clock.
type updateWatch struct {
	holder func() (pid int, lock string, err error)
	runs   func(pid int) bool
	now    func() time.Time
	sleep  func(time.Duration)
	// keepStream keeps the connection of the request open for the reply.
	keepStream func(time.Duration)
}

func systemUpdateWatch() updateWatch {
	return updateWatch{holder: commons.PackageLockHolder, runs: commons.ProcessRuns, now: time.Now, sleep: time.Sleep, keepStream: keepStream}
}

func handleUninstallNode(schedule func(int) error, watch updateWatch) (*pb.FromNodeAgent, error) {
	roslog.I("Executing HandleUninstallNode: scheduling a detached uninstall and reboot")
	// Read before the uninstall starts, so the holder is never its own apt-get.
	pid, lock, probeErr := watch.holder()
	if pid > 0 {
		// First of all: the next failed heartbeat can be the last one.
		watch.keepStream(uninstallReplyWindow + uninstallReplyGrace)
	}
	if err := schedule(uninstallStartDelaySeconds); err != nil {
		roslog.E("Could not schedule the detached uninstall", err)
		return nil, err
	}
	if probeErr != nil {
		roslog.W("Could not read the package lock; the uninstall reply does not wait", probeErr)
		return NoContentResponse, nil
	}
	if pid <= 0 {
		return NoContentResponse, nil
	}

	roslog.I("A package update runs, so the uninstall reply waits for it", "lock", lock, "pid", pid, "atMost", uninstallReplyWindow.String())
	// The process and not the lock: an update can release the lock between two
	// packages, and after the update the uninstall takes the lock itself.
	for start := watch.now(); watch.runs(pid); watch.sleep(uninstallReplyPoll) {
		if watch.now().Sub(start) >= uninstallReplyWindow {
			return nil, &uninstallError{partialUninstallError(lock), uninstallMayStillRun}
		}
	}
	return NoContentResponse, nil
}

// partialUninstallError is the reason that the teardown record of the node
// shows, so it is written for the person who reads that record.
func partialUninstallError(lock string) error {
	return fmt.Errorf("partial uninstall so far: the RunOS packages are still installed, because a package update on the machine still held %s after %d seconds. "+
		"The uninstall waits up to %d minutes for the update, then removes the packages and reboots the machine. "+
		"If RunOS or Kubernetes packages remain after the reboot, run `sudo runos uninstall --yes` on the machine",
		lock, int(uninstallReplyWindow.Seconds()), int(commons.UninstallPackageLockCeiling.Minutes()))
}

// scheduleDetachedUninstall starts `runos uninstall --yes` and then a reboot inside a
// transient systemd unit, after `delay` seconds. systemd-run puts the unit in its own
// cgroup, so `systemctl stop runos` (which the uninstall itself runs) does not kill it.
// The reboot runs unconditionally: `runos uninstall --yes` already reboots on a partial
// wipe, and on a clean wipe the machine reboots so cilium links, DRBD modules and any
// reparented process are gone and the box comes back joinable.
func scheduleDetachedUninstall(delay int) error {
	runner := uninstallCommandRunner{
		lookPath: exec.LookPath,
		run: func(name string, args ...string) ([]byte, error) {
			return exec.Command(name, args...).CombinedOutput()
		},
		start: func(name string, args ...string) (int, error) {
			cmd := exec.Command(name, args...)
			if err := cmd.Start(); err != nil {
				return 0, err
			}
			return cmd.Process.Pid, nil
		},
		permitDir: "/run",
	}
	return scheduleDetachedUninstallWith(delay, runner)
}

type uninstallCommandRunner struct {
	lookPath func(string) (string, error)
	run      func(string, ...string) ([]byte, error)
	start    func(string, ...string) (int, error)
	// permitDir is where the permit file of the uninstall goes. It is not /run/runos,
	// which the stop of the agent can remove.
	permitDir string
}

// scheduleDetachedUninstallWith returns an *uninstallError when it fails.
//
// A failed systemd-run does not prove that no unit exists: it also fails when the
// answer of systemd is late. So the script must first remove a permit file, and a
// failed schedule removes the same file. Only one of the two can succeed: when it
// is this function, the script ends without an uninstall, also when it starts later.
func scheduleDetachedUninstallWith(delay int, runner uninstallCommandRunner) error {
	permit, permitErr := newUninstallPermit(runner.permitDir)
	take := ""
	if permitErr != nil {
		// The uninstall matters more than the exact state of a failure.
		roslog.W("Could not create the permit file of the uninstall", permitErr)
	} else {
		take = fmt.Sprintf("rm '%s' || exit 0; ", permit)
	}
	script := fmt.Sprintf(
		"sleep %d; %s/usr/local/bin/runos uninstall --yes; systemctl reboot",
		delay, take,
	)
	err := startDetachedUninstall(delay, script, runner)
	if err == nil {
		return nil
	}
	if permitErr == nil && os.Remove(permit) == nil {
		return &uninstallError{err, uninstallNotStarted}
	}
	return &uninstallError{err, uninstallMayStillRun}
}

func newUninstallPermit(dir string) (string, error) {
	file, err := os.CreateTemp(dir, "runos-uninstall-")
	if err != nil {
		return "", err
	}
	return file.Name(), file.Close()
}

func startDetachedUninstall(delay int, script string, runner uninstallCommandRunner) error {
	path, err := runner.lookPath("systemd-run")
	if err != nil {
		// No systemd-run: fall back to a setsid'd shell, which also survives the agent's
		// stop because it is reparented to init rather than to runos.service.
		pid, startErr := runner.start("setsid", "/bin/sh", "-c", script)
		if startErr != nil {
			return fmt.Errorf("setsid fallback failed: %w", startErr)
		}
		roslog.I("Detached uninstall scheduled via setsid", "pid", pid)
		return nil
	}
	out, runErr := runner.run(path,
		"--collect",
		"--description", "RunOS node uninstall and reboot",
		"/bin/sh", "-c", script,
	)
	if runErr != nil {
		return fmt.Errorf("systemd-run failed: %v (%s)", runErr, string(out))
	}
	roslog.I("Detached uninstall scheduled via systemd-run", "delaySeconds", delay)
	return nil
}
