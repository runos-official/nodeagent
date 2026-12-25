package commons

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// fakeProgram puts a shell script called name first in the PATH of the test.
func fakeProgram(t *testing.T, name, script string) {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+script+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
}

const (
	etcdLine     = "echo '[reset] Deleted contents of the etcd data directory: /var/lib/etcd'"
	noConfigLine = "echo 'W1225 04:00:00.000000    4242 removeetcdmember.go:140] [reset] No kubeadm config, using etcd pod spec to get data directory' >&2"
	kubeletLine  = "echo '[reset] Stopping the kubelet service'"
)

// Measured on a node with many pods: kubeadm reset removes them one by one and
// did not end within its 120 seconds. The later steps removed the rest, and the
// uninstall still said that it was partial.
func TestResetCutInCleanup(t *testing.T) {
	for _, tc := range []struct {
		name, timeout, kubeadm string
		want                   bool
	}{
		{"cut while it cleans the machine", `shift 3; "$@"; exit 124`, etcdLine + "; " + kubeletLine, true},
		{"cut before that, the etcd member can remain", `shift 3; "$@"; exit 124`, "echo '[preflight] Running pre-flight checks'", false},
		{"cut after the etcd member and before the kubelet", `shift 3; "$@"; exit 124`, etcdLine, false},
		{"cut in the cleanup, but the etcd member stayed in the cluster", `shift 3; "$@"; exit 124`,
			"echo 'W1225 04:00:00.000000    4242 removeetcdmember.go:106] [reset] Failed to remove etcd member: timeout, please manually remove this etcd member using etcdctl' >&2; " + kubeletLine, false},
		{"cut in the cleanup, without the configuration that the removal of the etcd member needs", `shift 3; "$@"; exit 124`,
			noConfigLine + "; " + etcdLine + "; " + kubeletLine, false},
		{"another failure", `shift 3; exec "$@"`, kubeletLine + "; exit 1", false},
		{"killed", `shift 3; "$@"; exit 137`, kubeletLine, false},
		{"passed", `shift 3; exec "$@"`, kubeletLine, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fakeProgram(t, "timeout", tc.timeout)
			fakeProgram(t, "kubeadm", tc.kubeadm)
			out, err := exec.Command("/bin/sh", "-c", kubeadmResetCommand).CombinedOutput()
			if got := resetCutInCleanup(string(out), err, true); got != tc.want {
				t.Errorf("resetCutInCleanup = %v, want %v (err %v)\n%s", got, tc.want, err, out)
			}
		})
	}
}

