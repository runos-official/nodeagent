package agent

import (
	"context"
	"testing"

	"github.com/runos-official/nodeagent/uc/autosecurity"
)

// T13, the agent side: the start check runs once; a rewrite asks for a
// patch-facts report, and no rewrite asks for none.
func TestAutoSecurityStartCheckAsksForAReportOnChange(t *testing.T) {
	for _, changed := range []bool{true, false} {
		runs, marks := 0, 0
		runAutoSecurityStartCheck(context.Background(),
			func(context.Context) (bool, autosecurity.Reply) {
				runs++
				return changed, autosecurity.Reply{Result: autosecurity.ResultApplied}
			},
			func() { marks++ })
		if runs != 1 {
			t.Errorf("changed=%t: runs = %d, want 1", changed, runs)
		}
		want := 0
		if changed {
			want = 1
		}
		if marks != want {
			t.Errorf("changed=%t: marks = %d, want %d", changed, marks, want)
		}
	}
}
