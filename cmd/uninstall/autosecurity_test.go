package uninstall

import (
	"errors"
	"slices"
	"testing"

	"github.com/runos-official/nodeagent/uc/autosecurity"
)

// T16. runos uninstall runs the automatic security "off" first, then the
// node uninstall. The off path masks the units and removes only the RunOS
// files that carry an ownership line (uc/autosecurity tests). A failed off
// does not stop the uninstall.
func TestUninstallRemovesThePolicyFirst(t *testing.T) {
	for _, reply := range []autosecurity.Reply{
		{Result: autosecurity.ResultApplied, AutomaticUpdateUnitState: "masked"},
		{Result: autosecurity.ResultFailed, Reason: "mask_failed: x"},
		{Result: autosecurity.ResultRefused},
	} {
		var calls []string
		err := uninstallWith(
			func() autosecurity.Reply { calls = append(calls, "off"); return reply },
			func(full bool) error {
				calls = append(calls, "uninstall")
				if !full {
					t.Error("the uninstall is not full")
				}
				return errors.New("partial")
			},
		)
		if !slices.Equal(calls, []string{"off", "uninstall"}) {
			t.Errorf("%s: calls = %v, want off then uninstall", reply.Result, calls)
		}
		if err == nil || err.Error() != "partial" {
			t.Errorf("%s: err = %v, want the uninstall error", reply.Result, err)
		}
	}
}
