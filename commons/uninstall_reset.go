package commons

import (
	"errors"
	"os"
	"os/exec"
	"strings"

	"github.com/runos-official/nodeagent/roslog"
)

// kubeadmResetCommand resets Kubernetes, when kubeadm is there. The time limit
// stays: kubeadm can hang on a wedged container runtime or on etcd.
const kubeadmResetCommand = "if command -v kubeadm >/dev/null 2>&1; then timeout -k 10 120 kubeadm reset -f; fi"

// resetCutInCleanup reports whether the time limit ended kubeadm while it cleaned
// this machine. kubeadm prints the marker after the phase that takes the etcd
// member of the machine out of the cluster. What follows is only local: it
// removes the containers one by one, which takes minutes on a node with many
// pods, and deletes folders. The uninstall does both itself. Nothing does the
// etcd member again, so the reset is a failure when it was cut before the marker,
// when kubeadm warned that it could not remove the member, and when a machine with
// a member had no kubeadm configuration to do it. A worker never has one.
func resetCutInCleanup(out string, err error, hadEtcd bool) bool {
	const timeLimitReached = 124 // the exit code of timeout
	var exit *exec.ExitError
	return errors.As(err, &exit) && exit.ExitCode() == timeLimitReached &&
		strings.Contains(out, "[reset] Stopping the kubelet service") &&
		!strings.Contains(out, "Failed to remove etcd member") &&
		!(hadEtcd && strings.Contains(out, "No kubeadm config"))
}

// kubernetesStoppedCommand passes when no kubelet and no process of a pod runs.
// It gives killed processes up to 30 seconds to go. What it cannot read counts as
// running. cgroupRoot is a parameter for the test.
func kubernetesStoppedCommand(cgroupRoot string) string {
	return `timeout -k 5 60 sh -c '
i=0
while [ $i -lt 15 ]; do
  if pids=$(find ` + cgroupRoot + ` -path "*/kubepods*" -name cgroup.procs -exec cat {} + 2>/dev/null) && [ -z "$pids" ]; then
    pgrep -x kubelet >/dev/null
    [ $? -eq 1 ] && exit 0
  fi
  i=$((i+1))
  sleep 2
done
echo "Kubernetes processes still run:" $pids
exit 1'`
}

// hasEtcdMember reports whether this machine runs an etcd member. Call it before
// the reset, which deletes the manifest. What cannot be read counts as a member.
func hasEtcdMember(manifest string) bool {
	_, err := os.Stat(manifest)
	return !errors.Is(err, os.ErrNotExist)
}

// resetFailure returns the name of the failed step for the summary, or "" when
// the reset did its work. stopped runs only for a reset that was cut in its
// cleanup. Call it after the steps that stop the containers.
func resetFailure(out string, err error, hadEtcd bool, stopped func() bool) string {
	switch {
	case err == nil:
		return ""
	case !resetCutInCleanup(out, err, hadEtcd):
		roslog.E("Uninstall critical step failed", err, "step", "kubeadm reset", "output", roslog.Mask(out))
		return "kubeadm reset"
	case !stopped():
		return "kubeadm reset (it reached its time limit, and Kubernetes processes still run)"
	}
	roslog.I("kubeadm reset reached its time limit while it cleaned up the machine; the uninstall removed the rest")
	return ""
}
