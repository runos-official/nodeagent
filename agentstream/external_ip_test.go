package agentstream

import (
	"errors"
	"sync/atomic"
	"testing"
	"time"
)

// While a lookup hangs, every caller gets the last known address at once and
// no second lookup starts. After the lookup ends, its address is used.
func TestExternalIPSourceKeepsTheLastAddress(t *testing.T) {
	type answer struct {
		ip  string
		err error
	}
	answers := make(chan answer)
	var lookups atomic.Int32
	s := &externalIPSource{firstWait: 5 * time.Second, lookup: func() (string, error) {
		lookups.Add(1)
		a := <-answers
		return a.ip, a.err
	}}
	idle := func() {
		t.Helper()
		s.mu.Lock()
		running := s.running
		s.mu.Unlock()
		if running != nil {
			<-running
		}
	}

	go func() { answers <- answer{ip: "203.0.113.7"} }()
	if got := s.current(); got != "203.0.113.7" {
		t.Fatalf("first address = %q", got)
	}
	for range 3 {
		if got := s.current(); got != "203.0.113.7" {
			t.Fatalf("address while a lookup hangs = %q", got)
		}
	}
	if got := lookups.Load(); got > 2 {
		t.Fatalf("lookups = %d, want one at a time", got)
	}

	// A failed lookup keeps the address.
	answers <- answer{err: errors.New("no provider answered")}
	idle()
	if got := s.current(); got != "203.0.113.7" {
		t.Fatalf("address after a failed lookup = %q", got)
	}

	// A changed address reaches the heartbeat after the lookup.
	answers <- answer{ip: "203.0.113.8"}
	idle()
	if got := s.current(); got != "203.0.113.8" {
		t.Fatalf("address after a change = %q", got)
	}
	answers <- answer{ip: "203.0.113.8"}
	idle()
}

// With no known address the caller waits, but only for the bound.
func TestExternalIPSourceBoundsTheFirstWait(t *testing.T) {
	release := make(chan struct{})
	s := &externalIPSource{firstWait: 50 * time.Millisecond, lookup: func() (string, error) {
		<-release
		return "203.0.113.7", nil
	}}
	if got := s.current(); got != "" {
		t.Fatalf("address with no answer = %q, want none", got)
	}
	s.mu.Lock()
	running := s.running
	s.mu.Unlock()
	close(release)
	<-running
	if got := s.current(); got != "203.0.113.7" {
		t.Fatalf("address after the late answer = %q", got)
	}
}
