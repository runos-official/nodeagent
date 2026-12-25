package agent

import (
	"context"
	"path/filepath"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/runos-official/nodeagent/l2sec"
	"github.com/runos-official/nodeagent/uc/certificate"
	"github.com/runos-official/nodeagent/uc/certrenew"
)

// FCR 2866: the renewal loop hears the end of the stream at once, also while
// the startup work of the connection still runs.
func TestStreamEndDuringStartupReachesTheRenewalLoop(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		useNID(t, testNID)
		captureSafeLog(t)
		stream := newOpenStream()
		savedDial, savedSync, savedLog, savedSvc := dialNodeward, vpnSync, addNodelog, connServices
		t.Cleanup(func() {
			dialNodeward, vpnSync, addNodelog, connServices = savedDial, savedSync, savedLog, savedSvc
		})
		dialNodeward = func() (l2sec.NodewardClient, func(), error) { return streamClient{s: stream}, func() {}, nil }
		syncing := make(chan struct{})
		vpnSync = func() (int, error) {
			close(syncing)
			time.Sleep(time.Minute)
			return 0, nil
		}
		addNodelog = func(int, string, string) error { return nil }
		idle := func(ctx context.Context) chan struct{} {
			ch := make(chan struct{})
			go func() { <-ctx.Done(); close(ch) }()
			return ch
		}
		connServices.haproxy = func(ctx context.Context) <-chan struct{} { return idle(ctx) }
		connServices.heartbeat = idle
		connServices.patchFacts = idle

		// The certificate is due at once.
		now := time.Now()
		leaf := certrenew.Leaf{NotBefore: now.Add(-50 * time.Minute), NotAfter: now.Add(10 * time.Minute), Serial: "a1"}
		var requests atomic.Int64
		renewal := certrenew.New(certrenew.Deps{
			Renew: func(context.Context, certrenew.Request) (certificate.Result, error) {
				requests.Add(1)
				return certificate.Result{Status: certificate.StatusAlreadyRenewed, Serial: leaf.Serial, NotAfter: leaf.NotAfter}, nil
			},
			ReadLeaf:  func() (certrenew.Leaf, error) { return leaf, nil },
			NodeID:    testNID,
			StatePath: filepath.Join(t.TempDir(), "state.json"),
		})
		ctx, cancel := context.WithCancel(context.Background())
		renewal.Start(ctx)
		done := make(chan struct{})
		go func() {
			defer close(done)
			runConnection(ctx, renewal)
		}()
		defer func() {
			cancel()
			<-done
			renewal.Wait(time.Hour)
		}()

		<-syncing
		time.Sleep(2 * time.Second)
		stream.end()
		time.Sleep(30 * time.Second)
		synctest.Wait()
		if n := requests.Load(); n != 0 {
			t.Fatalf("%d renewal requests on a stream that ended before its settle time", n)
		}
	})
}
