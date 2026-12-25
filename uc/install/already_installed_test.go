package install

import (
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// Nodeward gives no install list to a node that was ready once. That is the
// answer for a running node, so the agent asks once and does not report the
// install as failed: the report would replace the status of the running node.
func TestFetchAcceptsThatTheNodeIsAlreadyInstalled(t *testing.T) {
	reports := stubInstallErrorReport(t)
	f := &scriptedFetch{errs: []error{status.Error(codes.FailedPrecondition, "NODE_ALREADY_INSTALLED: the reason of Nodeward")}}
	waits := 0
	res, err := fetchInstallCommands(f.fetch, newFetchRetryBackoff(), func(time.Duration) { waits++ })
	if res != nil || err == nil || !strings.Contains(err.Error(), "the reason of Nodeward") {
		t.Fatalf("got %v, %v; want the refusal", res, err)
	}
	if f.calls != 1 || waits != 0 || *reports != 0 {
		t.Errorf("calls %d, waits %d, failure reports %d; want 1, 0, 0", f.calls, waits, *reports)
	}
}
