package agentstream

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/runos-official/nodeagent/uc/installstate"
	"github.com/runos-official/nodeagent/uc/patchfacts"
)

// holdRig is a running reporter over a fake collector and a fake send, with a
// hand-driven install watcher.
type holdRig struct {
	t        *testing.T
	reporter *patchFactsReporter

	mu          sync.Mutex
	collections []patchfacts.Options
	sent        []string
	collectErr  error
	sendResults []patchFactsSendResult

	running  atomic.Bool
	factsErr atomic.Pointer[error]
	ticks    chan time.Time
	retry    chan time.Time
}

func newHoldRig(t *testing.T) *holdRig {
	t.Helper()
	g := &holdRig{t: t, ticks: make(chan time.Time), retry: make(chan time.Time)}
	g.reporter = newPatchFactsReporter(
		patchFactsCollectorFunc(func(opts patchfacts.Options) (patchfacts.Record, error) {
			g.mu.Lock()
			defer g.mu.Unlock()
			if err := g.collectErr; err != nil {
				g.collectErr = nil
				return patchfacts.Record{}, err
			}
			g.collections = append(g.collections, opts)
			return patchfacts.Record{RunningKernel: "collected"}, nil
		}),
		func(_ context.Context, rec patchfacts.Record) patchFactsSendResult {
			g.mu.Lock()
			defer g.mu.Unlock()
			g.sent = append(g.sent, rec.RunningKernel)
			if len(g.sendResults) > 0 {
				r := g.sendResults[0]
				g.sendResults = g.sendResults[1:]
				return r
			}
			return patchFactsSendResult{kind: patchFactsAccepted}
		},
		func(time.Duration) <-chan time.Time { return g.retry },
	)
	g.reporter.installRunning = func() (bool, error) {
		if err := g.factsErr.Load(); err != nil {
			return false, *err
		}
		return g.running.Load(), nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); g.reporter.run(ctx) }()
	go func() { defer wg.Done(); g.reporter.watchInstall(ctx, g.ticks) }()
	t.Cleanup(func() { cancel(); wg.Wait() })
	return g
}

// tick drives the watcher and returns once it handled the first of two ticks.
func (g *holdRig) tick() {
	g.t.Helper()
	for range 2 {
		select {
		case g.ticks <- time.Now():
		case <-time.After(time.Second):
			g.t.Fatal("the install watcher does not read its ticks")
		}
	}
}

func (g *holdRig) counts() (int, int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return len(g.collections), len(g.sent)
}

// settle waits for the wanted counts and then proves that they stay.
func (g *holdRig) settle(collections, sends int) {
	g.t.Helper()
	deadline := time.Now().Add(time.Second)
	for {
		c, s := g.counts()
		if c == collections && s == sends {
			break
		}
		if time.Now().After(deadline) {
			g.t.Fatalf("collections = %d and sends = %d, want %d and %d", c, s, collections, sends)
		}
		time.Sleep(time.Millisecond)
	}
	time.Sleep(20 * time.Millisecond)
	if c, s := g.counts(); c != collections || s != sends {
		g.t.Fatalf("collections = %d and sends = %d, want them to stay %d and %d", c, s, collections, sends)
	}
}

