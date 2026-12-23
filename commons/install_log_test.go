package commons

import (
	"bytes"
	"io"
	"log/slog"
	"os"
	"strings"
	"testing"

	"github.com/runos-official/nodeagent/l2sec"
	"github.com/runos-official/nodeagent/roslog"
)

// captureAll returns the log lines and all text on stdout and stderr: the
// installer writes both streams into the agent log.
func captureAll(t *testing.T, run func()) string {
	t.Helper()
	var lines bytes.Buffer
	logger, stdout, stderr := roslog.L, os.Stdout, os.Stderr
	roslog.L = slog.New(slog.NewJSONHandler(&lines, &slog.HandlerOptions{Level: slog.LevelDebug}))
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout, os.Stderr = w, w
	streams := make(chan []byte, 1)
	go func() { b, _ := io.ReadAll(r); streams <- b }()
	func() {
		defer func() { roslog.L, os.Stdout, os.Stderr = logger, stdout, stderr; w.Close() }()
		run()
	}()
	return lines.String() + string(<-streams)
}

// The agent log names the program, the step and the sizes of an install command.
func TestInstallCommandsLogNamesAndSizes(t *testing.T) {
	const plain = "plain-looking-canary"
	base64Value := strings.Repeat("Ab3/", 10) + "Ab3="
	hexValue := strings.Repeat("0a1b", 16)
	tokenValue := "abcdef." + strings.Repeat("0a1b", 4)
	secrets := []string{plain, base64Value, hexValue, tokenValue}
	target := t.TempDir() + "/key.txt"

	good := []*l2sec.InstallCommandList_InstallCommand{
		{Command: "echo '" + base64Value + "' > " + target},
		{Command: `echo '  field: "` + hexValue + `"' > ` + target},
		{Command: "echo 'some words " + tokenValue + " " + plain + "'"},
		{Command: "WORD=" + plain + " true"},
	}
	var err error
	got := captureAll(t, func() { err = ProcessInstallCommandsStatusAware(&l2sec.InstallCommandList{Commands: good}) })
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range secrets {
		if strings.Contains(got, s) {
			t.Errorf("the log of a good install holds %q:\n%s", s, got)
		}
	}
	for _, want := range []string{`"step":4`, `"steps":4`, `"program":"echo"`, `"program":"shell"`, "commandBytes", "outputBytes"} {
		if !strings.Contains(got, want) {
			t.Errorf("the log does not hold %s:\n%s", want, got)
		}
	}

	// A failed command keeps its output, because support needs the reason. The
	// output is masked and the command text stays out.
	var out string
	got = captureAll(t, func() {
		out, err = ExecuteCommandGetResponse2Install(t.Context(),
			"echo '"+base64Value+"' '"+hexValue+"' '"+tokenValue+"' 'the disk is full'; exit 3 # "+plain, false)
		roslog.E("the caller logs the error", err)
	})
	if err == nil || !strings.Contains(out, base64Value) {
		t.Errorf("output = %q, %v; the caller needs the whole output", out, err)
	}
	for _, s := range secrets {
		if strings.Contains(got, s) {
			t.Errorf("the log of a failed install holds %q:\n%s", s, got)
		}
	}
	if !strings.Contains(got, "the disk is full") {
		t.Errorf("the log lost the reason of the failure:\n%s", got)
	}
}
