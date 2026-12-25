package autosecurity

import (
	"context"
	"errors"
	"fmt"
	"testing"
)

// FCR 3064: one failed unmask does not leave a running install masked.
func TestAFailedUnmaskOfARunningInstallIsTriedAgain(t *testing.T) {
	cases := []struct {
		name    string
		node    func(t *testing.T) *fakeNode
		mask    int // the mask during which the install starts
		enabled bool
	}{
		{"on", func(t *testing.T) *fakeNode { return newManagedNode(t, false, false) }, 1, true},
		{"off", func(t *testing.T) *fakeNode { return newManagedNode(t, false, false) }, 1, false},
		{"rollback", func(t *testing.T) *fakeNode {
			f := newMaskedNode(t)
			f.fail["apt-config dump Unattended-Upgrade"] = errors.New("exit status 100")
			return f
		}, 2, true},
	}
	for _, tc := range cases {
		for _, readFails := range []bool{false, true} {
			what := fmt.Sprintf("%s, activity read fails: %t", tc.name, readFails)
			t.Run(what, func(t *testing.T) {
				f := tc.node(t)
				f.afterNth(maskCall, tc.mask, func() {
					f.units["apt-daily-upgrade.service"].active = "active"
					if readFails {
						f.fail[activeStateQuery] = errors.New("Failed to connect to bus")
					}
				})
				n := f.node()
				run, refused := n.Run, false
				n.Run = func(ctx context.Context, name string, args ...string) (string, error) {
					if name == "systemctl" && args[0] == "unmask" && !refused {
						refused = true
						return "Connection timed out", errors.New("exit status 1")
					}
					return run(ctx, name, args...)
				}
				r := n.Apply(context.Background(), Request{Enabled: tc.enabled})
				if r.Result != ResultFailed || !refused {
					t.Fatalf("result = %+v, unmask refused = %t", r, refused)
				}
				runningNotMasked(t, f, what)
				if tc.name != "rollback" {
					noFileChange(t, f, what)
				}
			})
		}
	}
}
