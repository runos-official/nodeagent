package agentstream

import (
	"context"
	"errors"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/runos-official/nodeagent/l2sec"
)

func newMoveStream(t *testing.T) *reconnectStream {
	s := &reconnectStream{incoming: make(chan *l2sec.ToNodeAgent, 10), sent: make(chan *l2sec.FromNodeAgent, 100)}
	t.Cleanup(func() { close(s.incoming) })
	return s
}

func opens(s *reconnectStream) func(context.Context) (l2sec.Nodeward_NodeAgentStreamClient, error) {
	return func(context.Context) (l2sec.Nodeward_NodeAgentStreamClient, error) { return s, nil }
}

// types drains the messages sent on s so far.
func types(s *reconnectStream) string {
	var out []string
	for {
		select {
		case m := <-s.sent:
			out = append(out, m.Type)
		default:
			return strings.Join(out, ",")
		}
	}
}

// moveBubble runs f with a current stream whose instructions of type BLOCK end
// when release closes.
func moveBubble(t *testing.T, f func(t *testing.T, ctx context.Context, old *reconnectStream, cur *ControlStream, release chan struct{})) {
	synctest.Test(t, func(t *testing.T) {
		// Another test can leave these behind.
		heartbeatUnanswered.Store(false)
		streamKeptUntil.Store(0)
		ctx, cancel := context.WithCancel(t.Context())
		old := newMoveStream(t)
		release := make(chan struct{})
		cur := startControlStream(ctx, old, func(in *l2sec.ToNodeAgent, _ func(*l2sec.FromNodeAgent) error) *l2sec.FromNodeAgent {
			if in.Type == "BLOCK" {
				<-release
			}
			return &l2sec.FromNodeAgent{Type: "DONE-" + in.Tag, Tag: in.Tag}
		})
		t.Cleanup(func() {
			cancel()
			synctest.Wait()
			SetGlobalStream(nil)
			heartbeatUnanswered.Store(false)
			streamKeptUntil.Store(0)
		})
		f(t, ctx, old, cur, release)
	})
}

// The new stream is the current one from its first message on, and not before.
// The replaced stream still carries the reply of the work that it brought.
func TestMoveTakesOverAtTheFirstMessage(t *testing.T) {
	moveBubble(t, func(t *testing.T, ctx context.Context, old *reconnectStream, cur *ControlStream, release chan struct{}) {
		next := newMoveStream(t)
		moved := make(chan *ControlStream, 1)
		go func() {
			s, err := cur.MoveTo(ctx, func(context.Context) (l2sec.Nodeward_NodeAgentStreamClient, error) {
				// The server sends one more instruction before it sees the new stream.
				old.incoming <- &l2sec.ToNodeAgent{Type: "BLOCK", Tag: "late"}
				return next, nil
			}, time.Minute)
			if err != nil {
				t.Error(err)
			}
			moved <- s
		}()
		synctest.Wait()
		if err := SendToNodeward(&l2sec.FromNodeAgent{Type: "BEFORE"}); err != nil {
			t.Fatal(err)
		}
		if got := types(next); got != controlPlaneNodesQueryType {
			t.Fatalf("the new stream carried %q before its first message, want only the question", got)
		}
		if got := types(old); got != "BEFORE" {
			t.Fatalf("the old stream carried %q, want BEFORE", got)
		}

		next.incoming <- &l2sec.ToNodeAgent{Type: "RUN", Tag: "first"}
		synctest.Wait()
		s := <-moved
		if err := SendToNodeward(&l2sec.FromNodeAgent{Type: "AFTER"}); err != nil {
			t.Fatal(err)
		}
		if got := types(next); got != "DONE-first,AFTER" {
			t.Fatalf("the new stream carried %q, want DONE-first,AFTER", got)
		}

		finished := make(chan struct{})
		go func() { defer close(finished); cur.Finish(ctx) }()
		time.Sleep(20 * time.Second)
		close(release)
		synctest.Wait()
		if got := types(old); got != "DONE-late" {
			t.Fatalf("the replaced stream carried %q, want DONE-late", got)
		}
		<-finished
		select {
		case <-cur.Done():
		default:
			t.Error("the replaced stream did not end")
		}
		select {
		case <-s.Done():
			t.Error("the new stream ended with the replaced one")
		default:
		}
	})
}

// An open that hangs ends with the proof time or with the connection, and the
// context of a stream that proved itself lives on.
func TestMoveThatHangsInTheOpen(t *testing.T) {
	moveBubble(t, func(t *testing.T, ctx context.Context, _ *reconnectStream, cur *ControlStream, _ chan struct{}) {
		hang := func(streamCtx context.Context) (l2sec.Nodeward_NodeAgentStreamClient, error) {
			<-streamCtx.Done()
			return nil, streamCtx.Err()
		}
		start := time.Now()
		if _, err := cur.MoveTo(ctx, hang, 30*time.Second); err == nil || time.Since(start) != 30*time.Second {
			t.Errorf("MoveTo = %v after %s, want an error after 30 s", err, time.Since(start))
		}
		conn, end := context.WithCancel(ctx)
		time.AfterFunc(time.Second, end)
		start = time.Now()
		if _, err := cur.MoveTo(conn, hang, 30*time.Second); err == nil || time.Since(start) != time.Second {
			t.Errorf("MoveTo = %v after %s, want an error at the shutdown", err, time.Since(start))
		}

		next := newMoveStream(t)
		next.incoming <- &l2sec.ToNodeAgent{Type: "RUN", Tag: "first"}
		var opened context.Context
		if _, err := cur.MoveTo(ctx, func(streamCtx context.Context) (l2sec.Nodeward_NodeAgentStreamClient, error) {
			opened = streamCtx
			return next, nil
		}, 30*time.Second); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Hour)
		if opened.Err() != nil {
			t.Error("the context of the current stream ended with the proof time")
		}
	})
}

