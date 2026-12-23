package certificate

import (
	"context"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/runos-official/nodeagent/l2sec"
	"github.com/runos-official/nodeagent/uc/csrcert"
	"github.com/runos-official/nodeagent/uc/csrcert/csrtest"
	"github.com/runos-official/nodeagent/uc/registernode"
)

// TestRegistrationWaitsForRenewal (FCR 2857): a registration that comes during a
// renewal waits for it and then stays on disk, and a renewal that starts after
// the registration uses the new certificate or does not mint.
func TestRegistrationWaitsForRenewal(t *testing.T) {
	ca := csrtest.NewCA(t)
	p := currentCreds(t, ca)
	parentSerial := serialOf(t, readLive(t, p).CertPEM)
	sign := csrNodeward(t, ca, p)
	inMint, proceed := make(chan struct{}), make(chan struct{})
	var once sync.Once
	f := &fakeL2{respond: func(in *l2sec.RegenerateCertificateRequest) (*l2sec.RegenerateCertificateResponse, error) {
		once.Do(func() { close(inMint) })
		<-proceed
		return sign(in)
	}}

	type outcome struct {
		res Result
		err error
	}
	renewed := make(chan outcome, 1)
	go func() {
		d, _ := newDeps(p, f)
		res, err := renewOnce(context.Background(), d)
		renewed <- outcome{res, err}
	}()
	<-inMint // the renewal holds the lock and waits for Nodeward

	keyPEM, certPEM := ca.LegacyPair(t)
	registered := make(chan error, 1)
	go func() {
		_, err := registernode.StoreCredentials(nil,
			csrcert.Response{PrivateKey: keyPEM, PublicKey: certPEM, CACertPEM: ca.PEM},
			registernode.CredPaths{Cert: p.Cert, Key: p.Key, CA: p.CA})
		registered <- err
	}()
	select {
	case err := <-registered:
		t.Errorf("the registration did not wait for the renewal (error %v)", err)
		registered <- err
	case <-time.After(300 * time.Millisecond):
	}
	close(proceed)

	first := <-renewed
	if first.err != nil || first.res.Status != StatusRenewed {
		t.Fatalf("renewal = %+v, %v; want renewed", first.res, first.err)
	}
	if err := <-registered; err != nil {
		t.Fatal(err)
	}
	newSerial := serialOf(t, []byte(certPEM))
	if got := serialOf(t, readLive(t, p).CertPEM); got != newSerial {
		t.Fatalf("live serial = %s, want the registration %s (renewal %s) in %s", got, newSerial, first.res.Serial, filepath.Dir(p.Cert))
	}

	// A renewal that was decided for a certificate from before the registration.
	for _, stale := range []string{parentSerial, first.res.Serial} {
		n := noMint(t)
		d, _ := newDeps(p, n)
		d.ExpectedSerial = stale
		res, err := renewOnce(context.Background(), d)
		if err != nil || res.Status != StatusAlreadyRenewed || res.Serial != newSerial || n.callCount() != 0 {
			t.Fatalf("renewal for %s = %+v, %v after %d mints; want already_renewed with the new serial and no mint", stale, res, err, n.callCount())
		}
	}

	// A renewal that was decided for the new certificate replaces it.
	g := &fakeL2{respond: csrNodeward(t, ca, p)}
	d, _ := newDeps(p, g)
	d.ExpectedSerial = newSerial
	res, err := renewOnce(context.Background(), d)
	if err != nil || res.Status != StatusRenewed || g.callCount() != 1 {
		t.Fatalf("renewal after the registration = %+v, %v after %d mints; want renewed and one mint", res, err, g.callCount())
	}
}
