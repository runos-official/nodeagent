package agentstream

import (
	"encoding/base64"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/runos-official/nodeagent/commons"
	pb "github.com/runos-official/nodeagent/l2sec"
)

// The Kubernetes upgrade must behave correctly while an unattended run holds
// the package lock (ruling R10, header H8): it waits for at most the ceiling,
// it fails past the ceiling with its own reason, and every failure path ends
// with kubeadm, kubelet and kubectl held (finding 403).

// upgradeLockRefusal is the refusal apt-get printed on the build host while
// another process held the dpkg frontend lock (commons/package_lock_test.go).
const upgradeLockRefusal = "E: Could not get lock /var/lib/dpkg/lock-frontend. It is held by process 4242 (unattended-upgr)\n" +
	"E: Unable to acquire the dpkg frontend lock (/var/lib/dpkg/lock-frontend), is another process using it?"

// installUpgradeFakeClock makes the lock wait run on a clock that moves only
// when the upgrade sleeps. Call it after rec.install, which restores the real
// clock at the end of the test.
func installUpgradeFakeClock(t *testing.T) *time.Time {
	t.Helper()
	now := time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC)
	upgradeNow = func() time.Time { return now }
	upgradeSleep = func(d time.Duration) { now = now.Add(d) }
	return &now
}

// upgradeLogCapture is a ProgressTagger that keeps the upgrade log lines.
func upgradeLogCapture() (*ProgressTagger, *[]upgradeNodeK8sLog) {
	var logs []upgradeNodeK8sLog
	p := &ProgressTagger{send: func(msg *pb.FromNodeAgent) error {
		if msg.Type != UpgradeNodeK8sLogType {
			return nil
		}
		data, _ := base64.StdEncoding.DecodeString(msg.JsonB64)
		var l upgradeNodeK8sLog
		_ = json.Unmarshal(data, &l)
		logs = append(logs, l)
		return nil
	}}
	return p, &logs
}

// refuseShell makes every shell command that contains match fail with the lock
// refusal, for the first times calls (times < 0: always). It records the
// refused command like the recorder does.
func refuseShell(rec *upgradeRecorder, match string, times int) *int {
	record := upgradeRunShell
	refused := 0
	upgradeRunShell = func(c string) (string, error) {
		if strings.Contains(c, match) && (times < 0 || refused < times) {
			refused++
			rec.commands = append(rec.commands, "sh: "+c)
			return upgradeLockRefusal, errFakeApt
		}
		return record(c)
	}
	return &refused
}

// failShell makes every shell command equal to command fail with an ordinary
// apt error.
func failShell(rec *upgradeRecorder, command string) {
	record := upgradeRunShell
	upgradeRunShell = func(c string) (string, error) {
		if c == command {
			rec.commands = append(rec.commands, "sh: "+c)
			return "E: Sub-process /usr/bin/dpkg returned an error code (1)", errFakeApt
		}
		return record(c)
	}
}

func countCommands(commands []string, want string) int {
	n := 0
	for _, c := range commands {
		if c == want {
			n++
		}
	}
	return n
}

// T6, criterion 1: the kubeadm install meets the lock twice, then the lock is
// free and the upgrade completes.
func TestUpgradeNodeK8sWaitsForThePackageLockAndCompletes(t *testing.T) {
	rec := &upgradeRecorder{target: "1.35.9"}
	rec.install(t)
	installUpgradeFakeClock(t)
	kubeadmInstall := commons.AptGetShell("install -y 'kubeadm=1.35.9-*'")
	refused := refuseShell(rec, kubeadmInstall, 2)
	progress, logs := upgradeLogCapture()

	resp, err := handleUpgradeNodeK8s(upgradeInstruction(t, validUpgradeRequest()), progress)
	if err != nil {
		t.Fatal(err)
	}
	got := upgradeResult(t, resp)
	if !got.Success || got.Reason != "" {
		t.Fatalf("result = %+v, want success with no reason", got)
	}
	if *refused != 2 || countCommands(rec.commands, "sh: "+kubeadmInstall) != 3 {
		t.Errorf("kubeadm install ran %d times with %d refusals, want 3 and 2",
			countCommands(rec.commands, "sh: "+kubeadmInstall), *refused)
	}
	waited := false
	for _, l := range *logs {
		waited = waited || strings.HasPrefix(l.Message, "Waiting for the package lock")
	}
	if !waited {
		t.Errorf("no wait line in the upgrade log: %+v", *logs)
	}
}