// Work that never ends does not keep a replaced stream for ever.
func TestReplacedStreamEndsWithinTheMinuteOfTheServer(t *testing.T) {
	moveBubble(t, func(t *testing.T, ctx context.Context, old *reconnectStream, cur *ControlStream, release chan struct{}) {
		defer close(release)
		old.incoming <- &l2sec.ToNodeAgent{Type: "BLOCK", Tag: "long"}
		synctest.Wait()
		start := time.Now()
		cur.Finish(ctx)
		if took := time.Since(start); took < 50*time.Second || took >= time.Minute {
			t.Errorf("the replaced stream closed after %s, want 50 s to 60 s", took)
		}
	})
}

// A session of the new stream survives the late end of the replaced one, and so
// does a request that waits there.
func TestEndOfReplacedStreamLeavesSessionsAndRequests(t *testing.T) {
	moveBubble(t, func(t *testing.T, ctx context.Context, old *reconnectStream, cur *ControlStream, _ chan struct{}) {
		newTestBed(t)
		SetDialer(func(string, StreamOpen, func([]byte), func(string, bool)) (FarEnd, error) { return &fakeFarEnd{}, nil })
		next := newMoveStream(t)
		next.incoming <- openFrame("terminal", StreamOpen{Target: "t"})
		if _, err := cur.MoveTo(ctx, opens(next), time.Minute); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		if SessionCount() != 1 {
			t.Fatalf("%d sessions on the new stream, want 1", SessionCount())
		}
		old.incoming <- openFrame("late", StreamOpen{Target: "t"})
		synctest.Wait()
		if SessionCount() != 1 {
			t.Fatal("a session opened on the replaced stream")
		}
		if got := types(old); got != StreamClosedResponseType {
			t.Fatalf("the replaced stream answered an open with %q, want %s", got, StreamClosedResponseType)
		}
		asked := make(chan error, 1)
		go func() {
			_, err := SendAndWaitForResponseWithTimeout(&l2sec.FromNodeAgent{Type: "ASK"}, time.Minute)
			asked <- err
		}()
		synctest.Wait()
		cur.cancel()
		<-cur.Done()
		synctest.Wait()
		select {
		case err := <-asked:
			t.Errorf("a request on the new stream ended with the replaced stream: %v", err)
		default:
		}
		if SessionCount() != 1 {
			t.Error("a session of the new stream ended with the replaced stream")
		}
		time.Sleep(time.Minute)
	})
}

func TestMoveWaitsForWork(t *testing.T) {
	for name, hold := range map[string]func(old *reconnectStream){
		"instruction": func(old *reconnectStream) { old.incoming <- &l2sec.ToNodeAgent{Type: "BLOCK", Tag: "x"} },
		"session": func(*reconnectStream) {
			sessionsMu.Lock()
			sessions["x"] = &session{id: "x"}
			sessionsMu.Unlock()
		},
		"uninstall": func(*reconnectStream) { keepStream(time.Hour) },
		"heartbeat": func(*reconnectStream) { heartbeatUnanswered.Store(true) },
	} {
		t.Run(name, func(t *testing.T) {
			moveBubble(t, func(t *testing.T, ctx context.Context, old *reconnectStream, cur *ControlStream, release chan struct{}) {
				defer close(release)
				newTestBed(t)
				if err := cur.Held(); err != nil {
					t.Fatalf("an idle stream is held: %v", err)
				}
				hold(old)
				synctest.Wait()
				_, err := cur.MoveTo(ctx, func(context.Context) (l2sec.Nodeward_NodeAgentStreamClient, error) {
					t.Error("a second stream opened")
					return nil, errors.New("not used")
				}, time.Minute)
				if !errors.Is(err, ErrHeld) {
					t.Errorf("MoveTo = %v, want ErrHeld", err)
				}
			})
		})
	}
}

// The heartbeats say whether the server answers.
func TestUnansweredHeartbeatHoldsTheMove(t *testing.T) {
	t.Cleanup(func() { heartbeatUnanswered.Store(false) })
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	ticks, done := make(chan time.Time), make(chan struct{})
	fail := true
	go func() {
		defer close(done)
		runHeartbeats(ctx, ticks, func() error {
			if fail {
				fail = false
				return errors.New("no answer")
			}
			return nil
		})
	}()
	ticks <- time.Time{}
	ticks <- time.Time{}
	cancel()
	<-done
	if heartbeatUnanswered.Load() {
		t.Error("an answered heartbeat still holds the move")
	}
	failingHeartbeats(t, 1)
	if !heartbeatUnanswered.Load() {
		t.Error("an unanswered heartbeat does not hold the move")
	}
}
