package agentstream

import (
	"bytes"
	"log/slog"
	"strings"
	"sync"
	"testing"

	"github.com/runos-official/nodeagent/l2sec"
	"github.com/runos-official/nodeagent/roslog"
)

type lockedLog struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *lockedLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

func (l *lockedLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.String()
}

// The heartbeat and the control plane poll run every five seconds. They give no
// line at the default log level; any other message does (FCR 1383).
func TestPeriodicMessagesAreNotLoggedAtInfo(t *testing.T) {
	logs := &lockedLog{}
	original := roslog.L
	roslog.L = slog.New(slog.NewJSONHandler(logs, &slog.HandlerOptions{Level: slog.LevelInfo}))
	defer func() { roslog.L = original }()

	stream := &reconnectStream{incoming: make(chan *l2sec.ToNodeAgent), sent: make(chan *l2sec.FromNodeAgent, 10)}
	SetGlobalStream(stream)
	defer SetGlobalStream(nil)
	for _, messageType := range []string{"NodeAgentHeartbeatToServer", "GetControlPlaneNodes", "NodePatchFactsToServer"} {
		if err := SendToNodeward(&l2sec.FromNodeAgent{Type: messageType}); err != nil {
			t.Fatal(err)
		}
	}
	reply := make(chan *l2sec.ToNodeAgent, 1)
	pendingResponses.Store("periodic-log", reply)
	defer pendingResponses.Delete("periodic-log")
	if !HandleInstructionAsResponse(&l2sec.ToNodeAgent{Tag: "periodic-log"}) {
		t.Fatal("the reply was not taken")
	}

	got := logs.String()
	for _, quiet := range []string{"NodeAgentHeartbeatToServer", "GetControlPlaneNodes", "Delivered response"} {
		if strings.Contains(got, quiet) {
			t.Errorf("a periodic line is at INFO: %q in\n%s", quiet, got)
		}
	}
	if !strings.Contains(got, "NodePatchFactsToServer") {
		t.Errorf("another message is not at INFO:\n%s", got)
	}
}
