package commons

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"
)

// The package lock wait. A controlled package command (the Kubernetes node
// upgrade, `runos maintenance packages`) must behave correctly while an
// unattended run holds the package lock: it waits for the lock for a bounded
// time, and past that bound it fails with its own reason instead of a generic
// install failure.

// PackageLockCeiling is the longest one package command waits for the package
// lock, counted from its first wait.
const PackageLockCeiling = 600 * time.Second

// PackageLockPollInterval is the step between two lock probes.
const PackageLockPollInterval = 5 * time.Second

// PackageLockProgressInterval is the step between two progress reports while a
// command waits.
const PackageLockProgressInterval = 30 * time.Second

// PackageLockPaths are the package manager locks. apt and dpkg take them with
// fcntl record locks. apt-get update takes the lists lock, an install takes
// the archives lock and the two dpkg locks, and apt-mark takes the dpkg locks
// through dpkg --set-selections.
var PackageLockPaths = []string{
	"/var/lib/dpkg/lock-frontend",
	"/var/lib/dpkg/lock",
	"/var/lib/apt/lists/lock",
	"/var/cache/apt/archives/lock",
}

// ErrPackageLockTimeout is the error a package command returns when another
// process held the package lock for longer than the ceiling.
var ErrPackageLockTimeout = errors.New("package lock timeout")

// PackageLockTimeoutError is the error of a package command that gave up on
// the package lock. It wraps ErrPackageLockTimeout.
type PackageLockTimeoutError struct {
	// Lock is the path of the held lock, or "" when no probe or refusal named it.
	Lock string
	// Waited is how long the command waited.
	Waited time.Duration
}

func (e *PackageLockTimeoutError) Error() string {
	lock := e.Lock
	if lock == "" {
		lock = "a package manager lock"
	}
	return fmt.Sprintf("%v: %s was still held after %s", ErrPackageLockTimeout, lock, e.Waited.Round(time.Second))
}

func (e *PackageLockTimeoutError) Unwrap() error { return ErrPackageLockTimeout }

// packageLockRefusals are lower-case fragments of the texts apt and dpkg print
// when another process holds a package lock. The first three groups were
// captured on a build host (apt 2.6.2, dpkg 1.21); the others come from the
// apt and dpkg sources of older releases.
var packageLockRefusals = []string{
	// apt-pkg GetLock: "Could not get lock <path>. It is held by process <pid>
	// (<name>)", and before apt 1.9 "Could not get lock <path> - open (11:
	// Resource temporarily unavailable)".
	"could not get lock",
	// apt-pkg debSystem::Lock and the acquire and update code paths.
	"unable to acquire the dpkg frontend lock",
	"unable to lock the administration directory",
	"unable to lock directory",
	"unable to lock the download directory",
	// dpkg 1.20 and later: "dpkg frontend lock was locked by another process
	// with pid <pid>", "dpkg status database lock was locked by ...". dpkg
	// before 1.20: "dpkg frontend is locked by another process", "dpkg status
	// database is locked by another process".
	"was locked by another process",
	"is locked by another process",
}

// aptWaitLinePrefix starts the line apt prints while it waits for the lock
// with DPkg::Lock::Timeout. apt 2.8.4 prints it once a second even with no
// terminal (measured on Ubuntu 24.04), and the line quotes the refusal text,
// so the refusal test skips it: a command that printed it got the lock in the
// end, or printed a real refusal after it.
const aptWaitLinePrefix = "waiting for cache lock"

// refusalLines returns the lines of output, split at line feeds and carriage
// returns, without apt's own wait lines.
func refusalLines(output string) []string {
	var lines []string
	for _, line := range strings.FieldsFunc(output, func(r rune) bool { return r == '\n' || r == '\r' }) {
		if strings.HasPrefix(strings.ToLower(strings.TrimSpace(line)), aptWaitLinePrefix) {
			continue
		}
		lines = append(lines, line)
	}
	return lines
}

// isPackageLockFault reports whether output is apt saying that it cannot use a
// lock file at all, for example on a read-only file system or without root. apt
// then adds the same summary as for a held lock, but no wait can help. "Are you
// root?" alone is no sign: apt-mark also adds it when dpkg met a held lock.
func isPackageLockFault(output string) bool {
	for _, line := range refusalLines(output) {
		lower := strings.ToLower(line)
		// apt-pkg GetLock, when the open fails. For a held lock it says "Could
		// not get lock".
		if strings.Contains(lower, "could not open lock file") {
			return true
		}
		// apt-pkg debSystem::Lock. For a held lock it asks "is another process
		// using it?".
		if strings.Contains(lower, "unable to ") && strings.Contains(lower, "are you root?") {
			return true
		}
	}
	return false
}

