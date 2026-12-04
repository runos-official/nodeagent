package commons

import (
	"os"
	"os/exec"
	"strings"
	"testing"
)

// TestLiveAptMarkPresentCommandHoldsPartlyInstalledPackages runs the real hold
// command of the Kubernetes packages against the real dpkg database, then reads
// the selections back with apt-mark showhold. It is a manual check, not a unit
// test: it runs only when RUNOS_LIVE_DPKG_STATES=1, as root, on a Debian or
// Ubuntu host where the caller has put kubeadm, kubelet and kubectl into the
// dpkg states under test (for example half-configured by a failing postinst,
// or unpacked by dpkg --unpack).
func TestLiveAptMarkPresentCommandHoldsPartlyInstalledPackages(t *testing.T) {
	if os.Getenv("RUNOS_LIVE_DPKG_STATES") != "1" {
		t.Skip("manual check: set RUNOS_LIVE_DPKG_STATES=1 on a prepared host")
	}
	state := func(p string) string {
		out, _ := exec.Command("dpkg-query", "-W", "-f=${db:Status-Status}", p).Output()
		return strings.TrimSpace(string(out))
	}
	for _, p := range KubernetesHeldPackages {
		t.Logf("before: %s %s", p, state(p))
	}
	out, err := exec.Command("/bin/sh", "-c", AptMarkPresentCommand("hold", KubernetesHeldPackages)).CombinedOutput()
	t.Logf("hold command: err=%v\n%s", err, out)
	if err != nil {
		t.Fatalf("the hold command failed: %v", err)
	}
	showhold, err := exec.Command("apt-mark", "showhold").Output()
	if err != nil {
		t.Fatal(err)
	}
	held := strings.Fields(string(showhold))
	t.Logf("apt-mark showhold: %q", held)
	for _, p := range KubernetesHeldPackages {
		s := state(p)
		if s == "" || s == "not-installed" || s == "config-files" {
			continue
		}
		found := false
		for _, h := range held {
			found = found || h == p
		}
		if !found {
			t.Errorf("%s (%s) is not held", p, s)
		}
	}
}