// T6, criterion 1: past the ceiling the upgrade fails with the lock-timeout
// reason and a message that starts with the reason text.
func TestUpgradeNodeK8sFailsWithTheLockTimeoutReasonPastTheCeiling(t *testing.T) {
	rec := &upgradeRecorder{target: "1.35.9"}
	rec.install(t)
	now := installUpgradeFakeClock(t)
	start := *now
	kubeadmInstall := commons.AptGetShell("install -y 'kubeadm=1.35.9-*'")
	refuseShell(rec, kubeadmInstall, -1)

	resp, _ := handleUpgradeNodeK8s(upgradeInstruction(t, validUpgradeRequest()), &ProgressTagger{})
	got := upgradeResult(t, resp)
	if got.Success {
		t.Fatal("expected the upgrade to fail")
	}
	if got.Reason != "package_lock_timeout" {
		t.Errorf("reason = %q, want package_lock_timeout", got.Reason)
	}
	if !strings.HasPrefix(got.Message, "package lock timeout: ") || !strings.Contains(got.Message, "kubeadm install") ||
		!strings.Contains(got.Message, "/var/lib/dpkg/lock-frontend") {
		t.Errorf("message = %q, want the prefix, the step and the lock path", got.Message)
	}
	if waited := now.Sub(start); waited < commons.PackageLockCeiling {
		t.Errorf("the upgrade gave up after %s, before the ceiling %s", waited, commons.PackageLockCeiling)
	}
	requireAllHeld(t, rec.commands)
}

// Every package command that takes a lock goes through the wait: a refusal on
// its first run is retried, and the upgrade completes.
func TestUpgradeNodeK8sWaitsOnEveryLockingPackageCommand(t *testing.T) {
	for _, command := range []string{
		commons.AptGetShell("update"),
		commons.AptMarkPresentCommand("unhold", commons.UpgradeMovedPackages),
		"apt-mark unhold kubeadm",
		commons.AptGetShell("install -y 'kubeadm=1.35.9-*'"),
		"apt-mark hold kubeadm",
		"apt-mark unhold kubelet kubectl",
		commons.AptGetShell("install -y 'kubelet=1.35.9-*' 'kubectl=1.35.9-*'"),
		"apt-mark hold kubelet kubectl",
		commons.AptGetShell("install -y 'containerd=2.2.2-*'"),
		commons.AptMarkPresentCommand("hold", commons.UpgradeMovedPackages),
	} {
		t.Run(command, func(t *testing.T) {
			rec := &upgradeRecorder{target: "1.35.9"}
			rec.install(t)
			installUpgradeFakeClock(t)
			record := upgradeRunShell
			refused := false
			upgradeRunShell = func(c string) (string, error) {
				if c == command && !refused {
					refused = true
					rec.commands = append(rec.commands, "sh: "+c)
					return upgradeLockRefusal, errFakeApt
				}
				return record(c)
			}
			req := validUpgradeRequest()
			req.TargetContainerdVersion = "2.2.2"
			resp, _ := handleUpgradeNodeK8s(upgradeInstruction(t, req), &ProgressTagger{})
			if got := upgradeResult(t, resp); !got.Success {
				t.Fatalf("result = %+v, want success after the lock came free", got)
			}
			if !refused || countCommands(rec.commands, "sh: "+command) != 2 {
				t.Errorf("command ran %d times, want 2 (one refusal, one success)", countCommands(rec.commands, "sh: "+command))
			}
		})
	}
}

// T7, criterion 2: every apt-get command line of a full upgrade carries the
// lock timeout, the non-interactive front end and the needrestart list mode.
func TestUpgradeNodeK8sAptGetCommandLinesCarryTheLockTimeout(t *testing.T) {
	rec := &upgradeRecorder{target: "1.35.9"}
	rec.install(t)
	req := validUpgradeRequest()
	req.TargetContainerdVersion = "2.2.2"
	resp, _ := handleUpgradeNodeK8s(upgradeInstruction(t, req), &ProgressTagger{})
	if !upgradeResult(t, resp).Success {
		t.Fatalf("upgrade failed: %+v", upgradeResult(t, resp))
	}
	const prefix = "sh: DEBIAN_FRONTEND=noninteractive NEEDRESTART_MODE=l apt-get -o DPkg::Lock::Timeout=600 "
	var aptGet []string
	for _, c := range rec.commands {
		if strings.Contains(c, "apt-get") {
			aptGet = append(aptGet, c)
			if !strings.HasPrefix(c, prefix) {
				t.Errorf("apt-get command without the lock options: %q", c)
			}
		}
	}
	// Rows 1, 5, 8 and 10 of the call list: update, kubeadm, kubelet and
	// kubectl, containerd.
	if len(aptGet) < 4 {
		t.Errorf("recorded %d apt-get commands, want at least 4: %q", len(aptGet), aptGet)
	}
}