// IsPackageLockRefusal reports whether output is apt or dpkg refusing to run
// because another process holds a package lock.
func IsPackageLockRefusal(output string) bool {
	if isPackageLockFault(output) {
		return false
	}
	for _, line := range refusalLines(output) {
		lower := strings.ToLower(line)
		for _, fragment := range packageLockRefusals {
			if strings.Contains(lower, fragment) {
				return true
			}
		}
	}
	return false
}

// lockNamedIn returns the longest package lock path that the refusal lines of
// output name, or "", so a refusal that names lock-frontend is not read as one
// for lock.
func lockNamedIn(output string) string {
	best := ""
	for _, line := range refusalLines(output) {
		for _, path := range PackageLockPaths {
			if strings.Contains(line, path) && len(path) > len(best) {
				best = path
			}
		}
	}
	return best
}

// PackageLockWait runs one package command and waits for the package lock
// before and between its attempts. Every field is a replaceable function value
// so a test runs it on a fake clock and a fake probe.
type PackageLockWait struct {
	// Ceiling is the longest the command waits, counted from its first wait.
	Ceiling time.Duration
	// Probe reports whether a package lock is held, and which one.
	Probe func() (held bool, lock string, err error)
	Now   func() time.Time
	Sleep func(time.Duration)
	// Progress, when set, is told when the wait starts and each
	// PackageLockProgressInterval after that.
	Progress func(lock string, waited time.Duration)
}

// NewPackageLockWait returns a wait with the production ceiling, the fcntl
// probe and the real clock.
func NewPackageLockWait(progress func(lock string, waited time.Duration)) PackageLockWait {
	return PackageLockWait{
		Ceiling:  PackageLockCeiling,
		Probe:    PackageLockHeld,
		Now:      time.Now,
		Sleep:    time.Sleep,
		Progress: progress,
	}
}

// Run runs the command and returns its result, after waiting for the package
// lock where needed:
//
//  1. While the probe says a lock is held, it sleeps PackageLockPollInterval.
//  2. It runs the command.
//  3. When the command failed because of a lock, it goes back to step 1. A
//     failure is because of a lock when the output is a lock refusal, or when
//     the command was killed as hung or exited 100 (apt's error code) while the
//     probe says a lock is held. While it waits for the dpkg lock with no
//     terminal, apt 2.6.2 (Debian 12) prints nothing, so the silence rule of
//     the shell runner can kill it during the wait; apt 2.8.4 (Ubuntu 24.04)
//     prints a wait line each second (both measured).
//  4. Every other result is returned as it is.
//
// Past the ceiling it returns a *PackageLockTimeoutError and the last output.
// A probe that fails does not block the command: the command runs, and the
// refusal test decides.
func (w PackageLockWait) Run(run func() (string, error)) (string, error) {
	start := w.Now()
	reported := false
	var lastReport time.Duration
	lastLock := ""
	lastOutput := ""

	// wait does one wait step for lock. It returns false when the ceiling is
	// reached.
	wait := func(lock string) bool {
		if lock != "" {
			lastLock = lock
		}
		waited := w.Now().Sub(start)
		if waited >= w.Ceiling {
			return false
		}
		if w.Progress != nil && (!reported || waited-lastReport >= PackageLockProgressInterval) {
			w.Progress(lastLock, waited)
			reported = true
			lastReport = waited
		}
		w.Sleep(PackageLockPollInterval)
		return true
	}
	timeout := func() (string, error) {
		return lastOutput, &PackageLockTimeoutError{Lock: lastLock, Waited: w.Now().Sub(start)}
	}

	for {
		for {
			held, lock, err := w.Probe()
			if err != nil || !held {
				break
			}
			if !wait(lock) {
				return timeout()
			}
		}

		out, err := run()
		if err == nil {
			return out, nil
		}
		lock, isLock := lockNamedIn(out), IsPackageLockRefusal(out)
		if !isLock && !isPackageLockFault(out) && (errors.Is(err, ErrCommandHung) || isExitCode(err, 100)) {
			if held, heldLock, probeErr := w.Probe(); probeErr == nil && held {
				isLock, lock = true, heldLock
			}
		}
		if !isLock {
			return out, err
		}
		lastOutput = out
		if !wait(lock) {
			return timeout()
		}
	}
}

