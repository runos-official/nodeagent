package roslog

import (
	"bytes"
	"io/fs"
	"path/filepath"
	"strings"
	"testing"
)

// A command that an ordinary user runs has no access to the log file. That is
// expected, so it prints nothing about the log and no routine log lines.
func TestOpenLogWriterWithoutRootIsQuiet(t *testing.T) {
	denied := &fs.PathError{Op: "open", Path: logFilePath, Err: fs.ErrPermission}
	for _, tc := range []struct {
		name  string
		uid   int
		err   error
		quiet bool
	}{
		{"an ordinary user", 1000, denied, true},
		{"root", 0, denied, false},
		{"another failure", 1000, &fs.PathError{Op: "open", Path: logFilePath, Err: fs.ErrInvalid}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var terminal bytes.Buffer
			w, quiet := openLogWriter(logFilePath, tc.uid, &terminal, func(string) (*reopenWriter, error) { return nil, tc.err })
			if quiet != tc.quiet {
				t.Errorf("quiet = %v, want %v", quiet, tc.quiet)
			}
			if got := strings.Contains(terminal.String(), "Failed to open log file"); got == tc.quiet {
				t.Errorf("terminal output = %q", terminal.String())
			}
			if w == nil || w.owned {
				t.Fatalf("writer = %+v, want standard error", w)
			}
		})
	}
}

func TestOpenLogWriterOpensTheFile(t *testing.T) {
	var terminal bytes.Buffer
	w, quiet := openLogWriter(filepath.Join(t.TempDir(), "logs", "runos.log"), 1000, &terminal, newReopenWriter)
	defer w.Close()
	if !w.owned || quiet || terminal.Len() != 0 {
		t.Fatalf("owned %v, quiet %v, output %q", w.owned, quiet, terminal.String())
	}
}