// heldState replays the recorded apt-mark commands on a node that starts with
// every RunOS package held, and returns the hold state at the end. A refused
// or failed command is recorded too, so callers make only the commands that
// must not count fail with something other than an apt-mark command.
func heldState(commands []string) map[string]bool {
	state := map[string]bool{}
	for _, p := range append(append([]string{}, commons.KubernetesHeldPackages...), commons.UpgradeMovedPackages...) {
		state[p] = true
	}
	for _, c := range commands {
		c = strings.TrimPrefix(c, "sh: ")
		for _, list := range [][]string{commons.KubernetesHeldPackages, commons.UpgradeMovedPackages} {
			for action, held := range map[string]bool{"hold": true, "unhold": false} {
				if c == commons.AptMarkPresentCommand(action, list) {
					for _, p := range list {
						state[p] = held
					}
				}
			}
		}
		for action, held := range map[string]bool{"apt-mark hold ": true, "apt-mark unhold ": false} {
			if rest, ok := strings.CutPrefix(c, action); ok {
				for _, p := range strings.Fields(rest) {
					state[p] = held
				}
			}
		}
	}
	return state
}

func requireAllHeld(t *testing.T, commands []string) {
	t.Helper()
	for p, held := range heldState(commands) {
		if !held {
			t.Errorf("%s is not held at the end of the upgrade; commands:\n%s", p, strings.Join(commands, "\n"))
		}
	}
}

// T8, criterion 3: every failure path ends with kubeadm, kubelet and kubectl
// held, and the runtime packages held.
func TestUpgradeNodeK8sHoldsTheKubernetesTrioOnEveryFailurePath(t *testing.T) {
	cases := []struct {
		name   string
		worker bool
		fail   func(rec *upgradeRecorder)
	}{
		{"kubeadm install fails", false, func(rec *upgradeRecorder) {
			failShell(rec, commons.AptGetShell("install -y 'kubeadm=1.35.9-*'"))
		}},
		{"kubelet and kubectl install fails", false, func(rec *upgradeRecorder) {
			failShell(rec, commons.AptGetShell("install -y 'kubelet=1.35.9-*' 'kubectl=1.35.9-*'"))
		}},
		{"kubelet and kubectl install meets the lock past the ceiling", false, func(rec *upgradeRecorder) {
			refuseShell(rec, commons.AptGetShell("install -y 'kubelet="), -1)
		}},
		{"kubeadm upgrade node fails", true, func(rec *upgradeRecorder) {
			upgradeStreamArgv = func(_ func(string), name string, args ...string) (string, error) {
				rec.commands = append(rec.commands, "argv: "+name+" "+strings.Join(args, " "))
				return "error execution phase", errFakeApt
			}
		}},
		{"containerd install fails", false, func(rec *upgradeRecorder) {
			failShell(rec, commons.AptGetShell("install -y 'containerd=2.2.2-*'"))
		}},
		{"kubelet restart fails", false, func(rec *upgradeRecorder) {
			failShell(rec, "systemctl daemon-reload && systemctl restart kubelet")
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := &upgradeRecorder{target: "1.35.9"}
			rec.install(t)
			installUpgradeFakeClock(t)
			tc.fail(rec)
			req := validUpgradeRequest()
			req.TargetContainerdVersion = "2.2.2"
			req.IsFirstCp = !tc.worker
			resp, _ := handleUpgradeNodeK8s(upgradeInstruction(t, req), &ProgressTagger{})
			if got := upgradeResult(t, resp); got.Success {
				t.Fatalf("expected the upgrade to fail: %+v", got)
			}
			requireAllHeld(t, rec.commands)
		})
	}
}