func isExitCode(err error, code int) bool {
	var exitErr *exec.ExitError
	return errors.As(err, &exitErr) && exitErr.ExitCode() == code
}

// PackageLockHeld reports whether another process holds one of the package
// manager locks, and names the first lock it finds held.
//
// IT ASKS fcntl, NOT flock. apt takes these locks with an fcntl record lock
// (apt-pkg's GetLock) and so does dpkg, and on Linux an fcntl lock and a flock
// lock do not see each other. A flock probe would report every node as free.
//
// IT ASKS WITH F_GETLK, so the probe acquires nothing. F_GETLK reports the
// conflicting lock, if any, and needs only a readable file descriptor. A probe
// that took the lock to find out whether it was free would itself be a write.
//
// A lock file that does not exist is not a held lock: apt creates these files
// when it first needs them.
func PackageLockHeld() (bool, string, error) {
	for _, path := range PackageLockPaths {
		held, err := FcntlLockHeld(path)
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			return false, "", fmt.Errorf("cannot probe %s: %w", path, err)
		}
		if held {
			return true, path, nil
		}
	}
	return false, "", nil
}

// PackageLockHolder names the process that holds one of the package manager
// locks now, and that lock. The pid is 0 when every lock is free. It asks as
// PackageLockHeld does, so it acquires nothing.
func PackageLockHolder() (pid int, lock string, err error) {
	return packageLockHolder(PackageLockPaths)
}

// ProcessRuns tells whether a process runs. It asks with signal 0, which sends
// nothing to the process.
func ProcessRuns(pid int) bool {
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}

func packageLockHolder(paths []string) (int, string, error) {
	for _, path := range paths {
		held, pid, err := fcntlLockHolder(path)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return 0, "", fmt.Errorf("cannot probe %s: %w", path, err)
		}
		if held {
			return pid, path, nil
		}
	}
	return 0, "", nil
}

// FcntlLockHeld asks fcntl whether a write lock on the whole of path would
// conflict with a lock another process already holds.
func FcntlLockHeld(path string) (bool, error) {
	held, _, err := fcntlLockHolder(path)
	return held, err
}

// fcntlLockHolder is FcntlLockHeld with the pid of the process that holds the
// lock.
func fcntlLockHolder(path string) (bool, int, error) {
	f, err := os.Open(path)
	if err != nil {
		return false, 0, err
	}
	defer func() { _ = f.Close() }()

	lk := syscall.Flock_t{
		Type:   syscall.F_WRLCK,
		Whence: 0,
		Start:  0,
		Len:    0,
	}
	if err := syscall.FcntlFlock(f.Fd(), syscall.F_GETLK, &lk); err != nil {
		return false, 0, err
	}
	// F_GETLK leaves Type as F_UNLCK when nothing conflicts, and otherwise
	// fills it with the type and the pid of the conflicting lock.
	return lk.Type != syscall.F_UNLCK, int(lk.Pid), nil
}

// AptGetLockTimeoutOption makes apt-get itself wait for the dpkg locks, for at
// most the ceiling. It does not cover the lists lock of apt-get update
// (measured with apt 2.6.2: the update refused at once with the option set),
// so PackageLockWait waits for that lock.
var AptGetLockTimeoutOption = fmt.Sprintf("DPkg::Lock::Timeout=%d", int(PackageLockCeiling/time.Second))

// AptGetEnv is the environment of every controlled apt-get call: no question
// to a terminal, and needrestart lists the services to restart and restarts
// none. The caller restarts what it needs (the upgrade restarts kubelet), and
// a package's own maintainer script restarts its own service.
var AptGetEnv = []string{"DEBIAN_FRONTEND=noninteractive", "NEEDRESTART_MODE=l"}

// AptGetArgs returns the apt-get arguments of a controlled call, with the lock
// option first. The caller runs apt-get with AptGetEnv in its environment.
func AptGetArgs(args ...string) []string {
	return append([]string{"-o", AptGetLockTimeoutOption}, args...)
}

// AptGetShell returns the shell command of a controlled apt-get call. args is
// the rest of the command line; the caller quotes every request value in it.
func AptGetShell(args string) string {
	return strings.Join(AptGetEnv, " ") + " apt-get -o " + AptGetLockTimeoutOption + " " + args
}
