package commons

import (
	"os"
	"os/exec"
	"strings"
	"time"
)

// etcdctlAPIEnv selects the etcd v3 API. etcdctl before 3.4 uses API v2
// unless this is set: the etcd-client package of Ubuntu 22.04 is 3.3.25, and
// without it that etcdctl answers every v3 call with "Incorrect Usage"
// (measured against etcd 3.6.15, objective finding 433). From 3.4 on v3 is the
// default, so the setting changes nothing there.
const etcdctlAPIEnv = "ETCDCTL_API=3"

// EtcdctlEnv is the environment of every host etcdctl call: the agent's own
// environment without any ETCDCTL_API, plus ETCDCTL_API=3.
func EtcdctlEnv() []string {
	parent := os.Environ()
	env := make([]string, 0, len(parent)+1)
	for _, kv := range parent {
		if strings.HasPrefix(kv, "ETCDCTL_API=") {
			continue
		}
		env = append(env, kv)
	}
	return append(env, etcdctlAPIEnv)
}

// EtcdctlCommand returns the host etcdctl command with args and EtcdctlEnv.
// Every host etcdctl call of the agent starts here or in
// ExecuteEtcdctlTimeout.
func EtcdctlCommand(args ...string) *exec.Cmd {
	cmd := exec.Command("etcdctl", args...)
	cmd.Env = EtcdctlEnv()
	return cmd
}

// ExecuteEtcdctlTimeout runs the host etcdctl with args and EtcdctlEnv, kills
// it when timeout passes, and returns the combined output. The error of a
// killed command names the bound.
func ExecuteEtcdctlTimeout(timeout time.Duration, args ...string) (string, error) {
	return executeArgvTimeout(timeout, EtcdctlEnv(), "etcdctl", args...)
}
