package backend

import (
	"net"
	"testing"
	"time"
)

// FCR 2863: a dial under way ends when the held certificate expires, with the
// expired error, and not at its own later limit.
func TestDialEndsWhenTheCertificateExpires(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := portOf(t, l)
	l.Close()
	usePort(t, port)
	captureBackendLog(t)

	ca := newT50CA(t, "agent CA")
	// A certificate holds whole seconds, so this leaf has 2 to 3 seconds left.
	notAfter := time.Now().Add(3 * time.Second).Truncate(time.Second)
	useHeldPair(t, ca.clientLeaf(t, notAfter.Add(-time.Hour), notAfter), ca)
	useDialLimit(t, 15*time.Second)

	_, _, _, conn, err := NodewardL2Sec()
	if conn != nil {
		conn.Close()
	}
	if !IsCertificateExpired(err) {
		t.Fatalf("err = %v, want CertificateExpiredError", err)
	}
	if late := time.Since(notAfter); late > 5*time.Second {
		t.Fatalf("the dial ended %s after the expiry", late)
	}
}
