package agent

import (
	"context"
	"errors"
	"testing"
	"time"
)

func noWait(context.Context, time.Duration) bool { return true }

// An update that does not prove itself in 6 minutes puts the earlier version
// back. The cleaning starts well after that, and not when the agent stops first.
func TestLogCleanupWaitsUntilTheUpdateStays(t *testing.T) {
	var waited time.Duration
	ran := false
	<-startLogCleanup(t.Context(), func(_ context.Context, d time.Duration) bool {
		waited = d
		return false // the agent stops
	}, func(string, string) (bool, error) { ran = true; return true, nil })
	if waited < 12*time.Minute {
		t.Errorf("the cleaning waits %s, want well over 6 minutes", waited)
	}
	if ran {
		t.Error("the cleaning ran in an agent that stopped")
	}
}

// Whatever the cleaning does, the agent goes on.
func TestLogCleanupNeverStopsTheAgent(t *testing.T) {
	for name, run := range map[string]func(string, string) (bool, error){
		"good":  func(string, string) (bool, error) { return true, nil },
		"error": func(string, string) (bool, error) { return false, errors.New("disk is read-only") },
		"panic": func(string, string) (bool, error) { panic("bug") },
	} {
		select {
		case <-startLogCleanup(t.Context(), noWait, run):
		case <-time.After(5 * time.Second):
			t.Errorf("%s: the cleaning did not end", name)
		}
	}
	// A slow one does not hold the caller.
	hold := make(chan struct{})
	ended := startLogCleanup(t.Context(), noWait, func(string, string) (bool, error) { <-hold; return true, nil })
	select {
	case <-ended:
		t.Error("the call waited for the cleaning")
	default:
	}
	close(hold)
	<-ended
}
