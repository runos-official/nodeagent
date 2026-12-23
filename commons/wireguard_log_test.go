package commons

import (
	"bytes"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/runos-official/nodeagent/roslog"
)

// The VPN resync sets every peer again on each pass. Only a peer that is new
// or changed gives a line at the default log level (FCR 1383).
func TestSetWgPeerLogsOnlyAChange(t *testing.T) {
	bin := t.TempDir()
	calls := filepath.Join(bin, "calls")
	if err := os.WriteFile(filepath.Join(bin, "wg"), []byte("#!/bin/sh\necho \"$@\" >> '"+calls+"'\n[ ! -e '"+bin+"/fail' ]\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	var logs bytes.Buffer
	original := roslog.L
	roslog.L = slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{Level: slog.LevelInfo}))
	t.Cleanup(func() { roslog.L = original })

	key := strings.Repeat("L", 43) + "="
	lines := func() int { return strings.Count(logs.String(), "Setting WireGuard peer") }
	set := func(endpoint string, wantErr bool) {
		t.Helper()
		if err := SetWgPeer(key, "198.51.100.2", endpoint, nil); (err != nil) != wantErr {
			t.Fatalf("SetWgPeer: %v", err)
		}
	}
	want := func(n int, when string) {
		t.Helper()
		if got := lines(); got != n {
			t.Fatalf("%s: %d lines, want %d", when, got, n)
		}
	}

	set("192.0.2.1", false)
	want(1, "a new peer")
	set("192.0.2.1", false)
	set("192.0.2.1", false)
	want(1, "an unchanged peer")
	set("192.0.2.9", false)
	want(2, "a changed endpoint")
	if err := RemoveWgPeer(key); err != nil {
		t.Fatal(err)
	}
	set("192.0.2.9", false)
	want(3, "a peer that was removed")
	if err := os.WriteFile(filepath.Join(bin, "fail"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	set("192.0.2.9", true)
	if err := os.Remove(filepath.Join(bin, "fail")); err != nil {
		t.Fatal(err)
	}
	set("192.0.2.9", false)
	want(4, "the first success after a failure")

	// The log level changes nothing on the interface: every pass runs wg.
	raw, err := os.ReadFile(calls)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Count(string(raw), "persistent-keepalive"); got != 7 {
		t.Errorf("wg set ran %d times, want 7", got)
	}
}
