package commons

import (
	"slices"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/runos-official/nodeagent/l2sec"
)

// controlPlane stands in for Nodeward. It is away for the given attempts, counted
// from the first report that the cluster was made.
type controlPlane struct {
	awayFrom, awayTo int
	attempts         int
	stored           []string
	waited           time.Duration
}

func (c *controlPlane) install(t *testing.T) {
	t.Helper()
	send, pause, log := sendStatus, pauseBeforeRetry, addNodeLog
	t.Cleanup(func() { sendStatus, pauseBeforeRetry, addNodeLog = send, pause, log })
	addNodeLog = func(int, string, string, string, string, string, string) error { return nil }
	pauseBeforeRetry = func(d time.Duration) { c.waited += d }
	sendStatus = func(s string) error {
		if s == "CLUSTER_INITIALIZED" || c.attempts > 0 {
			c.attempts++
		}
		if c.attempts > 0 && c.attempts >= c.awayFrom && c.attempts <= c.awayTo {
			return status.Error(codes.Unavailable, "connection refused")
		}
		c.stored = append(c.stored, s)
		return nil
	}
}

func installList(lines ...string) *l2sec.InstallCommandList {
	list := &l2sec.InstallCommandList{}
	for _, line := range lines {
		list.Commands = append(list.Commands, &l2sec.InstallCommandList_InstallCommand{Command: line})
	}
	return list
}

// The control plane learns that the first cluster exists from one report. When that
// report was lost and a later step failed, the first node role looked free, and a
// waiting control plane could make a second cluster with the same id.
func TestTheReportThatTheClusterWasMadeIsNotLost(t *testing.T) {
	const always = 1 << 30
	failing := installList("echo STATUS_UPDATE:CLUSTER_INITIALIZED", "exit 3")
	for _, c := range []struct {
		name     string
		from, to int
		list     *l2sec.InstallCommandList
		fails    bool
		stored   []string
		maxWait  time.Duration
	}{
		{"nothing lost", 0, 0, failing, true, []string{"CLUSTER_INITIALIZED", "INSTALL_ERROR"}, 0},
		{"first report lost, later step fails", 1, 1, failing, true, []string{"CLUSTER_INITIALIZED", "INSTALL_ERROR"}, time.Minute},
		{"away for the whole wait, back at the next status", 1, confirmClaimAttempts,
			installList("echo STATUS_UPDATE:CLUSTER_INITIALIZED", "echo STATUS_UPDATE:TAGGING_NODE", "exit 3"), true,
			[]string{"CLUSTER_INITIALIZED", "TAGGING_NODE", "INSTALL_ERROR"}, 3 * time.Minute},
		{"away for the whole wait, back at the failure", 1, confirmClaimAttempts, failing, true,
			[]string{"CLUSTER_INITIALIZED", "INSTALL_ERROR"}, 3 * time.Minute},
		// The failure must not arrive without the report: the role would be free. Also when
		// the control plane is back just then.
		{"away until the failure is reported", 1, 2 * confirmClaimAttempts, failing, true, nil, 5 * time.Minute},
		{"always away", 1, always, failing, true, nil, 5 * time.Minute},
		{"always away, but no step fails", 1, always, installList("echo STATUS_UPDATE:CLUSTER_INITIALIZED", "true"), false, nil, 3 * time.Minute},
		{"reported again at the end of the list", 2, 2,
			installList("echo STATUS_UPDATE:CLUSTER_INITIALIZED", "true", "echo STATUS_UPDATE:CLUSTER_INITIALIZED"), false,
			[]string{"CLUSTER_INITIALIZED"}, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			plane := &controlPlane{awayFrom: c.from, awayTo: c.to}
			plane.install(t)
			var err error
			out := captureAll(t, func() { err = ProcessInstallCommandsStatusAware(c.list) })
			if (err != nil) != c.fails {
				t.Fatalf("install error = %v, want an error: %v", err, c.fails)
			}
			if !slices.Equal(plane.stored, c.stored) {
				t.Errorf("the control plane has %v, want %v", plane.stored, c.stored)
			}
			if plane.waited > c.maxWait {
				t.Errorf("the install waited %s, want at most %s", plane.waited, c.maxWait)
			}
			if c.fails && c.stored == nil && !strings.Contains(out, "sudo runos install") {
				t.Error("the output does not say how to go on")
			}
		})
	}
}

// Every other status stays a report without a repeat.
func TestAnotherLostStatusIsNotRepeated(t *testing.T) {
	calls := 0
	send, pause := sendStatus, pauseBeforeRetry
	t.Cleanup(func() { sendStatus, pauseBeforeRetry = send, pause })
	sendStatus = func(string) error { calls++; return status.Error(codes.Unavailable, "connection refused") }
	pauseBeforeRetry = func(time.Duration) { t.Error("the install waited for an ordinary status") }
	captureAll(t, func() {
		if err := ProcessInstallCommandsStatusAware(installList("echo STATUS_UPDATE:SYSTEM_PREPARED")); err != nil {
			t.Error(err)
		}
	})
	if calls != 1 {
		t.Errorf("the status was sent %d times, want once", calls)
	}
}
