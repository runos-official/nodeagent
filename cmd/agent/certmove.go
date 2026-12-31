package agent

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/runos-official/nodeagent/agentstream"
	"github.com/runos-official/nodeagent/config"
	"github.com/runos-official/nodeagent/l2sec"
	"github.com/runos-official/nodeagent/roslog"
	"github.com/runos-official/nodeagent/uc/certrenew"
)

// The move of the open control stream to a renewed certificate (FCR 3263).
//
// The renewal loop of this process and `runos certificate renew` both write the
// new certificate to disk. The connection looks at that file, so it needs no
// word from either. A move is never forced: while something holds it, the old
// stream works on, and the log says what holds it.
const (
	// certLookEvery is the period of the look at the held certificate. The old
	// certificate stays valid for 5 minutes after a renewal.
	certLookEvery = 10 * time.Second
	// moveProof is how long the new stream may take to open and to its first message.
	moveProof = 30 * time.Second
	// moveRetryFirst and moveRetryMax bound the wait after a failed move; the
	// wait doubles between them.
	moveRetryFirst = time.Minute
	moveRetryMax   = time.Hour
	// moveFirstNote is when a held move says why, and moveNextNote the time
	// between two such lines.
	moveFirstNote = 5 * time.Minute
	moveNextNote  = time.Hour
)

// liveStream is a control stream with its connection.
type liveStream struct {
	*agentstream.ControlStream
	closeConn func()
	// serial is the certificate of the connection, or "" when it did not read.
	serial string
}

// readHeldLeaf reads the held certificate. It creates no file.
func readHeldLeaf() (certrenew.Leaf, error) {
	cert, _, _ := config.MTLSPaths()
	return certrenew.ReadLeafFile(cert)
}

// heldSerial returns the serial of the held certificate, or "".
func heldSerial() string {
	leaf, err := readHeldLeaf()
	if err != nil {
		return ""
	}
	return leaf.Serial
}

// certMove decides when the stream moves. One connection owns it.
type certMove struct {
	readLeaf func() (certrenew.Leaf, error)

	// The fields below belong to the certificate with serial.
	serial    string
	failures  int
	retryAt   time.Time
	heldSince time.Time // zero while nothing holds the move
	noteAt    time.Time
}

func newCertMove() *certMove {
	return &certMove{readLeaf: readHeldLeaf}
}

// look moves the stream to the held certificate when that is not the one of cur
// and nothing holds the move. It returns the new current stream, or nil when cur
// stays. It blocks for the dial and the proof; the end of ctx ends both.
func (m *certMove) look(ctx context.Context, cur *liveStream) *liveStream {
	leaf, err := m.readLeaf()
	now := time.Now()
	// The renewal loop reports a file that does not read, and the expired
	// reporter an expired certificate.
	if err != nil || leaf.Serial == cur.serial || !now.Before(leaf.NotAfter) {
		return nil
	}
	if leaf.Serial != m.serial {
		*m = certMove{readLeaf: m.readLeaf, serial: leaf.Serial}
	}
	if now.Before(m.retryAt) {
		return nil
	}
	if err := cur.Held(); err != nil {
		m.held(now, err)
		return nil
	}

	next, err := moveStream(ctx, cur, leaf.Serial)
	switch {
	case err == nil:
		roslog.I("The control stream uses the renewed certificate now", "serial", leaf.Serial)
		return next
	case errors.Is(err, agentstream.ErrHeld):
		m.held(now, err)
	case ctx.Err() == nil:
		wait := min(moveRetryFirst<<min(m.failures, 10), moveRetryMax)
		m.failures++
		m.retryAt = time.Now().Add(wait)
		m.heldSince = time.Time{}
		roslog.W("The control stream could not move to the renewed certificate and stays on the old one", err,
			"serial", leaf.Serial, "retry_in", wait.String())
	}
	return nil
}

func (m *certMove) held(now time.Time, why error) {
	if m.heldSince.IsZero() {
		m.heldSince, m.noteAt = now, now.Add(moveFirstNote)
	}
	if now.Before(m.noteAt) {
		return
	}
	m.noteAt = now.Add(moveNextNote)
	roslog.I("The control stream still uses the certificate from before the renewal", "waits_for", now.Sub(m.heldSince).Round(time.Second).String(), "reason", why.Error())
}

// moveStream dials with the held certificate and moves cur to the new
// connection. On an error the new connection is closed and cur stays.
func moveStream(ctx context.Context, cur *liveStream, serial string) (*liveStream, error) {
	type dialed struct {
		c         l2sec.NodewardClient
		closeConn func()
		err       error
	}
	// The dial has its own limit and takes no context.
	got := make(chan dialed, 1)
	go func() {
		c, closeConn, err := dialNodeward()
		got <- dialed{c, closeConn, err}
	}()
	var d dialed
	select {
	case d = <-got:
	case <-ctx.Done():
		go func() {
			if late := <-got; late.err == nil {
				late.closeConn()
			}
		}()
		return nil, ctx.Err()
	}
	if d.err != nil {
		return nil, d.err
	}
	next, err := cur.MoveTo(ctx, func(streamCtx context.Context) (l2sec.Nodeward_NodeAgentStreamClient, error) {
		return d.c.NodeAgentStream(streamCtx)
	}, moveProof)
	if err != nil {
		d.closeConn()
		return nil, err
	}
	return &liveStream{ControlStream: next, closeConn: d.closeConn, serial: serial}, nil
}

// streamSignal tells the renewal loop whether the current stream is up. The end
// of a stream that is not the current one says nothing.
type streamSignal struct {
	renewal *certrenew.Loop
	mu      sync.Mutex
	cur     *agentstream.ControlStream
}

// up makes s the current stream.
func (g *streamSignal) up(s *agentstream.ControlStream) {
	g.mu.Lock()
	g.cur = s
	g.renewal.NotifyConnected()
	g.mu.Unlock()
	go func() {
		<-s.Done()
		g.down(s)
	}()
}

func (g *streamSignal) down(s *agentstream.ControlStream) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if s != nil && g.cur == s {
		g.cur = nil
		g.renewal.NotifyDisconnected()
	}
}

// close ends the signal of the connection.
func (g *streamSignal) close() {
	g.mu.Lock()
	cur := g.cur
	g.mu.Unlock()
	g.down(cur)
}
