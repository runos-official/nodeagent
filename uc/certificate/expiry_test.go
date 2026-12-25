package certificate

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/runos-official/nodeagent/backend"
	"github.com/runos-official/nodeagent/l2sec"
	"github.com/runos-official/nodeagent/uc/certstore"
	"github.com/runos-official/nodeagent/uc/csrcert/csrtest"
)

// credsUntil writes a held pair that expires at notAfter.
func credsUntil(t *testing.T, ca *csrtest.CA, notAfter time.Time) certstore.Paths {
	t.Helper()
	dir := t.TempDir()
	p := certstore.Paths{Cert: filepath.Join(dir, "mtls.crt"), Key: filepath.Join(dir, "mtls.key"), CA: filepath.Join(dir, "ca.crt")}
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(k)
	if err != nil {
		t.Fatal(err)
	}
	mustWrite(t, p.Key, string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})), 0o600)
	mustWrite(t, p.Cert, ca.LeafWith(t, k.Public(), csrtest.LeafOptions{DNSNames: []string{"acct-a.example.test"},
		Version: 2, Type: 1, NotBefore: notAfter.Add(-time.Hour), NotAfter: notAfter}), 0o644)
	mustWrite(t, p.CA, ca.PEM, 0o644)
	return p
}

// FCR 2863: no mint call starts after the held certificate expired. The
// result is the refusal of the last call that ran.
func TestNoMintCallAfterExpiry(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want codes.Code
	}{
		{"after a lost answer", status.Error(codes.Unavailable, "connection reset by peer"), codes.Unavailable},
		{"for the clock skew retry", status.Error(codes.FailedPrecondition,
			fmt.Sprintf("mint proof time is outside the 5 minute window; server time %d", time.Now().Unix())), codes.FailedPrecondition},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ca := csrtest.NewCA(t)
			p := credsUntil(t, ca, time.Now().Add(20*time.Second))
			f := &fakeL2{}
			d, e := newDeps(p, f)
			f.respond = func(*l2sec.RegenerateCertificateRequest) (*l2sec.RegenerateCertificateResponse, error) {
				e.advance(21 * time.Second)
				return nil, tc.err
			}
			_, err := renewOnce(context.Background(), d)
			if status.Code(err) != tc.want {
				t.Fatalf("err = %v, want code %s", err, tc.want)
			}
			if f.callCount() != 1 {
				t.Fatalf("mint calls = %d, want only the one before the expiry", f.callCount())
			}
		})
	}
	t.Run("before the first call", func(t *testing.T) {
		ca := csrtest.NewCA(t)
		p := credsUntil(t, ca, time.Now().Add(20*time.Second))
		f := noMint(t)
		d, e := newDeps(p, f)
		dial := d.Dial
		d.Dial = func(ctx context.Context) (MintClient, func(), error) {
			e.advance(21 * time.Second)
			return dial(ctx)
		}
		if _, err := renewOnce(context.Background(), d); !backend.IsCertificateExpired(err) {
			t.Fatalf("err = %v, want the expired certificate", err)
		}
		if f.callCount() != 0 {
			t.Fatalf("mint calls = %d, want 0", f.callCount())
		}
	})
}

// FCR 2867: a slow node log entry does not hold the renewal past its time.
func TestSlowNodeLogDoesNotHoldTheRenewal(t *testing.T) {
	captureLogs(t)
	ca := csrtest.NewCA(t)
	p := currentCreds(t, ca)
	f := &fakeL2{respond: csrNodeward(t, ca, p)}
	d, _ := newDeps(p, f)
	hold, ended := make(chan struct{}), make(chan struct{})
	ctx, cancel := context.WithCancel(context.Background())
	d.NodeLog = func(string, string) error {
		defer close(ended)
		cancel() // the time of the attempt ends while the entry is under way
		<-hold
		return nil
	}
	type result struct {
		res Result
		err error
	}
	got := make(chan result, 1)
	go func() {
		res, err := renewOnce(ctx, d)
		got <- result{res, err}
	}()
	defer func() { close(hold); <-ended }()
	select {
	case r := <-got:
		if r.err != nil || r.res.Status != StatusRenewed || !r.res.NodeLogFailed {
			t.Fatalf("got %+v, %v; want a renewed certificate and a missing node log entry", r.res, r.err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("the renewal waits for the node log entry")
	}
}

// The entry runs beside the renewal, so the guard of the loop does not catch its
// panic. Without its own guard the agent process ends.
func TestAPanicInTheNodeLogKeepsTheRenewedCertificate(t *testing.T) {
	captureLogs(t)
	ca := csrtest.NewCA(t)
	p := currentCreds(t, ca)
	d, _ := newDeps(p, &fakeL2{respond: csrNodeward(t, ca, p)})
	d.NodeLog = func(string, string) error { panic("no connection") }
	res, err := renewOnce(context.Background(), d)
	if err != nil || res.Status != StatusRenewed || !res.NodeLogFailed {
		t.Fatalf("got %+v, %v; want a renewed certificate and a missing node log entry", res, err)
	}
}
