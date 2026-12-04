package agent

import (
	"context"
	"testing"
	"time"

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
			func() { marks++ },
			func(context.Context, time.Duration) bool { t.Fatal("waited without a retryable reply"); return false })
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

// Finding 2172: a check that meets a running install (or a held lock) runs
// again after a wait, until the rewrite happens, and only then asks for a
// report.
func TestAutoSecurityStartCheckRetriesADeferredRewrite(t *testing.T) {
	excluded := true
	replies := []autosecurity.Reply{
		{Result: autosecurity.ResultFailed, Reason: autosecurity.ReasonInstallRunning + ": x"},
		{Result: autosecurity.ResultFailed, Reason: autosecurity.ReasonBusy + ": x"},
		{Result: autosecurity.ResultApplied, KernelPackagesExcluded: &excluded},
	}
	runs, marks, waits := 0, 0, 0
	runAutoSecurityStartCheck(context.Background(),
		func(context.Context) (bool, autosecurity.Reply) {
			r := replies[runs]
			runs++
			return r.Result == autosecurity.ResultApplied, r
		},
		func() { marks++ },
		func(_ context.Context, d time.Duration) bool {
			if d != autoSecurityStartRetry {
				t.Errorf("wait = %s, want %s", d, autoSecurityStartRetry)
			}
			waits++
			return true
		})
	if runs != 3 || waits != 2 || marks != 1 {
		t.Errorf("runs=%d waits=%d marks=%d, want 3, 2 and 1", runs, waits, marks)
	}
}

// The retry ends with the agent, and after its bound.
func TestAutoSecurityStartCheckRetryEnds(t *testing.T) {
	busy := autosecurity.Reply{Result: autosecurity.ResultFailed, Reason: autosecurity.ReasonInstallRunning + ": x"}
	t.Run("the agent stops", func(t *testing.T) {
		runs := 0
		runAutoSecurityStartCheck(context.Background(),
			func(context.Context) (bool, autosecurity.Reply) { runs++; return false, busy },
			func() { t.Error("asked for a report with no change") },
			func(context.Context, time.Duration) bool { return false })
		if runs != 1 {
			t.Errorf("runs = %d, want 1", runs)
		}
	})
	t.Run("the bound", func(t *testing.T) {
		runs := 0
		runAutoSecurityStartCheck(context.Background(),
			func(context.Context) (bool, autosecurity.Reply) { runs++; return false, busy },
			func() { t.Error("asked for a report with no change") },
			func(context.Context, time.Duration) bool { return true })
		if want := autoSecurityStartAttempts; runs != want {
			t.Errorf("runs = %d, want %d", runs, want)
		}
	})
	t.Run("a failure that is not retryable", func(t *testing.T) {
		runs, marks := 0, 0
		runAutoSecurityStartCheck(context.Background(),
			func(context.Context) (bool, autosecurity.Reply) {
				runs++
				return true, autosecurity.Reply{Result: autosecurity.ResultFailed, Reason: autosecurity.ReasonReadbackMismatch + ": x"}
			},
			func() { marks++ },
			func(context.Context, time.Duration) bool { t.Error("waited after a final failure"); return true })
		if runs != 1 || marks != 1 {
			t.Errorf("runs=%d marks=%d, want 1 and 1: the node changed, so it reports", runs, marks)
		}
	})
}

func TestSleepCtxEndsWithTheAgent(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if sleepCtx(ctx, time.Hour) {
		t.Error("sleepCtx waited past a cancelled context")
	}
	if !sleepCtx(context.Background(), time.Millisecond) {
		t.Error("sleepCtx did not report a full wait")
	}
}

// A start check that the node install refuses changed nothing, so it runs
// again until the install is complete.
func TestAutoSecurityStartCheckWaitsForTheNodeInstall(t *testing.T) {
	replies := []autosecurity.Reply{
		{Result: autosecurity.ResultFailed, Reason: autosecurity.ReasonNodeInstallIncomplete + ": x"},
		{Result: autosecurity.ResultApplied},
	}
	runs, marks := 0, 0
	runAutoSecurityStartCheck(context.Background(),
		func(context.Context) (bool, autosecurity.Reply) {
			r := replies[runs]
			runs++
			return r.Result == autosecurity.ResultApplied, r
		},
		func() { marks++ },
		func(context.Context, time.Duration) bool { return true })
	if runs != 2 || marks != 1 {
		t.Errorf("runs=%d marks=%d, want 2 and 1", runs, marks)
	}
}
