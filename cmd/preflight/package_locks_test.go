package preflight

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/runos-official/nodeagent/commons"
)

// packageManagerHost gives the check a pgrep with the given script and lock files in a temporary folder.
// It returns the lock files and the waits that the check asks for; no wait takes time.
func packageManagerHost(t *testing.T, pgrep string) (locks []string, waits *[]time.Duration) {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "pgrep"), []byte("#!/bin/sh\n"+pgrep+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	locks = []string{filepath.Join(dir, "absent"), filepath.Join(dir, "free"), filepath.Join(dir, "held")}
	for _, path := range locks[1:] {
		if err := os.WriteFile(path, nil, 0o640); err != nil {
			t.Fatal(err)
		}
	}
	waits = &[]time.Duration{}
	oldFiles, oldSleep := packageLockFiles, packageLockSleep
	packageLockFiles = locks
	packageLockSleep = func(d time.Duration) { *waits = append(*waits, d) }
	t.Cleanup(func() { packageLockFiles, packageLockSleep = oldFiles, oldSleep })
	return locks, waits
}

const noProcess = "exit 1"

// holdLock lets another process take the lock of path as apt and dpkg do, until release runs.
func holdLock(t *testing.T, path string) (release func()) {
	t.Helper()
	child := exec.Command(os.Args[0], "-test.run=^TestHelperHoldsALockForThePreflight$")
	child.Env = append(os.Environ(), "PREFLIGHT_LOCK_PATH="+path)
	stdin, err := child.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := child.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	done := false
	release = func() {
		if !done {
			done = true
			_ = stdin.Close()
			_ = child.Wait()
		}
	}
	t.Cleanup(release)
	if line, err := bufio.NewReader(stdout).ReadString('\n'); err != nil || line != "locked\n" {
		t.Fatalf("the child did not take the lock: %q, %v", line, err)
	}
	return release
}

// TestHelperHoldsALockForThePreflight is not a test. It is the child process of holdLock.
func TestHelperHoldsALockForThePreflight(t *testing.T) {
	path := os.Getenv("PREFLIGHT_LOCK_PATH")
	if path == "" {
		return
	}
	f, err := os.OpenFile(path, os.O_RDWR, 0o640)
	if err != nil {
		t.Fatal(err)
	}
	lk := syscall.Flock_t{Type: syscall.F_WRLCK}
	if err := syscall.FcntlFlock(f.Fd(), syscall.F_SETLK, &lk); err != nil {
		t.Fatal(err)
	}
	fmt.Print("locked\n")
	_, _ = io.Copy(io.Discard, os.Stdin)
}

// stdoutOf returns what fn prints on the terminal.
func stdoutOf(t *testing.T, fn func()) string {
	t.Helper()
	file, err := os.Create(filepath.Join(t.TempDir(), "stdout"))
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	old := os.Stdout
	os.Stdout = file
	defer func() { os.Stdout = old }()
	fn()
	shown, err := os.ReadFile(file.Name())
	if err != nil {
		t.Fatal(err)
	}
	return string(shown)
}

func TestPackageLocksPassOnAQuietNode(t *testing.T) {
	_, waits := packageManagerHost(t, noProcess)
	if err := checkPackageManagerLocks(); err != nil {
		t.Fatal(err)
	}
	if len(*waits) != 0 {
		t.Errorf("a quiet node waited %d times", len(*waits))
	}
}

// apt and dpkg take fcntl record locks, which a flock probe does not see.
func TestPackageLocksSeeTheLockOfApt(t *testing.T) {
	locks, waits := packageManagerHost(t, noProcess)
	holdLock(t, locks[2])
	var err error
	shown := stdoutOf(t, func() { err = checkPackageManagerLocks() })
	if err == nil {
		t.Fatal("the check passed while another process holds a package lock")
	}
	for _, want := range []string{locks[2], "make a new join command"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the refusal lacks %q:\n%s", want, err)
		}
	}
	if n := strings.Count(shown, "Waiting for a package operation to end"); n != int(commons.PackageLockCeiling/commons.PackageLockProgressInterval) {
		t.Errorf("the terminal shows the wait %d times:\n%s", n, shown)
	}
	var waited time.Duration
	for _, d := range *waits {
		waited += d
	}
	if waited != commons.PackageLockCeiling {
		t.Errorf("the check waited %s, want %s", waited, commons.PackageLockCeiling)
	}
}

// A new machine often updates itself just after its first start. The install goes on when that ends.
func TestPackageLocksWaitForTheEndOfAnUpdate(t *testing.T) {
	locks, waits := packageManagerHost(t, noProcess)
	release := holdLock(t, locks[2])
	packageLockSleep = func(d time.Duration) {
		if *waits = append(*waits, d); len(*waits) == 3 {
			release()
		}
	}
	if err := checkPackageManagerLocks(); err != nil {
		t.Fatalf("the update ended, but the check refused: %v", err)
	}
	if len(*waits) != 3 {
		t.Errorf("waited %d times, want 3", len(*waits))
	}
}

func TestPackageLocksNameARunningPackageManager(t *testing.T) {
	packageManagerHost(t, `[ "$2" = dpkg ] && echo 4242 || exit 1`)
	err := checkPackageManagerLocks()
	if err == nil || !strings.Contains(err.Error(), "dpkg(4242)") {
		t.Fatalf("want a refusal that names dpkg(4242), got %v", err)
	}
}

// Only exit 1 of pgrep means that no process matches.
func TestPackageLocksRefuseWhenPgrepFails(t *testing.T) {
	_, waits := packageManagerHost(t, "echo 'cannot read /proc' >&2; exit 3")
	err := checkPackageManagerLocks()
	if err == nil {
		t.Fatal("a failed pgrep passed as no process")
	}
	for _, want := range []string{"pgrep", "exit status 3", "cannot read /proc"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the refusal lacks %q:\n%s", want, err)
		}
	}
	if len(*waits) != 0 {
		t.Error("the check waited although waiting cannot help")
	}
}

func TestPackageLocksLookForUnattendedUpgrades(t *testing.T) {
	want := append([]string{"/var/run/unattended-upgrades.lock"}, commons.PackageLockPaths...)
	have := strings.Join(packageLockFiles, "\n") + "\n"
	for _, path := range want {
		if !strings.Contains(have, path+"\n") {
			t.Errorf("the check does not look at %s", path)
		}
	}
}

// The check can wait for minutes, so it comes after every other check that needs no network. Only
// the reboot check comes later, because the update that ended can be what needs the reboot.
func TestPackageLocksAndThenRebootAreTheLastLocalChecks(t *testing.T) {
	var local []string
	for _, c := range preflightChecks() {
		if !c.fatal && !c.net {
			local = append(local, c.name)
		}
	}
	want := []string{"package-locks", "reboot-required"}
	if got := local[len(local)-2:]; !slices.Equal(got, want) {
		t.Errorf("the last local checks are %q, want %q", got, want)
	}
}
