package agentstream

import (
	"os"
	"strings"
	"time"
)

type savedUpgradeRunners struct {
	shell      func(string) (string, error)
	argv       func(string, ...string) (string, error)
	streamArgv func(func(string), string, ...string) (string, error)
	writeFile  func(string, []byte, os.FileMode) error
	hostname   func() (string, error)
	lockProbe  func() (bool, string, error)
	now        func() time.Time
	sleep      func(time.Duration)
}

func saveUpgradeRunners() savedUpgradeRunners {
	return savedUpgradeRunners{upgradeRunShell, upgradeRunArgv, upgradeStreamArgv, upgradeWriteFile, upgradeHostname,
		upgradeLockProbe, upgradeNow, upgradeSleep}
}

func restoreUpgradeRunners(s savedUpgradeRunners) {
	upgradeRunShell, upgradeRunArgv, upgradeStreamArgv, upgradeWriteFile, upgradeHostname =
		s.shell, s.argv, s.streamArgv, s.writeFile, s.hostname
	upgradeLockProbe, upgradeNow, upgradeSleep = s.lockProbe, s.now, s.sleep
}

// installUpgradeRecorder records shell commands as "sh: <command>" and direct
// commands as "argv: <name> <arg> ...", with each argument in brackets.
func installUpgradeRecorder(r *upgradeRecorder) {
	argv := func(name string, args ...string) string {
		parts := []string{"argv:", name}
		for _, a := range args {
			parts = append(parts, "["+a+"]")
		}
		return strings.Join(parts, " ")
	}
	upgradeRunShell = func(c string) (string, error) { return r.record("sh: " + c) }
	upgradeRunArgv = func(name string, args ...string) (string, error) { return r.record(argv(name, args...)) }
	upgradeStreamArgv = func(_ func(string), name string, args ...string) (string, error) {
		return r.record(argv(name, args...))
	}
	upgradeWriteFile = func(path string, data []byte, _ os.FileMode) error {
		r.files[path] = string(data)
		_, err := r.record("write: " + path)
		return err
	}
	upgradeHostname = func() (string, error) { return "node-a", nil }
	// The package locks of the test host are free, whatever the host runs.
	upgradeLockProbe = func() (bool, string, error) { return false, "", nil }
}
