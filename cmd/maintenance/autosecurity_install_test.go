package maintenance

import (
	"bytes"
	"context"
	"io/fs"
	"os"
	"strings"
	"testing"

	"github.com/runos-official/nodeagent/uc/autosecurity"
	"github.com/runos-official/nodeagent/uc/installstate"
)

// recordingNode is a real autosecurity.Node over a node on which nothing can
// be read, and which records every call that would change it.
func recordingNode(state installstate.State) (*autosecurity.Node, *[]string) {
	changes := &[]string{}
	return &autosecurity.Node{
		Run: func(_ context.Context, name string, args ...string) (string, error) {
			if name == "systemctl" && len(args) > 0 && args[0] != "show" {
				*changes = append(*changes, "systemctl "+strings.Join(args, " "))
			}
			return "", nil
		},
		ReadFile:  func(string) ([]byte, error) { return nil, fs.ErrNotExist },
		ReadDir:   func(string) ([]os.DirEntry, error) { return nil, fs.ErrNotExist },
		Lstat:     func(string) (fs.FileInfo, error) { return nil, fs.ErrNotExist },
		WriteFile: func(p string, _ []byte) error { *changes = append(*changes, "write "+p); return nil },
		Remove:    func(p string) error { *changes = append(*changes, "remove "+p); return nil },
		MkdirAll:  func(p string) error { *changes = append(*changes, "mkdir "+p); return nil },
		LookPath:  func(f string) (string, error) { return f, nil },
		ProbeGPU:  func() string { return "absent" },
		Lock: func(context.Context) (func(), error) {
			*changes = append(*changes, "lock")
			return func() {}, nil
		},
		InstallState: func() (installstate.State, error) { return state, nil },
	}, changes
}

// runos maintenance auto-security on is refused while the node install is not
// complete. It changes nothing and writes no report trigger file: the daemon
// reports when the install ends.
func TestAutoSecurityOnDuringANodeInstall(t *testing.T) {
	for name, c := range map[string]struct {
		state installstate.State
		words string
	}{
		"an install runs":                   {installstate.State{Running: true}, "Wait for the install to end"},
		"the last install did not complete": {installstate.State{Incomplete: true}, `"sudo runos install"`},
		"no Kubernetes install":             {installstate.State{}, `"sudo runos install k8s"`},
	} {
		t.Run(name, func(t *testing.T) {
			node, changes := recordingNode(c.state)
			marks := 0
			cmd := newAutoSecurityCmd(autoSecurityDeps{
				node:       func() autoSecurityNode { return node },
				markReport: func() { marks++ },
				isRoot:     func() bool { return true },
			})
			var out, errOut bytes.Buffer
			cmd.SetOut(&out)
			cmd.SetErr(&errOut)
			cmd.SetArgs([]string{"on"})
			if err := cmd.Execute(); err == nil {
				t.Error("the command exited 0")
			}
			for _, w := range []string{"Result: failed", "Reason: node_install_incomplete: ", c.words} {
				if !strings.Contains(out.String(), w) {
					t.Errorf("output %q lacks %q", out.String(), w)
				}
			}
			if len(*changes) != 0 {
				t.Errorf("the node changed: %v", *changes)
			}
			if marks != 0 {
				t.Errorf("marks = %d, want no report trigger for a refusal that changed nothing", marks)
			}
		})
	}
}
