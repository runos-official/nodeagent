package patchfacts

import "github.com/runos-official/nodeagent/commons"

// packageLockHeld reports whether another package manager holds any of the apt
// or dpkg locks, and names the first lock it finds held. The probe is the one
// the controlled package commands wait on (commons.PackageLockHeld): it asks
// fcntl with F_GETLK, so it sees apt's own locks and acquires nothing.
func packageLockHeld() (bool, string, error) {
	return commons.PackageLockHeld()
}

// fcntlLockHeld asks fcntl whether a write lock on the whole of path would
// conflict with a lock another process already holds.
func fcntlLockHeld(path string) (bool, error) {
	return commons.FcntlLockHeld(path)
}
