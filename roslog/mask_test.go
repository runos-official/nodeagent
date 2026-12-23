package roslog

import (
	"bytes"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/url"
	"os"
	"strings"
	"testing"
)

func TestMask(t *testing.T) {
	key := strings.Repeat("Ab3/", 10) + "Ab3="
	hexKey := strings.Repeat("0a1b", 16)
	// Not a key: a block with the form of one.
	keyBlock := string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: []byte("not a key")}))
	keyBody := base64.StdEncoding.EncodeToString([]byte("not a key"))
	for name, tc := range map[string]struct{ in, secret, keep string }{
		"named token":          {"kubeadm join 192.0.2.1:6443 --token abcdef.0123456789abcdef", "0123456789abcdef", "192.0.2.1:6443"},
		"token in plain text":  {"using abcdef.0123456789abcdef now", "abcdef.0123456789abcdef", "now"},
		"certificate key":      {"--control-plane --certificate-key " + hexKey, hexKey, "--control-plane"},
		"certificateKey field": {`certificateKey: "` + hexKey + `"`, hexKey, "certificateKey"},
		"base64 value":         {"echo '" + key + "' > /tmp/value.txt", key, "/tmp/value.txt"},
		"json password":        {`{"user":"a","password":"two words"}`, "two words", `"user":"a"`},
		"bearer":               {"Authorization: Bearer one-two", "one-two", "Authorization"},
		"url user":             {"GET https://me:pass-word@example.com/a", "pass-word", "example.com/a"},
		"private key":          {"x\n" + keyBlock + "y", keyBody, "y"},
		"cut private key":      {"x\n" + keyBlock[:len(keyBlock)-40], keyBody, "x"},
		"typed token":          {"use runos_pat_" + strings.Repeat("Ab3-", 3) + "x." + strings.Repeat("q7R_", 8) + " now", strings.Repeat("q7R_", 8), "runos_pat_"},
		"prefixed token":       {"use rk_" + strings.Repeat("Zx9", 14) + "Q now", strings.Repeat("Zx9", 14), "now"},
		"jwt":                  {"got eyJhbGciOiJ9.eyJzdWIiOiJ9.c2lnbmF0dXJl ok", "eyJzdWIiOiJ9", "ok"},
	} {
		got := Mask(tc.in)
		if strings.Contains(got, tc.secret) || !strings.Contains(got, tc.keep) {
			t.Errorf("%s: Mask(%q) = %q", name, tc.in, got)
		}
	}
	for _, plain := range []string{
		"E: Unable to locate package kubeadm",
		"/usr/share/keyrings/kubernetes/apt/keyring/something/long/path/here",
		"[ERROR Port-6443]: Port 6443 is in use",
		"a_test_name_that_is_long_and_has_only_lower_case_letters_and_1_digit",
	} {
		if got := Mask(plain); got != plain {
			t.Errorf("Mask changed %q to %q", plain, got)
		}
	}
}

type guarded struct{}

func (guarded) Error() string   { return "full text with canary-value" }
func (guarded) LogText() string { return "safe text" }

// The log takes the safe text of an error, also when another error wraps it,
// and cuts the query of a URL.
func TestLoggedErrorsHoldNoSecret(t *testing.T) {
	var buf bytes.Buffer
	original := L
	L = slog.New(slog.NewJSONHandler(&buf, nil))
	t.Cleanup(func() { L = original })

	E("a", fmt.Errorf("wrapped: %w", guarded{}))
	W("b", guarded{})
	Ectx(t.Context(), "c", guarded{})
	Wctx(t.Context(), "d", guarded{})
	E("e", fmt.Errorf("fetch: %w", &url.Error{Op: "Get", URL: "https://me@api.example.com/scripts?t=x&i=canary-value", Err: errors.New("refused")}))
	E("f", errors.New("an ordinary error"))
	E("g", &url.Error{Op: "Get", URL: "https://api.example.com/t/canary-value", Err: errors.New("no route")})
	E("h", &url.Error{Op: "parse", URL: "https://%zz/canary-value", Err: errors.New("bad escape")})
	W("a warning without an error", nil)
	got := buf.String()
	if strings.Contains(got, "canary-value") {
		t.Errorf("the log holds the value:\n%s", got)
	}
	if n := strings.Count(got, "safe text"); n != 4 {
		t.Errorf("safe text in %d lines, want 4:\n%s", n, got)
	}
	for _, want := range []string{"api.example.com/scripts", "refused", "an ordinary error", "no route", "bad escape", "a warning without an error"} {
		if !strings.Contains(got, want) {
			t.Errorf("the log lost %q:\n%s", want, got)
		}
	}
}

type noText struct{ word *string }

func (n *noText) Error() string { return *n.word }

// No call site has to think of the mask: the message, every field, a failure
// block and the installer output go through it.
func TestEveryTextGoesThroughTheMask(t *testing.T) {
	const word = "plain-looking-word"
	secret := "password=" + word
	var buf bytes.Buffer
	original := L
	L = slog.New(slog.NewJSONHandler(&buf, nil))
	t.Cleanup(func() { L = original })

	var missing *noText
	ctx := ContextWithLogFields(t.Context(), map[string]any{"field": secret})
	I("message "+secret, "count", 3)
	W("a", nil, "error", errors.New(secret), "reason", secret)
	Ictx(ctx, "b", "list", []string{"tool", "--token", word}, "flat", []string{"one", "two"})
	E("c", nil, "struct", struct{ Text string }{secret}, slog.Group("group", "inner", secret))
	I("d", "nil pointer", error(missing), "nothing", nil, "channel", make(chan int))

	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, block := os.Stdout, stderr
	os.Stdout, stderr = w, w
	returned := Fail("a step", "cause "+secret, "remedy "+secret)
	InstallInfo(secret)
	InstallSuccess(secret)
	InstallWarning(secret)
	InstallError(secret)
	InstallDebug(secret)
	os.Stdout, stderr = stdout, block
	w.Close()
	printed, _ := io.ReadAll(r)

	got := buf.String() + string(printed) + returned.Error()
	if strings.Contains(got, word) {
		t.Errorf("a text did not go through the mask:\n%s", got)
	}
	for _, want := range []string{`"count":3`, `"flat":["one","two"]`, `"nothing":null`, `"msg":"d"`, "a step", "cause password="} {
		if !strings.Contains(got, want) {
			t.Errorf("the log lost %s:\n%s", want, got)
		}
	}
	if n := strings.Count(buf.String(), `"source":{"function":"roslog.TestEveryTextGoesThroughTheMask"`); n != 4 {
		t.Errorf("the source is right in %d of the calls without a context, want 4:\n%s", n, buf.String())
	}
}