// While an install runs, no trigger, trigger file or scheduled tick collects
// or sends. One record follows the end, and a held scheduled report keeps its
// slow pass.
func TestNoPatchFactsRecordDuringAnInstall(t *testing.T) {
	g := newHoldRig(t)
	g.running.Store(true)

	if err := g.reporter.trigger(patchfacts.Options{}); err != nil {
		t.Fatalf("trigger: %v", err)
	}
	marker := filepath.Join(t.TempDir(), "node-patch-facts.pending")
	uid := uint32(os.Getuid())
	if err := writePatchFactsInstallTrigger(marker, uid); err != nil {
		t.Fatal(err)
	}
	if err := consumePatchFactsInstallTriggers(marker, uid, g.reporter); err != nil {
		t.Fatal(err)
	}
	if left, _ := os.ReadDir(filepath.Dir(marker)); len(left) != 0 {
		t.Errorf("the trigger file was not consumed: %v", left)
	}
	first := make(chan time.Time)
	scheduleCtx, stop := context.WithCancel(context.Background())
	defer stop()
	go runPatchFactsSchedule(scheduleCtx, g.reporter, first, make(chan time.Time))
	first <- time.Now()
	g.tick()
	g.settle(0, 0)

	g.running.Store(false)
	g.tick()
	g.settle(1, 1)
	if !g.collections[0].SlowPass {
		t.Error("the held scheduled report lost its slow pass")
	}
	g.tick()
	g.settle(1, 1)

	// A later report is sent as before.
	if err := g.reporter.trigger(patchfacts.Options{}); err != nil {
		t.Fatal(err)
	}
	g.settle(2, 2)
	g.tick()
	g.settle(2, 2)
}

// An install that nothing triggered during still gives one record at its end.
func TestOneRecordFollowsAnInstallWithNoTrigger(t *testing.T) {
	g := newHoldRig(t)
	g.tick()
	g.settle(0, 0)
	g.running.Store(true)
	g.tick()
	g.settle(0, 0)
	g.running.Store(false)
	g.tick()
	g.settle(1, 1)
	if g.collections[0].SlowPass {
		t.Error("the report after an install used a slow pass that nothing asked for")
	}
}

// A trigger during an install that ends before the watcher ever saw it is not
// lost.
func TestATriggerHeldByAShortInstallIsSent(t *testing.T) {
	g := newHoldRig(t)
	g.running.Store(true)
	if err := g.reporter.trigger(patchfacts.Options{}); err != nil {
		t.Fatal(err)
	}
	g.running.Store(false)
	g.tick()
	g.settle(1, 1)
}

// A record that was collected before the install started is not sent during
// the install, also not as a retry.
func TestAPendingRecordIsNotSentDuringAnInstall(t *testing.T) {
	g := newHoldRig(t)
	g.sendResults = []patchFactsSendResult{{kind: patchFactsRetry, err: errors.New("temporary")}}
	if err := g.reporter.trigger(patchfacts.Options{}); err != nil {
		t.Fatal(err)
	}
	g.settle(1, 1)
	g.running.Store(true)
	select {
	case g.retry <- time.Now():
	case <-time.After(time.Second):
		t.Fatal("the reporter does not wait for its retry")
	}
	g.settle(1, 1)
	if n := g.reporter.pending(); n != 0 {
		t.Errorf("pending = %d, want the old record dropped", n)
	}
	g.running.Store(false)
	g.tick()
	g.settle(2, 2)

	// The same for a record that is pending before its first send.
	g.running.Store(true)
	g.reporter.mailbox.replace(patchfacts.Record{RunningKernel: "before the install"})
	g.reporter.wake <- struct{}{}
	g.settle(2, 2)
	g.running.Store(false)
	g.tick()
	g.settle(3, 3)
	if g.sent[2] != "collected" {
		t.Errorf("sent %q, want a record collected after the install", g.sent[2])
	}
}

// A collection that fails after the install is repeated at the next tick.
func TestAFailedCollectionAfterAnInstallIsRepeated(t *testing.T) {
	g := newHoldRig(t)
	g.running.Store(true)
	g.tick()
	g.collectErr = errors.New("no record")
	g.running.Store(false)
	g.tick()
	g.tick()
	g.settle(1, 1)
}

// A fact that cannot be read does not stop the reports.
func TestAnUnreadableInstallFactDoesNotStopReports(t *testing.T) {
	g := newHoldRig(t)
	err := errors.New("is a symbolic link")
	g.factsErr.Store(&err)
	if err := g.reporter.trigger(patchfacts.Options{}); err != nil {
		t.Fatal(err)
	}
	g.settle(1, 1)
	g.tick()
	g.settle(1, 1)
}

