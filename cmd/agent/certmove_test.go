package agent

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/runos-official/nodeagent/agentstream"
	"github.com/runos-official/nodeagent/l2sec"
)

// hubStream is a stream of the fake server: it answers the control plane poll
// when the server accepted it.
type hubStream struct {
	*openStream
	serial  string // the certificate of its dial
	refused bool
	mute    atomic.Bool
}

func (s *hubStream) Send(m *l2sec.FromNodeAgent) error {
	if s.mute.Load() {
		return nil
	}
	return s.openStream.Send(m)
}

func (s *hubStream) Recv() (*l2sec.ToNodeAgent, error) {
	if s.refused {
		return nil, status.Error(codes.PermissionDenied, "certificate refused")
	}
	return s.openStream.Recv()
}

type hubClient struct {
	l2sec.NodewardClient
	open func() l2sec.Nodeward_NodeAgentStreamClient
}

func (c hubClient) NodeAgentStream(context.Context, ...grpc.CallOption) (grpc.BidiStreamingClient[l2sec.FromNodeAgent, l2sec.ToNodeAgent], error) {
	return c.open(), nil
}

// hub is the fake server with every connection it saw.
type hub struct {
	mu      sync.Mutex
	streams []*hubStream
	closed  []bool
	accept  func(n int, s *hubStream) // changes the nth stream before it opens
	proxies atomic.Int64
}

func (h *hub) all() []*hubStream {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]*hubStream(nil), h.streams...)
}

func (h *hub) isClosed(n int) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.closed[n]
}

// runHub runs the real connection code against h. The proxy service polls the
// control plane nodes every 5 seconds, as the real one does.
func runHub(t *testing.T, h *hub) (stop func()) {
	t.Helper()
	savedDial, savedSync, savedLog, savedSvc := dialNodeward, vpnSync, addNodelog, connServices
	t.Cleanup(func() {
		dialNodeward, vpnSync, addNodelog, connServices = savedDial, savedSync, savedLog, savedSvc
	})
	dialNodeward = func() (l2sec.NodewardClient, func(), error) {
		leaf, err := readHeldLeaf()
		if err != nil {
			return nil, nil, err
		}
		s := &hubStream{openStream: newOpenStream(), serial: leaf.Serial}
		h.mu.Lock()
		n := len(h.streams)
		h.streams, h.closed = append(h.streams, s), append(h.closed, false)
		h.mu.Unlock()
		return hubClient{open: func() l2sec.Nodeward_NodeAgentStreamClient {
				if h.accept != nil {
					h.accept(n, s)
				}
				return s
			}}, func() {
				h.mu.Lock()
				h.closed[n] = true
				h.mu.Unlock()
				s.end()
			}, nil
	}
	vpnSync = func() (int, error) { return 0, nil }
	addNodelog = func(int, string, string) error { return nil }
	idle := func(ctx context.Context) chan struct{} {
		ch := make(chan struct{})
		go func() { <-ctx.Done(); close(ch) }()
		return ch
	}
	connServices.heartbeat = idle
	connServices.patchFacts = idle
	connServices.haproxy = func(ctx context.Context) <-chan struct{} {
		h.proxies.Add(1)
		ch := make(chan struct{})
		go func() {
			defer close(ch)
			for tick := time.NewTicker(5 * time.Second); ; {
				select {
				case <-ctx.Done():
					tick.Stop()
					return
				case <-tick.C:
					_, _ = agentstream.GetCPNodes()
				}
			}
		}()
		return ch
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		runAgentWith(ctx, agentDeps{renewal: (&renewStub{}).deps(t)})
	}()
	var once sync.Once
	return func() {
		once.Do(func() {
			cancel()
			for _, s := range h.all() {
				s.end()
			}
			<-done
			time.Sleep(time.Minute) // the end of a replaced stream
			synctest.Wait()         // its last log line, before the test gives the logger back
			agentstream.SetGlobalStream(nil)
		})
	}
}

// FCR 3263: the certificate changes on disk while the stream is open, as after
// `runos certificate renew` or a renewal of the loop. The stream uses the new one
// within the 5 minutes in which the old one stays valid, and nothing else of the
// connection restarts.
func TestRenewedCertificateReachesTheOpenStream(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := useCredDir(t, t.TempDir())
		useNID(t, testNID)
		now := time.Now()
		writeMaterial(t, p, timedMaterial(t, now.Add(-time.Hour), now.Add(80*24*time.Hour)))
		logs := captureSafeLog(t)
		h := &hub{}
		stop := runHub(t, h)
		defer stop()

		time.Sleep(time.Hour)
		if n := len(h.all()); n != 1 {
			t.Fatalf("%d connections without a renewal, want 1", n)
		}

		// The serial of a test certificate is the time at which it was made.
		renewed := timedMaterial(t, now, now.Add(89*24*time.Hour))
		writeMaterial(t, p, renewed)
		time.Sleep(5 * time.Minute)
		synctest.Wait()
		all := h.all()
		if len(all) != 2 || all[1].serial != leafOf(t, renewed).Serial {
			t.Fatalf("%d connections 5 minutes after the renewal, want one more, with the new certificate", len(all))
		}
		if !h.isClosed(0) || h.isClosed(1) {
			t.Fatalf("closed: old %v, new %v; want only the old one closed", h.isClosed(0), h.isClosed(1))
		}
		before := all[1].cpRequests.Load()
		time.Sleep(time.Hour)
		synctest.Wait()
		if got := all[1].cpRequests.Load() - before; got < 700 {
			t.Errorf("%d requests in one hour on the new stream, want one each 5 seconds", got)
		}
		if n, lost := h.proxies.Load(), len(logs.withMsg(t, reconnectLine)); n != 1 || lost != 0 || len(h.all()) != 2 {
			t.Errorf("proxy starts %d, lost connections %d, connections %d; want 1, 0, 2", n, lost, len(h.all()))
		}
		// A poll that waits for its answer in the moment of the move can fail once.
		if loud := logs.loud(t); len(loud) > 1 {
			t.Errorf("a move writes WARN or ERROR lines: %v", loud)
		}
	})
}