// The kubeadm install failure leaves the trio released by the unhold of row 4:
// the deferred hold puts the hold back. This pins the exact command, so the
// list comes from the one package table.
func TestUpgradeNodeK8sDeferredTrioHoldUsesThePackageTable(t *testing.T) {
	rec := &upgradeRecorder{target: "1.35.9"}
	rec.install(t)
	failShell(rec, commons.AptGetShell("install -y 'kubeadm=1.35.9-*'"))
	resp, _ := handleUpgradeNodeK8s(upgradeInstruction(t, validUpgradeRequest()), &ProgressTagger{})
	if upgradeResult(t, resp).Success {
		t.Fatal("expected the upgrade to fail")
	}
	trioHold := "sh: " + commons.AptMarkPresentCommand("hold", commons.KubernetesHeldPackages)
	if countCommands(rec.commands, trioHold) != 1 {
		t.Fatalf("want one deferred trio hold, commands:\n%s", strings.Join(rec.commands, "\n"))
	}
}

// T9: when the deferred trio hold itself fails, the failure message says so.
func TestUpgradeNodeK8sSaysWhenTheTrioMayBeUnheld(t *testing.T) {
	rec := &upgradeRecorder{target: "1.35.9"}
	rec.install(t)
	failShell(rec, commons.AptGetShell("install -y 'kubelet=1.35.9-*' 'kubectl=1.35.9-*'"))
	failShell(rec, commons.AptMarkPresentCommand("hold", commons.KubernetesHeldPackages))
	progress, logs := upgradeLogCapture()
	resp, _ := handleUpgradeNodeK8s(upgradeInstruction(t, validUpgradeRequest()), progress)
	got := upgradeResult(t, resp)
	if got.Success {
		t.Fatal("expected the upgrade to fail")
	}
	if !strings.HasPrefix(got.Message, "kubelet/kubectl install failed") ||
		!strings.Contains(got.Message, "kubeadm, kubelet and kubectl may be unheld") {
		t.Errorf("message = %q, want the install failure and the unheld warning", got.Message)
	}
	severe := false
	for _, l := range *logs {
		severe = severe || (l.Severity == 3 && strings.Contains(l.Message, "kubeadm kubelet kubectl"))
	}
	if !severe {
		t.Errorf("no severity 3 log line for the failed trio hold: %+v", *logs)
	}
}

// A successful upgrade sends no reason, so an older consumer sees the reply it
// knows.
func TestUpgradeNodeK8sSuccessHasNoReasonField(t *testing.T) {
	rec := &upgradeRecorder{target: "1.35.9"}
	rec.install(t)
	resp, _ := handleUpgradeNodeK8s(upgradeInstruction(t, validUpgradeRequest()), &ProgressTagger{})
	data, _ := base64.StdEncoding.DecodeString(resp.JsonB64)
	if strings.Contains(string(data), `"reason"`) {
		t.Errorf("success reply carries a reason: %s", data)
	}
}

