package k8s

import (
	"bytes"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/runos-official/nodeagent/roslog"
)

// canary stands for content. No name or shape rule knows it.
const canary = "plain-looking-canary"

// captureAgentLog returns all that the function writes to the agent log. In
// the service, stdout and stderr go to the same file as the log lines.
func captureAgentLog(t *testing.T, run func()) string {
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

// stubTool puts a program into PATH that prints text to both streams.
func stubTool(t *testing.T, name, out, errOut string, exit string) {
	t.Helper()
	bin := t.TempDir()
	script := "#!/bin/sh\ncat <<'OUT'\n" + out + "\nOUT\ncat >&2 <<'ERR'\n" + errOut + "\nERR\nexit " + exit + "\n"
	if err := os.WriteFile(filepath.Join(bin, name), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	if name == "kubectl" {
		original := KubectlPath
		KubectlPath = filepath.Join(bin, name)
		t.Cleanup(func() { KubectlPath = original })
	}
}

func wantLog(t *testing.T, got string, present ...string) {
	t.Helper()
	if strings.Contains(got, canary) {
		t.Errorf("the agent log holds the content:\n%s", got)
	}
	for _, p := range present {
		if !strings.Contains(got, p) {
			t.Errorf("the agent log does not name %s:\n%s", p, got)
		}
	}
}

// The agent log names the kind, the name and the sizes of a kubectl call.
func TestKubectlCallLogsNamesAndSizes(t *testing.T) {
	patch := `{"data":{"WORD":"` + canary + `"}}`
	args := []string{"patch", "secret", "app-env", "-n", "app-ns", "--type", "merge", "-p", patch}
	refusal := `Error from server (Invalid): when applying patch: ` + patch

	stubTool(t, "kubectl", "answer "+canary, "", "0")
	got := captureAgentLog(t, func() {
		out, err := RunKubectlCommand(args)
		if err != nil || !strings.Contains(out, canary) {
			t.Errorf("answer = %q, %v; the caller needs it whole", out, err)
		}
	})
	wantLog(t, got, `"verb":"patch"`, `"kind":"secret"`, `"name":"app-env"`, `"namespace":"app-ns"`, "argBytes", "answerBytes")

	stubTool(t, "kubectl", "", refusal, "1")
	got = captureAgentLog(t, func() {
		_, err := RunKubectlCommand(args)
		if err == nil || !strings.Contains(err.Error(), refusal) || !strings.HasPrefix(err.Error(), "failed to run kubectl command: exit status 1\nError details: ") {
			t.Errorf("error = %v; the control plane needs the whole text", err)
		}
		// The two places that log the error of an instruction.
		roslog.E("Error executing kubectl command", err)
		roslog.E("Error processing instruction", err, "type", "RUN_KUBECTL_COMMAND")
	})
	wantLog(t, got, "exit status 1", "Invalid", "name=app-env")
}

func TestApplyLogsNamesAndSizes(t *testing.T) {
	manifest := "apiVersion: v1\nkind: Secret\nmetadata:\n  name: app-env\n  namespace: app-ns\nstringData:\n  WORD: " + canary +
		"\n---\napiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: app-config\n"
	for _, exit := range []string{"0", "1"} {
		stubTool(t, "kubectl", "secret/app-env configured "+canary, "Error from server (Conflict): "+manifest, exit)
		got := captureAgentLog(t, func() {
			err := ApplyYamlResourceFile([]byte(manifest))
			if (err != nil) != (exit == "1") {
				t.Errorf("exit %s: error = %v", exit, err)
			}
			if err != nil {
				roslog.E("Error applying CR", err)
			}
		})
		wantLog(t, got, "Secret app-ns/app-env", "ConfigMap app-config", "manifestBytes")
		if exit == "1" {
			wantLog(t, got, "Conflict")
		}
	}
}

// A manifest that does not parse, and one with a value where a name belongs,
// give no text of the manifest.
func TestManifestObjectsNamesOnlyKindAndName(t *testing.T) {
	for in, want := range map[string]string{
		"kind: Secret\nmetadata: {name: 'My " + canary + "'}\n": "Secret ?",
		"{ not yaml: [" + canary:                                "unreadable",
		"kind: Secret\nmetadata: {name: a}\n---\n: [":           "Secret a|unreadable",
		"": "",
	} {
		if got := strings.Join(manifestObjects([]byte(in)), "|"); got != want {
			t.Errorf("manifestObjects(%q) = %q, want %q", in, got, want)
		}
	}
	many := strings.Repeat("kind: Secret\nmetadata: {name: a}\n---\n", 60)
	if got := manifestObjects([]byte(many)); len(got) != maxLoggedObjects+1 || got[maxLoggedObjects] != "and 10 more" {
		t.Errorf("60 objects give %d entries, the last is %q", len(got), got[len(got)-1])
	}
}

func TestDescribeKubectlNamesOnlyTheTarget(t *testing.T) {
	for _, tc := range []struct{ args, want string }{
		{"get secret app-env -n app-ns -o json", "get secret app-env app-ns"},
		{"-n app-ns get secret/app-env", "get secret app-env app-ns"},
		{"create secret generic app-env --from-literal=WORD=" + canary, "create secret app-env "},
		{"create secret generic app-env --from-literal WORD=" + canary, "create secret app-env "},
		{"delete pod web --force --namespace=app-ns", "delete pod web app-ns"},
		{"apply -f https://example.com/t/" + canary, "apply   "},
		{"label node n1 word=" + canary, "label node n1 "},
		{"--token " + canary + " get pods", "get pods  "},
		{"--unknown " + canary + " get pods", "   "},
		{"exec -n app-ns web -- psql -c " + canary, "exec pod web app-ns"},
		{"config set-credentials me --token=" + canary, "config   "},
		{canary + " secret app-env", "other   "},
		{"", "   "},
	} {
		d := describeKubectl(strings.Fields(tc.args))
		if got := strings.Join([]string{d.verb, d.kind, d.name, d.namespace}, " "); got != tc.want {
			t.Errorf("describeKubectl(%q) = %q, want %q", tc.args, got, tc.want)
		}
	}
}

// The agent log names the release, the chart and the host of the repository.
func TestHelmLogsNamesAndSizes(t *testing.T) {
	for _, repo := range []string{"https://user:" + canary + "@charts.example.com/x", "oci://charts.example.com/x"} {
		for _, exit := range []string{"0", "1"} {
			stubTool(t, "helm", "NOTES: "+canary, "Error: cannot patch: "+canary, exit)
			got := captureAgentLog(t, func() {
				_, err := InstallHelmChart(repo, "repo", "release-a", "chart-a", "app-ns", "https://api.example.com/t/"+canary, "1.2.3")
				if (err != nil) != (exit == "1") {
					t.Errorf("exit %s: error = %v", exit, err)
				}
				if err != nil {
					roslog.E("Error executing helm command", err)
				}
			})
			wantLog(t, got, "charts.example.com")
			if exit == "0" {
				wantLog(t, got, "release-a", "chart-a", "app-ns", "1.2.3")
			}
		}
	}
	stubTool(t, "helm", canary, canary, "0")
	got := captureAgentLog(t, func() {
		if _, err := UninstallHelmChart("repo", "release-a", "app-ns"); err != nil {
			t.Error(err)
		}
	})
	wantLog(t, got, "release-a", "app-ns")
}