// A renewed certificate that the server refuses, or a server that says nothing
// and still answers on the old stream, does not cost the connection that works.
func TestRefusedCertificateLeavesTheOpenStream(t *testing.T) {
	for name, spoil := range map[string]func(*hubStream){
		"refused": func(s *hubStream) { s.refused = true },
		"silent":  func(s *hubStream) { s.mute.Store(true) },
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p := useCredDir(t, t.TempDir())
				useNID(t, testNID)
				now := time.Now()
				writeMaterial(t, p, timedMaterial(t, now.Add(-time.Hour), now.Add(80*24*time.Hour)))
				logs := captureSafeLog(t)
				var good atomic.Bool
				h := &hub{accept: func(n int, s *hubStream) {
					if n > 0 && !good.Load() {
						spoil(s)
					}
				}}
				stop := runHub(t, h)
				defer stop()

				time.Sleep(time.Minute)
				writeMaterial(t, p, timedMaterial(t, now, now.Add(89*24*time.Hour)))
				time.Sleep(6 * time.Hour)
				synctest.Wait()
				tries := len(h.all()) - 1
				if tries < 2 || tries > 14 {
					t.Errorf("%d tries in 6 hours, want a few", tries)
				}
				if h.isClosed(0) || len(logs.withMsg(t, reconnectLine)) != 0 {
					t.Fatal("the stream that works was closed")
				}
				for n := 1; n <= tries; n++ {
					if !h.isClosed(n) {
						t.Errorf("the connection of try %d stayed open", n)
					}
				}
				if n := len(logs.withMsg(t, "stays on the old one")); n != tries {
					t.Errorf("%d warnings for %d tries", n, tries)
				}

				good.Store(true)
				time.Sleep(2 * time.Hour)
				synctest.Wait()
				if !h.isClosed(0) || h.isClosed(len(h.all())-1) || len(logs.withMsg(t, reconnectLine)) != 0 {
					t.Error("the stream did not move once the server accepted the certificate")
				}
			})
		})
	}
}

// A server that ends the old stream in the moment in which it accepts the new
// one makes no lost connection.
func TestOldStreamThatEndsDuringTheMove(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := useCredDir(t, t.TempDir())
		useNID(t, testNID)
		now := time.Now()
		writeMaterial(t, p, timedMaterial(t, now.Add(-time.Hour), now.Add(80*24*time.Hour)))
		logs := captureSafeLog(t)
		h := &hub{}
		h.accept = func(n int, _ *hubStream) {
			if n == 1 {
				h.all()[0].end()
			}
		}
		stop := runHub(t, h)
		defer stop()
		time.Sleep(time.Minute)
		writeMaterial(t, p, timedMaterial(t, now.Add(-time.Hour), now.Add(89*24*time.Hour)))
		time.Sleep(time.Hour)
		synctest.Wait()
		if n := len(h.all()); n < 2 {
			t.Fatalf("%d connections, want 2", n)
		}
		if n, lost := len(h.all()), len(logs.withMsg(t, reconnectLine)); n != 2 || lost != 0 || h.isClosed(1) {
			t.Errorf("connections %d, lost %d, new one closed %v; want 2, 0, false", n, lost, h.isClosed(1))
		}
	})
}

// A server that accepts the new stream stops using the old one, and ends it
// after a minute. When it then says nothing on the new one, the agent comes back
// by the normal reconnect, with the renewed certificate.
func TestSilentServerThatRetiredTheOldStream(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := useCredDir(t, t.TempDir())
		useNID(t, testNID)
		now := time.Now()
		writeMaterial(t, p, timedMaterial(t, now.Add(-time.Hour), now.Add(80*24*time.Hour)))
		logs := captureSafeLog(t)
		h := &hub{}
		h.accept = func(n int, s *hubStream) {
			if n == 1 {
				s.mute.Store(true)
				old := h.all()[0]
				old.mute.Store(true)
				time.AfterFunc(time.Minute, old.end)
			}
		}
		stop := runHub(t, h)
		defer stop()
		time.Sleep(time.Minute)
		renewed := timedMaterial(t, now, now.Add(89*24*time.Hour))
		writeMaterial(t, p, renewed)
		time.Sleep(5 * time.Minute)
		synctest.Wait()
		all := h.all()
		if len(all) != 3 || all[2].serial != leafOf(t, renewed).Serial || h.isClosed(2) || !h.isClosed(0) || !h.isClosed(1) {
			t.Fatalf("%d connections after 5 minutes, want 3 with only the last one open", len(all))
		}
		if lost := len(logs.withMsg(t, reconnectLine)); lost != 1 {
			t.Errorf("%d lost connections, want 1", lost)
		}
	})
}
