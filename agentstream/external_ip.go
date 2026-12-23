package agentstream

import (
	"sync"
	"time"

	"github.com/runos-official/nodeagent/commons"
	"github.com/runos-official/nodeagent/roslog"
)

// externalIPFirstWait is how long a heartbeat waits for the first lookup,
// while the agent knows no external IP yet.
const externalIPFirstWait = 2 * time.Second

// externalIPSource looks up the external IP beside the heartbeat, so a lookup
// provider that hangs does not hold a heartbeat back.
type externalIPSource struct {
	lookup    func() (string, error)
	firstWait time.Duration

	mu sync.Mutex
	// last is the address of the last lookup that gave one.
	last string
	// running is open while a lookup runs, and nil when none does.
	running chan struct{}
}

var nodeExternalIP = &externalIPSource{lookup: commons.GetExternalIPAddress, firstWait: externalIPFirstWait}

// current starts a lookup, unless one still runs, and returns the last known
// address at once. With no known address it waits for the lookup, at most
// firstWait, and returns "" when the address is still not known.
func (s *externalIPSource) current() string {
	s.mu.Lock()
	if s.running == nil {
		s.running = make(chan struct{})
		go s.refresh(s.running)
	}
	last, running := s.last, s.running
	s.mu.Unlock()
	if last != "" {
		return last
	}

	timer := time.NewTimer(s.firstWait)
	defer timer.Stop()
	select {
	case <-running:
	case <-timer.C:
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.last
}

func (s *externalIPSource) refresh(done chan struct{}) {
	ip, err := s.lookup()
	if err != nil {
		roslog.E("Error getting external IP address", err)
	}
	s.mu.Lock()
	if err == nil {
		s.last = ip
	}
	s.running = nil
	s.mu.Unlock()
	close(done)
}
