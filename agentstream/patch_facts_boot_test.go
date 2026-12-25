package agentstream

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/runos-official/nodeagent/uc/patchfacts"
)

// The first scheduled report can come 15 minutes after the agent start. After a
// boot that is too late: until then the last report before the boot stands, and
// it can say that a reboot is pending.
func TestStartedReporterReportsSoonAfterABoot(t *testing.T) {
	for _, tc := range []struct {
		name   string
		uptime func() (time.Duration, error)
		soon   bool
	}{
		{"just booted", func() (time.Duration, error) { return 40 * time.Second, nil }, true},
		{"agent restart on a node that runs for days", func() (time.Duration, error) { return 72 * time.Hour, nil }, false},
		{"uptime unknown", func() (time.Duration, error) { return 0, errors.New("no file") }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			collected, sent := make(chan patchfacts.Options, 8), make(chan struct{}, 8)
			reporter := newPatchFactsReporter(
				patchFactsCollectorFunc(func(opts patchfacts.Options) (patchfacts.Record, error) {
					collected <- opts
					return patchfacts.Record{}, nil
				}),
				func(context.Context, patchfacts.Record) patchFactsSendResult {
					sent <- struct{}{}
					return patchFactsSendResult{kind: patchFactsAccepted}
				},
				time.After,
			)
			reporter.uptime = tc.uptime
			ctx, cancel := context.WithCancel(context.Background())
			done := startPatchFactsReporter(ctx, reporter, time.Hour, filepath.Join(t.TempDir(), "node-patch-facts.pending"), uint32(os.Getuid()))
			defer func() { cancel(); <-done }()

			if !tc.soon {
				select {
				case <-collected:
					t.Fatal("the reporter did not wait for its first scheduled pass")
				case <-time.After(1500 * time.Millisecond):
				}
				return
			}
			select {
			case <-sent:
			case <-time.After(10 * time.Second):
				t.Fatal("no report soon after the boot")
			}
			if opts := <-collected; opts.SlowPass {
				t.Error("the report after a boot refreshes the package metadata, want only a read")
			}
		})
	}
}

func TestNodePatchFactsReporterReadsTheUptime(t *testing.T) {
	if newNodePatchFactsReporter().uptime == nil {
		t.Fatal("the daemon reporter does not read the uptime")
	}
	for text, want := range map[string]time.Duration{"40.25 100.00\n": 40250 * time.Millisecond, "259200.00 1.0\n": 72 * time.Hour} {
		if got, err := parseUptime([]byte(text)); err != nil || got != want {
			t.Errorf("parseUptime(%q) = %v, %v; want %v", text, got, err, want)
		}
	}
	for _, text := range []string{"", "\n", "soon 1\n", "-3 1\n"} {
		if got, err := parseUptime([]byte(text)); err == nil {
			t.Errorf("parseUptime(%q) = %v, want an error", text, got)
		}
	}
}