// kubeadm has no configuration on a worker, says so on each reset there, and also
// prints that it deleted the etcd data. Only a machine with an etcd member can
// leave one behind.
func TestResetCutInCleanupOnAWorker(t *testing.T) {
	fakeProgram(t, "timeout", `shift 3; "$@"; exit 124`)
	fakeProgram(t, "kubeadm", noConfigLine+"; "+etcdLine+"; "+kubeletLine)
	out, err := exec.Command("/bin/sh", "-c", kubeadmResetCommand).CombinedOutput()
	dir := t.TempDir()
	manifest := filepath.Join(dir, "etcd.yaml")
	if !resetCutInCleanup(string(out), err, hasEtcdMember(manifest)) {
		t.Errorf("a worker whose cleanup was cut counts as failed\n%s", out)
	}
	if err := os.WriteFile(manifest, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if resetCutInCleanup(string(out), err, hasEtcdMember(manifest)) {
		t.Error("a machine with an etcd member and no kubeadm configuration counts as clean")
	}
	if !hasEtcdMember(filepath.Join(manifest, "unreadable")) {
		t.Error("a path that cannot be read counts as no etcd member")
	}
}

// The reset must not run for ever.
func TestKubeadmResetKeepsItsTimeLimit(t *testing.T) {
	if !strings.Contains(kubeadmResetCommand, "timeout -k 10 120 kubeadm reset -f") {
		t.Errorf("the reset has no time limit: %s", kubeadmResetCommand)
	}
}

func TestKubernetesStoppedCommand(t *testing.T) {
	const pod = "kubepods.slice/kubepods-burstable.slice/pod1.slice"
	for _, tc := range []struct {
		name, pgrep string
		groups      map[string]string
		noRoot      bool
		want        bool
	}{
		{name: "nothing runs", pgrep: "exit 1", groups: map[string]string{"system.slice/ssh.service": "71\n", pod: ""}, want: true},
		{name: "no pod group is left", pgrep: "exit 1", groups: map[string]string{"system.slice/ssh.service": "71\n"}, want: true},
		{name: "a process of a pod", pgrep: "exit 1", groups: map[string]string{pod + "/cri-1.scope": "4242\n"}},
		{name: "a process of a pod, cgroup v1", pgrep: "exit 1", groups: map[string]string{"pids/kubepods/burstable/pod1/c1": "4242\n"}},
		{name: "the kubelet", pgrep: "echo 9", groups: map[string]string{"system.slice/ssh.service": "71\n"}},
		{name: "pgrep fails", pgrep: "exit 3", groups: map[string]string{"system.slice/ssh.service": "71\n"}},
		{name: "the groups cannot be read", pgrep: "exit 1", noRoot: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := filepath.Join(t.TempDir(), "cgroup")
			for group, pids := range tc.groups {
				if err := os.MkdirAll(filepath.Join(root, group), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(root, group, "cgroup.procs"), []byte(pids), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			fakeProgram(t, "pgrep", tc.pgrep)
			fakeProgram(t, "timeout", `shift 3; exec "$@"`)
			fakeProgram(t, "sleep", "exit 0")
			out, err := exec.Command("/bin/sh", "-c", kubernetesStoppedCommand(root)).CombinedOutput()
			if (err == nil) != tc.want {
				t.Errorf("stopped = %v, want %v\n%s", err == nil, tc.want, out)
			}
		})
	}
}

// A process that was killed needs a moment to go.
func TestKubernetesStoppedCommandWaitsForAKilledProcess(t *testing.T) {
	root := t.TempDir()
	group := filepath.Join(root, "kubepods.slice")
	if err := os.Mkdir(group, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(group, "cgroup.procs"), []byte("4242\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	fakeProgram(t, "pgrep", "exit 1")
	fakeProgram(t, "timeout", `shift 3; exec "$@"`)
	fakeProgram(t, "sleep", fmt.Sprintf("rm -rf '%s'", group))
	if out, err := exec.Command("/bin/sh", "-c", kubernetesStoppedCommand(root)).CombinedOutput(); err != nil {
		t.Errorf("the process ended during the wait, and the check failed: %v\n%s", err, out)
	}
}

// The verdict of the uninstall: only a reset that was cut in its cleanup, on a
// machine where nothing of Kubernetes runs any more, is no failure.
func TestResetFailure(t *testing.T) {
	stopped, running := func() bool { return true }, func() bool { return false }
	timeLimit, other := exec.Command("/bin/sh", "-c", "exit 124").Run(), exec.Command("/bin/sh", "-c", "exit 1").Run()
	cleaning, early := "[reset] Stopping the kubelet service\n", "[preflight] Running pre-flight checks\n"
	for _, tc := range []struct {
		name    string
		out     string
		err     error
		stopped func() bool
		failed  bool
	}{
		{"passed", cleaning, nil, running, false},
		{"cut, and all is gone", cleaning, timeLimit, stopped, false},
		{"cut, and something still runs", cleaning, timeLimit, running, true},
		{"cut too early", early, timeLimit, stopped, true},
		{"another failure", cleaning, other, stopped, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := resetFailure(tc.out, tc.err, true, tc.stopped); (got != "") != tc.failed {
				t.Errorf("resetFailure = %q, want a failure: %v", got, tc.failed)
			}
		})
	}
}

// Uninstall changes the machine, so no test can run it. This reads its order: the
// verdict on the reset comes after the steps that stop the containers.
func TestUninstallJudgesTheResetAfterTheContainersStopped(t *testing.T) {
	src, err := os.ReadFile("uninstall.go")
	if err != nil {
		t.Fatal(err)
	}
	_, body, found := strings.Cut(string(src), "\nfunc Uninstall(full bool) error {")
	if !found {
		t.Fatal("func Uninstall is not in uninstall.go")
	}
	last := -1
	for _, step := range []string{"hasEtcdMember(", "ExecuteCommandGetResponse2(kubeadmResetCommand)", "rmp -fa", "[c]ontainerd-shim", "systemctl stop containerd", "resetFailure(resetOut, resetErr, hadEtcd,", "wipe /etc/kubernetes"} {
		at := strings.Index(body, step)
		if at <= last {
			t.Errorf("%q is missing or too early in Uninstall", step)
		}
		last = at
	}
}