// fakeDpkgShell runs apt-mark commands in a real /bin/sh with a fake dpkg-query
// that prints the status in states, and a fake apt-mark that keeps the hold
// selections in a file. The node starts with every RunOS package held. apt-mark
// hold reports success without holding a name in lieFor. It
// returns the runner and the selections file.
func fakeDpkgShell(t *testing.T, states map[string]string, lieFor ...string) (func(string) (string, error), string) {
	t.Helper()
	dir := t.TempDir()
	heldFile := filepath.Join(dir, "held")
	held := append(append([]string{}, commons.UpgradeMovedPackages...), commons.KubernetesHeldPackages...)
	if err := os.WriteFile(heldFile, []byte(strings.Join(held, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	dpkg := "#!/bin/sh\nfor a in \"$@\"; do last=$a; done\ncase \"$last\" in\n"
	for name, state := range states {
		dpkg += "  " + name + ") printf '%s' " + state + "; exit 0;;\n"
	}
	dpkg += "esac\nexit 1\n"
	aptMark := "#!/bin/sh\n" +
		"if [ \"$1\" = showhold ]; then cat " + heldFile + "; exit 0; fi\n" +
		"for p in \"$@\"; do [ \"$p\" = \"$1\" ] && continue\n" +
		"  if [ \"$1\" = hold ]; then case \" " + strings.Join(lieFor, " ") + " \" in *\" $p \"*) continue;; esac; fi\n" +
		"  grep -vx \"$p\" " + heldFile + " > " + heldFile + ".new; mv " + heldFile + ".new " + heldFile + "\n" +
		"  if [ \"$1\" = hold ]; then echo \"$p\" >> " + heldFile + "; fi\n" +
		"done\nexit 0\n"
	for name, body := range map[string]string{"dpkg-query": dpkg, "apt-mark": aptMark} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return func(command string) (string, error) {
		cmd := exec.Command("/bin/sh", "-c", command)
		cmd.Env = append(os.Environ(), "PATH="+dir+":"+os.Getenv("PATH"))
		out, err := cmd.CombinedOutput()
		return string(out), err
	}, heldFile
}

// routeAptMarkToShell sends every apt-mark command of the upgrade to shell and
// makes the commands that equal failCommand fail. Everything else goes to the
// recorder.
func routeAptMarkToShell(rec *upgradeRecorder, shell func(string) (string, error), failCommand string) {
	record := upgradeRunShell
	upgradeRunShell = func(c string) (string, error) {
		switch {
		case c == failCommand:
			rec.commands = append(rec.commands, "sh: "+c)
			return "dpkg: error processing package kubeadm (--configure)", errFakeApt
		case strings.Contains(c, "apt-mark"):
			rec.commands = append(rec.commands, "sh: "+c)
			return shell(c)
		}
		return record(c)
	}
}

func heldSelections(t *testing.T, heldFile string) []string {
	t.Helper()
	b, err := os.ReadFile(heldFile)
	if err != nil {
		t.Fatal(err)
	}
	return strings.Fields(string(b))
}

// Finding 2128: a failed install leaves the package partly installed. The
// deferred hold must still hold kubeadm, kubelet and kubectl; the final
// selections are read, not the recorded commands.
func TestUpgradeNodeK8sHoldsAPartlyInstalledTrioAfterAFailedInstall(t *testing.T) {
	for _, tc := range []struct {
		name   string
		states map[string]string
		fail   string
	}{
		{"kubeadm half-configured after its install fails",
			map[string]string{"kubeadm": "half-configured", "kubelet": "installed", "kubectl": "installed"},
			commons.AptGetShell("install -y 'kubeadm=1.35.9-*'")},
		{"kubelet unpacked and kubectl half-installed after their install fails",
			map[string]string{"kubeadm": "installed", "kubelet": "unpacked", "kubectl": "half-installed"},
			commons.AptGetShell("install -y 'kubelet=1.35.9-*' 'kubectl=1.35.9-*'")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := &upgradeRecorder{target: "1.35.9"}
			rec.install(t)
			states := map[string]string{"containerd": "installed", "cri-tools": "installed", "kubernetes-cni": "installed"}
			for k, v := range tc.states {
				states[k] = v
			}
			shell, heldFile := fakeDpkgShell(t, states)
			routeAptMarkToShell(rec, shell, tc.fail)
			resp, _ := handleUpgradeNodeK8s(upgradeInstruction(t, validUpgradeRequest()), &ProgressTagger{})
			got := upgradeResult(t, resp)
			if got.Success {
				t.Fatal("expected the upgrade to fail")
			}
			held := heldSelections(t, heldFile)
			for _, p := range append(append([]string{}, commons.KubernetesHeldPackages...), commons.UpgradeMovedPackages...) {
				if !slices.Contains(held, p) {
					t.Errorf("%s (%s) is not held after the failed upgrade; held = %q", p, states[p], held)
				}
			}
			if strings.Contains(got.Message, "may be unheld") {
				t.Errorf("message = %q, want no unheld warning when the holds came back", got.Message)
			}
		})
	}
}

// When apt-mark reports success but the hold does not read back, the reply
// says the trio may be unheld.
func TestUpgradeNodeK8sSaysMayBeUnheldWhenTheHoldDoesNotReadBack(t *testing.T) {
	rec := &upgradeRecorder{target: "1.35.9"}
	rec.install(t)
	states := map[string]string{"kubeadm": "half-configured", "kubelet": "installed", "kubectl": "installed",
		"containerd": "installed", "cri-tools": "installed", "kubernetes-cni": "installed"}
	shell, _ := fakeDpkgShell(t, states, "kubeadm")
	routeAptMarkToShell(rec, shell, commons.AptGetShell("install -y 'kubeadm=1.35.9-*'"))
	resp, _ := handleUpgradeNodeK8s(upgradeInstruction(t, validUpgradeRequest()), &ProgressTagger{})
	got := upgradeResult(t, resp)
	if got.Success {
		t.Fatal("expected the upgrade to fail")
	}
	if !strings.Contains(got.Message, "kubeadm, kubelet and kubectl may be unheld") ||
		!strings.Contains(got.Message, "kubeadm is not held after apt-mark hold") {
		t.Errorf("message = %q, want the unheld warning that names kubeadm", got.Message)
	}
}
