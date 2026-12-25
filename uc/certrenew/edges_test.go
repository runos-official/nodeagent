package certrenew

import (
	"context"
	"os"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/runos-official/nodeagent/uc/certificate"
	"github.com/runos-official/nodeagent/uc/certpolicy"
)

// FCR 2862: a certificate that ends inside the wait for a stream still gets
// its one late warning, and gets it before it expires.
func TestLateWarningDuringStreamWait(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		logs := captureLogs(t)
		now := time.Now()
		c := newCreds(t, now.Add(110*time.Second-10*time.Minute), now.Add(110*time.Second))
		l := newLoop(c, (&stub{steps: []func(Request) (certificate.Result, error){fails(status.Error(codes.Unavailable, "x"))}}).renew)
		startLoop(t, l)
		time.Sleep(9 * time.Second)
		synctest.Wait()
		if n := len(logs.lines(t, LateMessage)); n != 0 {
			t.Fatalf("%d late warnings with more than a sixth of the life left", n)
		}
		time.Sleep(2 * time.Second)
		synctest.Wait()
		if n := len(logs.lines(t, LateMessage)); n != 1 {
			t.Fatalf("late warnings = %d with 99 s of 10 minutes left, want 1", n)
		}
		time.Sleep(5 * time.Minute)
		synctest.Wait()
		if n := len(logs.lines(t, LateMessage)); n != 1 {
			t.Fatalf("late warnings = %d, want one for each certificate", n)
		}
	})
}

// FCR 2864: a certificate that disappears during a long sleep is reported at
// the next check, and the report ends when the same certificate is back.
func TestUnreadableLeafDuringSleep(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		captureLogs(t)
		now := time.Now()
		c := newCreds(t, now, now.Add(90*24*time.Hour))
		s := &stub{steps: []func(Request) (certificate.Result, error){fails(status.Error(codes.Unavailable, "x"))}}
		l := newLoop(c, s.renew)
		startLoop(t, l)
		synctest.Wait()
		before := c.readState(t)
		if before.LastResult != ResultOK {
			t.Fatalf("first state = %+v", before)
		}
		away := c.paths.Cert + ".away"
		if err := os.Rename(c.paths.Cert, away); err != nil {
			t.Fatal(err)
		}
		time.Sleep(serialCheck + time.Second)
		synctest.Wait()
		if st := c.readState(t); st.LastResult != ResultRefused || st.LastErrorCode != "CERTIFICATE_UNREADABLE" || st.HeldSerial != before.HeldSerial {
			t.Fatalf("state with no certificate file = %+v", st)
		}
		if err := os.Rename(away, c.paths.Cert); err != nil {
			t.Fatal(err)
		}
		time.Sleep(readErrorRetry + time.Second)
		synctest.Wait()
		st := c.readState(t)
		if st.LastResult != ResultOK || st.LastErrorCode != "" || st.HeldSerial != before.HeldSerial || st.NextAttemptAt != before.NextAttemptAt {
			t.Fatalf("state after the file came back = %+v, want %+v", st, before)
		}
		if s.count() != 0 {
			t.Fatalf("%d renewal requests", s.count())
		}
	})
}

// FCR 2866: a stream that comes up at the end of the 2 minute wait still gets
// its settle time.
func TestLateStreamStillSettles(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		captureLogs(t)
		c := dueCreds(t)
		s := &stub{steps: []func(Request) (certificate.Result, error){fails(status.Error(codes.Unavailable, "x"))}}
		l := newLoop(c, s.renew)
		startLoop(t, l)
		time.Sleep(noStreamLimit - time.Second)
		l.NotifyConnected()
		connected := time.Now()
		time.Sleep(settle + time.Second)
		synctest.Wait()
		if s.count() == 0 {
			t.Fatal("no request after the settle time")
		}
		if d := s.times()[0].Sub(connected); d != settle {
			t.Fatalf("request %s after the connect signal, want %s", d, settle)
		}
	})
}

// FCR 2868: after a renewal the state file names the new certificate, also
// when the agent stops during the attempt.
func TestStateNamesTheChildAfterShutdown(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		captureLogs(t)
		c := dueCreds(t)
		parent := c.serial(t)
		f := &fakeNodeward{t: t, c: c, life: time.Hour}
		entered := make(chan struct{})
		l := newLoop(c, func(ctx context.Context, r Request) (certificate.Result, error) {
			close(entered)
			time.Sleep(5 * time.Second)
			return realRenew(c, f)(ctx, r)
		})
		ctx, cancel := context.WithCancel(context.Background())
		l.Start(ctx)
		l.NotifyConnected()
		<-entered
		cancel()
		if !l.Wait(ShutdownWait) {
			t.Fatal("the loop did not end")
		}
		child, err := ReadLeafFile(c.paths.Cert)
		if err != nil || child.Serial == parent {
			t.Fatalf("no new certificate: %v", err)
		}
		due := certpolicy.Evaluate(child.NotBefore, child.NotAfter, testNodeID, time.Now()).DueAt
		st := c.readState(t)
		if st.HeldSerial != child.Serial || st.NotAfter != stamp(child.NotAfter) || st.RenewalDueAt != stamp(due) ||
			st.NextAttemptAt != stamp(due) || st.LastResult != ResultOK || st.Outcome != certificate.StatusRenewed {
			t.Fatalf("state = %+v, want the new certificate %s", st, child.Serial)
		}
	})
}

// FCR 2868: a state write that fails right after a renewal does not lose the
// outcome.
func TestOutcomeSurvivesAFailedStateWrite(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		logs := captureLogs(t)
		c := dueCreds(t)
		dir := strings.TrimSuffix(c.state, "/certificate-renewal.json")
		f := &fakeNodeward{t: t, c: c, life: time.Hour}
		l := newLoop(c, func(ctx context.Context, r Request) (certificate.Result, error) {
			res, err := realRenew(c, f)(ctx, r)
			// A file in the place of the directory makes each write fail.
			if e := os.RemoveAll(dir); e != nil {
				t.Error(e)
			}
			mustWrite(t, dir, nil, 0o600)
			return res, err
		})
		startLoop(t, l)
		l.NotifyConnected()
		time.Sleep(settle + time.Second)
		synctest.Wait()
		if len(logs.lines(t, StateWriteMessage)) == 0 {
			t.Fatal("no state write failed")
		}
		if err := os.Remove(dir); err != nil {
			t.Fatal(err)
		}
		// A connection change does not wake a loop that sleeps; the next
		// write comes when the certificate did not read and is back.
		away := c.paths.Cert + ".away"
		if err := os.Rename(c.paths.Cert, away); err != nil {
			t.Fatal(err)
		}
		time.Sleep(serialCheck + time.Second)
		if err := os.Rename(away, c.paths.Cert); err != nil {
			t.Fatal(err)
		}
		time.Sleep(readErrorRetry + time.Second)
		synctest.Wait()
		if st := c.readState(t); st.LastResult != ResultOK || st.Outcome != certificate.StatusRenewed {
			t.Fatalf("state = %+v, want the outcome of the renewal", st)
		}
	})
}
