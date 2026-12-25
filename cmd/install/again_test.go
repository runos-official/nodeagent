package install

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strings"
	"testing"

	"github.com/runos-official/nodeagent/k8s"
	"github.com/runos-official/nodeagent/roslog"
	"github.com/runos-official/nodeagent/uc/installstate"
	"github.com/runos-official/nodeagent/uc/patchfacts"
	"github.com/spf13/cobra"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// A second install on a node of a running cluster would run `kubeadm reset` and
// remove the etcd data. The agent refuses it before it asks Nodeward, and it
// accepts the refusal of Nodeward.

// installsKubernetes are the commands that a node of a cluster refuses.
var installsKubernetes = []*cobra.Command{RootCmd, k8sCmd}

// kubernetesFiles makes the Kubernetes files of the node exist or not.
func kubernetesFiles(present bool) {
	k8s.StatPath = func(path string) (os.FileInfo, error) {
		if present {
			return nil, nil
		}
		return nil, &fs.PathError{Op: "stat", Path: path, Err: fs.ErrNotExist}
	}
}

// refusedByNodeward is the answer of Nodeward for a node that was ready once,
// as uc/install returns it.
func refusedByNodeward() error {
	return fmt.Errorf("Nodeward refused the install commands for this node: %w",
		status.Error(codes.FailedPrecondition, "NODE_ALREADY_INSTALLED: the reason of Nodeward"))
}

func TestANodeOfAClusterIsNotInstalledAgain(t *testing.T) {
	for _, cmd := range installsKubernetes {
		t.Run(cmd.CommandPath(), func(t *testing.T) {
			s := newStubInstall(t)
			kubernetesFiles(true)
			err := s.run(cmd)
			if err == nil {
				t.Fatal("the install exited 0")
			}
			if len(s.events) != 0 {
				t.Errorf("the install ran steps: %v", s.events)
			}
			for _, w := range []string{"already part of a cluster", "erase", "sudo runos install wireguard", "delete the node in RunOS first", "new join command", "sudo runos uninstall"} {
				if !strings.Contains(err.Error(), w) {
					t.Errorf("error %q does not say %q", err, w)
				}
			}
			if !roslog.IsAlreadyReported(err) {
				t.Error("the refusal was not shown to the operator")
			}
			// The mark of an incomplete install would refuse automatic security updates.
			s.wantState(installstate.State{})
		})
	}
}

// The VPN repair stays possible on a node of a cluster.
func TestInstallWireguardRunsOnANodeOfACluster(t *testing.T) {
	s := newStubInstall(t)
	kubernetesFiles(true)
	if err := s.run(wireguardCmd); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(s.events, " "); got != "record vpn sync mark" {
		t.Errorf("events = %q", got)
	}
}

// An install that failed after the join leaves both the files and the mark. It
// can be repeated: Nodeward knows whether the node was ready.
func TestAFailedInstallWithKubernetesFilesCanBeRepeated(t *testing.T) {
	for _, cmd := range installsKubernetes {
		s := newStubInstall(t)
		s.earlierFailure()
		kubernetesFiles(true)
		if err := s.run(cmd); err != nil {
			t.Fatalf("%s: %v", cmd.CommandPath(), err)
		}
		s.wantState(installstate.State{})
	}
}

// When the agent cannot read whether an install is incomplete, it changes nothing.
func TestAnUnreadableMarkRefusesTheInstallOfANodeOfACluster(t *testing.T) {
	for _, cmd := range installsKubernetes {
		s := newStubInstall(t)
		kubernetesFiles(true)
		if err := os.MkdirAll(s.store.IncompletePath, 0o755); err != nil { // a folder, not a file
			t.Fatal(err)
		}
		// The facts cannot be read here, so the events must not read them.
		ran := 0
		recordBeforeInstall = func(string) (patchfacts.BeforeInstallOutcome, error) {
			return patchfacts.BeforeInstallRecorded, nil
		}
		installVpn = func(func() error) error { ran++; return nil }
		installK8s = installVpn
		forceVpnSync = func() error { return nil }
		markPatchFacts, recordCompletion = func() {}, func() error { return nil }
		if err := s.run(cmd); err == nil || ran != 0 {
			t.Errorf("%s: err = %v, %d steps ran; want a refusal before the first step", cmd.CommandPath(), err, ran)
		}
	}
}

// Nodeward refuses a node that was ready once. The node keeps running, so the
// mark of the incomplete install ends, unless the node has no Kubernetes.
func TestTheRefusalOfNodewardEndsTheMarkOnARunningNode(t *testing.T) {
	for _, cmd := range installsKubernetes {
		for _, present := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s, Kubernetes files %v", cmd.CommandPath(), present), func(t *testing.T) {
				s := newStubInstall(t)
				s.earlierFailure()
				kubernetesFiles(present)
				s.fetchFails["k8s"] = refusedByNodeward()
				err := s.run(cmd)
				if err == nil {
					t.Fatal("the install exited 0")
				}
				if !strings.Contains(err.Error(), "the reason of Nodeward") || !roslog.IsAlreadyReported(err) {
					t.Errorf("err = %v, want the reason of Nodeward, shown once", err)
				}
				s.wantState(installstate.State{Incomplete: !present})
			})
		}
	}
}

// Every other failure keeps the mark.
func TestAnotherRefusalKeepsTheMark(t *testing.T) {
	for _, refusal := range []error{
		errors.New("boom"),
		status.Error(codes.FailedPrecondition, "something else"),
		status.Error(codes.Internal, "NODE_ALREADY_INSTALLED: not this code"),
	} {
		s := newStubInstall(t)
		s.earlierFailure()
		kubernetesFiles(true)
		s.fetchFails["k8s"] = refusal
		if err := s.run(RootCmd); err == nil {
			t.Fatal("the install exited 0")
		}
		s.wantState(installstate.State{Incomplete: true})
	}
}

// An install that cannot remove its mark succeeded, so nobody has to run it again.
func TestAnInstallThatCannotEndItsMarkIsNotRepeated(t *testing.T) {
	s := newStubInstall(t)
	s.during["k8s"] = func() {
		// A folder with content cannot be removed as a file.
		if err := os.Remove(s.store.IncompletePath); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(s.store.IncompletePath+"/x", 0o755); err != nil {
			t.Fatal(err)
		}
	}
	markPatchFacts = func() {}
	err := s.run(RootCmd)
	if err == nil {
		t.Fatal("the install exited 0")
	}
	if !strings.Contains(err.Error(), "do not run it again") {
		t.Errorf("error %q does not say that the install succeeded", err)
	}
}