// The reporter of the daemon starts its install watcher before the first
// scheduled report, over the real install lock. One record follows a failed
// install and one a successful install.
func TestStartedReporterHoldsForARealInstall(t *testing.T) {
	dir := t.TempDir()
	store := installstate.Store{LockPath: filepath.Join(dir, "install.lock"), IncompletePath: filepath.Join(dir, "incomplete")}
	var mu sync.Mutex
	sends := 0
	reporter := newPatchFactsReporter(
		patchFactsCollectorFunc(func(patchfacts.Options) (patchfacts.Record, error) {
			return patchfacts.Record{}, nil
		}),
		func(context.Context, patchfacts.Record) patchFactsSendResult {
			mu.Lock()
			defer mu.Unlock()
			sends++
			return patchFactsSendResult{kind: patchFactsAccepted}
		},
		time.After,
	)
	reporter.installRunning = store.Running
	count := func() int { mu.Lock(); defer mu.Unlock(); return sends }

	ctx, cancel := context.WithCancel(context.Background())
	done := startPatchFactsReporter(ctx, reporter, time.Hour, filepath.Join(dir, "node-patch-facts.pending"), uint32(os.Getuid()))
	defer func() { cancel(); <-done }()

	for i, succeeds := range []bool{false, true} {
		session, err := store.Begin(context.Background(), func(context.Context) error { return nil })
		if err != nil {
			t.Fatal(err)
		}
		if err := session.MarkChanging("1", "runos install"); err != nil {
			t.Fatal(err)
		}
		reporter.triggerInBackground(patchfacts.Options{})
		time.Sleep(2500 * time.Millisecond)
		if got := count(); got != i {
			t.Fatalf("sends during install %d = %d, want %d", i+1, got, i)
		}
		if succeeds {
			if err := session.Complete(); err != nil {
				t.Fatal(err)
			}
		}
		session.End()
		deadline := time.Now().Add(5 * time.Second)
		for count() == i && time.Now().Before(deadline) {
			time.Sleep(20 * time.Millisecond)
		}
		time.Sleep(1500 * time.Millisecond)
		if got := count(); got != i+1 {
			t.Fatalf("sends after install %d = %d, want %d", i+1, got, i+1)
		}
	}
}

// The reporter of the machine reads the real install lock.
func TestNodePatchFactsReporterReadsTheInstallLock(t *testing.T) {
	if newNodePatchFactsReporter().installRunning == nil {
		t.Fatal("the daemon reporter does not read the install fact")
	}
}

// A marker that a local command writes after the daemon start, but before the
// first scheduled report, gives a report within seconds (FCR 3057, FCR 2010).
func TestStartedReporterReadsAMarkerBeforeTheFirstPass(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "node-patch-facts.pending")
	uid := uint32(os.Getuid())
	collected := make(chan patchfacts.Options, 8)
	reporter := newPatchFactsReporter(
		patchFactsCollectorFunc(func(opts patchfacts.Options) (patchfacts.Record, error) {
			collected <- opts
			return patchfacts.Record{}, nil
		}),
		func(context.Context, patchfacts.Record) patchFactsSendResult {
			return patchFactsSendResult{kind: patchFactsAccepted}
		},
		time.After,
	)

	ctx, cancel := context.WithCancel(context.Background())
	done := startPatchFactsReporter(ctx, reporter, time.Hour, marker, uid)
	defer func() { cancel(); <-done }()

	select {
	case <-collected:
		t.Fatal("the reporter collected with no marker and before its first pass")
	case <-time.After(1500 * time.Millisecond):
	}
	if err := writePatchFactsInstallTrigger(marker, uid); err != nil {
		t.Fatal(err)
	}
	select {
	case opts := <-collected:
		if opts.SlowPass {
			t.Error("the marker started a scheduled pass, want an immediate one")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the marker waits for the first scheduled pass")
	}
}
