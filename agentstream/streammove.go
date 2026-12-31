package agentstream

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/runos-official/nodeagent/l2sec"
	"github.com/runos-official/nodeagent/roslog"
)

// The move of the control stream to a new connection (FCR 3263).
//
// The server checks a certificate when a stream opens. A renewal therefore left
// the open stream on the old certificate until something else ended it.
//
// The new stream comes before the old one goes. It becomes the current stream
// at the first message that arrives on it: the server checks the certificate in
// the stream handler, so a dial and an open stream prove nothing. Until then
// the old stream stays the current one, and a refused certificate costs
// nothing. A server that accepts it and then stays silent does cost something:
// it uses the old stream no more and ends it after its minute, and the normal
// reconnect follows. Everything else of the connection (heartbeat, Kubernetes API proxy,
// patch facts) sends on the current stream and does not notice the move.
//
// The server sends no instruction on the old stream once it accepted the new
// one, but it takes replies there for one more minute. A server that ends the
// old stream at once loses them, so a move starts only without running work.

// The states of a stream that must prove itself first.
const (
	streamUnproven int32 = iota
	streamProven
	streamGivenUp
)

const (
	// replacedWork is how long a replaced stream waits for the replies of its
	// work. With replacedFlush it is shorter than the minute of the server. That
	// minute starts when the server accepts the new stream, this wait at the first
	// message, so a late reply can be lost when the first message was slow.
	replacedWork = 50 * time.Second
	// replacedQuiet is how long a replaced stream stays without work, for an
	// instruction that the server sent just before it accepted the new stream.
	replacedQuiet = 5 * time.Second
	// replacedFlush is the time between the end of the sending side and the
	// close of the connection. A Send returns before its bytes have left.
	replacedFlush = 5 * time.Second
	// replacedLook is the period of the check for running work.
	replacedLook = 500 * time.Millisecond
)

// ErrHeld is the reason of a move that something on the node forbids now.
var ErrHeld = errors.New("the control stream can not move now")

// ControlStream is one control stream with its handler.
type ControlStream struct {
	stream l2sec.Nodeward_NodeAgentStreamClient
	handle instructionHandler
	ctx    context.Context
	cancel context.CancelFunc
	done   chan struct{}
	// work counts the instructions that arrived and have no reply yet.
	work atomic.Int64

	// from is the stream that this one replaces; nil for the first one.
	from   *ControlStream
	state  atomic.Int32
	proven chan struct{}
	// replaced says that another stream took over from this one.
	replaced atomic.Bool

	// epoch is set when the stream becomes the current one. Only the start and
	// the receive loop use it.
	epoch *streamEpoch
	mu    sync.Mutex
	err   error
}

// Done closes when the reception on the stream has stopped.
func (s *ControlStream) Done() <-chan struct{} { return s.done }

// Held returns an ErrHeld that says why the stream can not move now, or nil.
func (s *ControlStream) Held() error {
	switch {
	case s.work.Load() > 0:
		return fmt.Errorf("%w: an instruction runs", ErrHeld)
	case SessionCount() > 0:
		return fmt.Errorf("%w: an interactive session is open", ErrHeld)
	case time.Now().UnixNano() < streamKeptUntil.Load():
		return fmt.Errorf("%w: the reply of an uninstall waits", ErrHeld)
	case heartbeatUnanswered.Load():
		return fmt.Errorf("%w: the last heartbeat got no answer", ErrHeld)
	}
	return nil
}

// becomeCurrent makes s the current stream. It runs in the receive loop of s
// before its first message is handled. It returns false when the move gave s up.
func (s *ControlStream) becomeCurrent() bool {
	if s.state.Load() == streamProven {
		return true
	}
	if !s.state.CompareAndSwap(streamUnproven, streamProven) {
		return false
	}
	s.from.replaced.Store(true)
	// A session lives on one stream. One that opened in the last moment ends
	// with a word on its own stream.
	CloseAllSessions("the node's connection to RunOS moved to a renewed certificate")
	s.epoch = setGlobalStream(s.stream)
	close(s.proven)
	return true
}

func (s *ControlStream) setErr(err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.err = err
}

func (s *ControlStream) lastErr() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.err == nil {
		return errors.New("the new stream ended before its first message")
	}
	return s.err
}

// MoveTo opens a second stream and returns it once it is the current one. On an
// error s is still the current stream, and the caller closes the connection of
// the second one. The end of s does not end the wait: a server can close s as
// soon as it accepts the new stream. ctx is the context of the connection, and
// proof the time in which the stream must open and the first message arrive.
// open gets the context of the new stream, which lives until the caller closes
// the connection.
func (s *ControlStream) MoveTo(ctx context.Context, open func(context.Context) (l2sec.Nodeward_NodeAgentStreamClient, error), proof time.Duration) (*ControlStream, error) {
	if err := s.Held(); err != nil {
		return nil, err
	}
	// The open and the first send can hang on a connection that just broke. The
	// end of the proof time or of ctx ends them, but only until the stream is the
	// current one.
	streamCtx, closeStream := context.WithCancel(context.Background())
	proofCtx, proofEnd := context.WithTimeout(ctx, proof)
	defer proofEnd()
	keepOpen := context.AfterFunc(proofCtx, closeStream)
	defer keepOpen()

	stream, err := open(streamCtx)
	if err != nil {
		return nil, err
	}
	// Any message proves the stream. The poll of the control plane nodes
	// changes nothing on either side. Its answer is not an instruction, so it
	// needs a waiting request.
	ask := &l2sec.FromNodeAgent{Type: controlPlaneNodesQueryType, Tag: uuid.New().String()}
	pendingResponses.Store(ask.Tag, make(chan *l2sec.ToNodeAgent, 1))
	defer pendingResponses.Delete(ask.Tag)

	next := newControlStream(ctx, stream, s.handle)
	next.from = s
	next.run()
	if err := sendOnStream(next.ctx, stream, ask); err != nil && next.giveUp() {
		return nil, err
	}

	select {
	case <-next.proven:
		return next, nil
	case <-next.done:
		err = next.lastErr()
	case <-proofCtx.Done():
		if err = ctx.Err(); err == nil {
			err = fmt.Errorf("no message arrived on the new stream in %s", proof)
		}
	}
	if next.giveUp() {
		return nil, err
	}
	// It proved itself in the same moment. The caller sees an end on Done.
	return next, nil
}

// giveUp ends a stream that did not prove itself. It returns false when the
// stream is the current one already.
func (s *ControlStream) giveUp() bool {
	if !s.state.CompareAndSwap(streamUnproven, streamGivenUp) {
		return false
	}
	s.cancel()
	return true
}

// Finish ends a replaced stream after the replies of its work. The caller
// closes the connection after it. The end of ctx ends the wait.
func (s *ControlStream) Finish(ctx context.Context) {
	started := time.Now()
	lastWork := started
	t := time.NewTicker(replacedLook)
	defer t.Stop()
	for now := started; now.Sub(started) < replacedWork && now.Sub(lastWork) < replacedQuiet; now = time.Now() {
		if s.work.Load() > 0 {
			lastWork = now
		}
		select {
		case <-s.done:
			s.cancel()
			return
		case <-ctx.Done():
			s.cancel()
			return
		case <-t.C:
		}
	}
	if n := s.work.Load(); n > 0 {
		roslog.W("The replaced control stream closes while instructions still run; their replies can not be delivered", nil, "instructions", n)
	}
	s.cancel()
	select {
	case <-ctx.Done():
	case <-time.After(replacedFlush):
	}
}
