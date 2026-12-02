// Package installstate holds the two facts that a node keeps about its node
// installs, and that hold across processes (the daemon, the install command
// and the local command).
//
// The first fact is "an install process runs now". The install process holds
// an exclusive flock on LockPath for its whole run. The kernel releases the
// lock when the process ends or dies, and /run is empty after a reboot.
//
// The second fact is "the last install that changed the node did not
// complete". The file IncompletePath exists. An install writes it before its
// first command and removes it when it succeeds, so a failed install, a killed
// install process and a reboot during an install all leave it in place.
//
// While either fact is true, uc/autosecurity refuses to turn automatic
// security updates on.
package installstate
