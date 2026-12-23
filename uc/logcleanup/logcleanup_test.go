package logcleanup

import (
	"bytes"
	"compress/gzip"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const marker = "plain-looking-marker"

// oldLog is a log with records and with program output between them.
func oldLog(t *testing.T) string {
	t.Helper()
	var buf bytes.Buffer
	l := slog.New(slog.NewJSONHandler(&buf, nil))
	l.Info("Handling instruction", "type", "SOME_TYPE", "tag", "tag-1")
	l.Info("a command", "command", "tool "+marker, "attempt", 2)
	l.Info("a list", "args", []string{"tool", marker}, "after", "kept-after-list")
	l.Error("a refusal", "error", "failed: exit status 1\ndetails: \"quoted\" "+marker, "type", "OTHER_TYPE")
	l.Error("an address", "error", `Get "https://api.example.com/x?y=`+marker+`": refused`)
	l.Error("a document", "error", `cannot apply {"a":"`+marker+`"}`)
	l.Error("an ordinary failure", "error", "context deadline exceeded")
	buf.WriteString("a program printed " + marker + "\n")
	buf.WriteString(`{"a":"` + marker + `"}` + "\n")
	buf.WriteString("text with no line end " + marker)
	l.Info("a record on the same line")
	l.Info("a peer", "pubKey", publicKey)
	l.Info("the last record", "count", 3)
	buf.WriteString("cut record " + marker)
	return buf.String()
}

// publicKey has the form of a WireGuard key.
var publicKey = strings.Repeat("Ab3/", 10) + "Ab3="

var kept = []string{`"pubKey":"` + publicKey + `"`, `"type":"SOME_TYPE"`, `"tag":"tag-1"`, `"attempt":2`, `"after":"kept-after-list"`, `"type":"OTHER_TYPE"`,
	`"error":"context deadline exceeded"`, `"msg":"a refusal"`, `"msg":"the last record"`, `"count":3`}

func check(t *testing.T, name, before, after string) {
	t.Helper()
	if strings.Contains(after, marker) {
		t.Errorf("%s still holds the value:\n%s", name, after)
	}
	for _, k := range kept {
		if !strings.Contains(after, k) {
			t.Errorf("%s lost %s:\n%s", name, k, after)
		}
	}
	if len(after) != len(before) || strings.Count(after, "\n") != strings.Count(before, "\n") {
		t.Errorf("%s: %d bytes and %d lines, want %d and %d", name, len(after), strings.Count(after, "\n"), len(before), strings.Count(before, "\n"))
	}
}

func pack(t *testing.T, text string) []byte {
	t.Helper()
	var buf bytes.Buffer
	w := gzip.NewWriter(&buf)
	_, _ = w.Write([]byte(text))
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func read(t *testing.T, path string) string {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var r io.Reader = f
	if strings.HasSuffix(path, ".gz") {
		if r, err = gzip.NewReader(f); err != nil {
			t.Fatal(err)
		}
	}
	b, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func write(t *testing.T, path string, data []byte, mode os.FileMode) {
	t.Helper()
	if err := os.WriteFile(path, data, mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
}

func TestRunCleansTheLogAndItsRotatedFilesOnce(t *testing.T) {
	dir := t.TempDir()
	log, done := filepath.Join(dir, "runos.log"), filepath.Join(dir, "state", "done")
	text := oldLog(t)
	write(t, log, []byte(text), 0o600)
	write(t, log+".1", []byte(text), 0o640)
	write(t, log+".2.gz", pack(t, text), 0o640)
	write(t, log+"-20300101.gz", pack(t, text), 0o600)
	write(t, filepath.Join(dir, "other.log"), []byte(text), 0o600)
	write(t, filepath.Join(dir, tempPrefix+"old"), []byte("left by a stopped run"), 0o600)
	old := time.Now().Add(-50 * time.Hour).Truncate(time.Second)
	if err := os.Chtimes(log+".2.gz", old, old); err != nil {
		t.Fatal(err)
	}
	inode, _ := os.Stat(log)

	// The service keeps the log open and appends to it.
	service, err := os.OpenFile(log, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer service.Close()

	if ran, err := Run(log, done); err != nil || !ran {
		t.Fatalf("Run = %v, %v", ran, err)
	}
	for _, path := range []string{log, log + ".1", log + ".2.gz", log + "-20300101.gz"} {
		check(t, filepath.Base(path), text, read(t, path))
	}
	for path, mode := range map[string]os.FileMode{log: 0o600, log + ".1": 0o640, log + ".2.gz": 0o640} {
		if info, err := os.Stat(path); err != nil || info.Mode().Perm() != mode {
			t.Errorf("%s: mode %v, want %v (%v)", filepath.Base(path), info.Mode(), mode, err)
		}
	}
	if info, _ := os.Stat(log + ".2.gz"); !info.ModTime().Equal(old) {
		t.Errorf("the compressed file has the time %v, want %v", info.ModTime(), old)
	}
	if info, _ := os.Stat(log); !os.SameFile(info, inode) {
		t.Error("the live log is another file now, so the service writes to a deleted one")
	}
	if got := read(t, filepath.Join(dir, "other.log")); got != text {
		t.Error("a file that is not the agent log changed")
	}
	if left, _ := filepath.Glob(filepath.Join(dir, tempPrefix+"*")); len(left) != 0 {
		t.Errorf("temporary files stay: %v", left)
	}

	// The second start leaves the log alone.
	if _, err := service.WriteString("\nprinted by this version\n"); err != nil {
		t.Fatal(err)
	}
	if ran, err := Run(log, done); err != nil || ran {
		t.Fatalf("second Run = %v, %v; want nothing to do", ran, err)
	}
	if !strings.HasSuffix(read(t, log), "\nprinted by this version\n") {
		t.Error("the second start changed the log")
	}
}

func TestRunRefusesAFileThatIsNotItsOwn(t *testing.T) {
	for name, plant := range map[string]func(target, path string) error{"symlink": os.Symlink, "hard link": os.Link} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			log, target := filepath.Join(dir, "runos.log"), filepath.Join(t.TempDir(), "important")
			write(t, target, []byte("not a log\n"), 0o600)
			text := oldLog(t)
			write(t, log, []byte(text), 0o600)
			if err := plant(target, log+".1"); err != nil {
				t.Skip(err)
			}
			if ran, err := Run(log, filepath.Join(dir, "done")); err == nil || ran {
				t.Errorf("Run = %v, %v; want an error", ran, err)
			}
			if got := read(t, target); got != "not a log\n" {
				t.Errorf("the target of the link changed to %q", got)
			}
			// The other files are clean, and the next start tries again.
			check(t, "runos.log", text, read(t, log))
			if _, err := os.Stat(filepath.Join(dir, "done")); err == nil {
				t.Error("the run is noted as done")
			}
		})
	}
}

func TestADamagedCompressedFileStaysAndTheRunIsNotDone(t *testing.T) {
	dir := t.TempDir()
	log := filepath.Join(dir, "runos.log")
	write(t, log, nil, 0o600)
	whole := pack(t, oldLog(t))
	cut := whole[:len(whole)/2]
	write(t, log+".2.gz", cut, 0o600)
	if ran, err := Run(log, filepath.Join(dir, "done")); err == nil || ran {
		t.Errorf("Run = %v, %v; want an error", ran, err)
	}
	if got, _ := os.ReadFile(log + ".2.gz"); !bytes.Equal(got, cut) {
		t.Error("the damaged file changed")
	}
	if left, _ := filepath.Glob(filepath.Join(dir, tempPrefix+"*")); len(left) != 0 {
		t.Errorf("temporary files stay: %v", left)
	}
}

func TestNoLogIsNoError(t *testing.T) {
	dir := t.TempDir()
	if ran, err := Run(filepath.Join(dir, "runos.log"), filepath.Join(dir, "done")); err != nil || !ran {
		t.Errorf("Run = %v, %v", ran, err)
	}
}

// A line that is longer than the read buffer is blanked in pieces, and the
// lines after it are read as usual.
func TestALineLongerThanTheBuffer(t *testing.T) {
	long := `{"time":"x","msg":"` + strings.Repeat("a", maxLine) + marker + `"}` + "\n"
	text := long + oldLog(t)
	dir := t.TempDir()
	log := filepath.Join(dir, "runos.log")
	write(t, log, []byte(text), 0o600)
	if _, err := Run(log, filepath.Join(dir, "done")); err != nil {
		t.Fatal(err)
	}
	got := read(t, log)
	check(t, "runos.log", text, got)
	if strings.Trim(got[:len(long)], "*") != "\n" {
		t.Error("the long line is not blank")
	}
}
