package agentstream

import (
	"context"
	"errors"
	"testing"
	"time"
)

// failingHeartbeats runs the heartbeat loop with n heartbeats that get no answer,
// and tells how many it sent and whether it ended by itself.
func failingHeartbeats(t *testing.T, n int) (sent int, ended bool) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ticks := make(chan time.Time)
	done := make(chan struct{})
	go func() {
		defer close(done)
		runHeartbeats(ctx, ticks, func() error { sent++; return errors.New("no answer") })
	}()
	for range n {
		select {
		case ticks <- time.Time{}:
		case <-done:
			return sent, true
		}
	}
	// The loop is at its next select or has ended; a tick more tells which.
	select {
	case ticks <- time.Time{}:
	case <-done:
		return sent, true
	}
	cancel()
	<-done
	return sent, false
}

// FCR 4063: Nodeward does not answer the heartbeats of a node that is deleted, so
// the agent ended the connection while the uninstall reply still waited on it.
func TestUnansweredHeartbeatsDoNotEndTheStreamThatWaitsForTheUninstallReply(t *testing.T) {
	t.Cleanup(func() { streamKeptUntil.Store(0) })

	if sent, ended := failingHeartbeats(t, 3*maxConsecutiveHeartbeatFailures); !ended || sent != maxConsecutiveHeartbeatFailures {
		t.Errorf("without a reply that waits: %d heartbeats, ended %v; want the end after %d", sent, ended, maxConsecutiveHeartbeatFailures)
	}

	keepStream(time.Hour)
	if sent, ended := failingHeartbeats(t, 3*maxConsecutiveHeartbeatFailures); ended {
		t.Errorf("the connection ended after %d heartbeats while the reply waited", sent)
	}

	// The time ends by itself, so a lost uninstall can not keep a dead connection.
	keepStream(-time.Second)
	if sent, ended := failingHeartbeats(t, 3*maxConsecutiveHeartbeatFailures); !ended || sent != maxConsecutiveHeartbeatFailures {
		t.Errorf("after the time: %d heartbeats, ended %v; want the end after %d", sent, ended, maxConsecutiveHeartbeatFailures)
	}
}

// The production watch must use the real functions, or the reply is lost again.
func TestSystemUpdateWatchKeepsTheStream(t *testing.T) {
	t.Cleanup(func() { streamKeptUntil.Store(0) })
	systemUpdateWatch().keepStream(time.Hour)
	if time.Until(time.Unix(0, streamKeptUntil.Load())) < 59*time.Minute {
		t.Error("the watch of the node does not keep the stream")
	}
}

// Nobody may raise the wait of the uninstall reply, or lower the heartbeat limit,
// without a look at the other one (FCR 4063).
func TestTheUninstallReplyLeavesBeforeTheHeartbeatLimit(t *testing.T) {
	if last := uninstallReplyWindow + uninstallReplyGrace; last >= heartbeatFailureLimit {
		t.Errorf("the reply can leave after %s, but %d unanswered heartbeats end the connection after %s",
			last, maxConsecutiveHeartbeatFailures, heartbeatFailureLimit)
	}
}
