package agentstream

import (
	"bytes"
	"encoding/base64"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/runos-official/nodeagent/l2sec"
	"github.com/runos-official/nodeagent/roslog"
	"github.com/runos-official/nodeagent/uc/k8s"
)

// logMarker stands for a value that must not reach the log. No rule for names
// or shapes knows it.
const logMarker = "plain-looking-marker"

// logPathPayloads holds one request for each instruction type, keyed by the name
// of its constant. The marker stands in every field that carries content.
func logPathPayloads() map[string]any {
	manifest := base64.StdEncoding.EncodeToString([]byte("apiVersion: v1\nkind: Secret\nmetadata:\n  name: app-env\nstringData:\n  WORD: " + logMarker + "\n"))
	return map[string]any{
		"SetVpnPeersRequestType":           map[string]any{"peers": []any{map[string]any{"pubKey": "not-a-key", "unknown": logMarker}}, "unknown": logMarker},
		"GetNodeStatusRequestType":         map[string]any{"unknown": logMarker},
		"GetClusterJoinCommandRequestType": map[string]any{"asCp": true, "unknown": logMarker},
		"DeleteCRRequestType":              map[string]any{"type": "apps", "id": "app1", "unknown": logMarker},
		"ApplyOperatorRequestType":         map[string]any{"crdB64": manifest},
		"ApplyCRRequestType":               map[string]any{"crB64": manifest},
		"RunKubectlCommandRequestType":     []string{"patch", "secret", "app-env", "-n", "app-ns", "-p", `{"data":{"WORD":"` + logMarker + `"}}`},
		"RunRemoteScriptRequestType":       map[string]any{"script": "some-script", "params": map[string]string{"word": logMarker}},
		"InstallHelmChartType": map[string]any{"repoUrl": "https://192.0.2.1/charts", "myRepoName": "repo", "myChartName": "release",
			"chartName": "chart", "namespace": "app-ns", "valuesUrl": "https://192.0.2.1/t/" + logMarker, "version": "1.2.3"},
		"UninstallHelmChartType":                 map[string]any{"myRepoName": "repo", "myChartName": "release", "namespace": "app-ns", "unknown": logMarker},
		"RunWebRequestType":                      map[string]any{"url": "http://127.0.0.1:9/x?word=" + logMarker, "method": "POST", "postData": logMarker, "headers": map[string]string{"X-Word": logMarker}},
		"UninstallNodeRequestType":               map[string]any{"unknown": logMarker},
		"RemoveEtcdMemberRequestType":            map[string]any{"node_ip": "192.0.2.1", "unknown": logMarker},
		"UpdateDnsmasqRequestType":               map[string]any{"fileContents": base64.StdEncoding.EncodeToString([]byte("address=/x/" + logMarker))},
		"UpgradeNodeK8sRequestType":              map[string]any{"targetKubernetesVersion": "x", "unknown": logMarker},
		"RestartServiceRequestType":              map[string]any{"unknown": logMarker},
		"SetAutomaticSecurityUpdatesRequestType": map[string]any{"enabled": true, "unknown": logMarker},
	}
}

// dispatchedTypes reads the constants of the switch in handleInstructionWithSend,
// so a new instruction type fails the test until it has a payload.
func dispatchedTypes(t *testing.T) (names []string, values map[string]string) {
	t.Helper()
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	values = map[string]string{}
	fset := token.NewFileSet()
	for _, path := range files {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(file, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.ValueSpec:
				for i, name := range n.Names {
					if i < len(n.Values) {
						if lit, ok := n.Values[i].(*ast.BasicLit); ok && lit.Kind == token.STRING {
							values[name.Name] = strings.Trim(lit.Value, `"`)
						}
					}
				}
			case *ast.FuncDecl:
				if n.Name.Name != "handleInstructionWithSend" {
					return true
				}
				ast.Inspect(n, func(n ast.Node) bool {
					if clause, ok := n.(*ast.CaseClause); ok {
						for _, e := range clause.List {
							if id, ok := e.(*ast.Ident); ok {
								names = append(names, id.Name)
							}
						}
					}
					return true
				})
			}
			return true
		})
	}
	return names, values
}

// TestNoInstructionLeavesContentInTheLog runs every instruction with the marker
// in its request, in the answer of every program and in the error of a download.
func TestNoInstructionLeavesContentInTheLog(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("some instructions change the system when they run as root")
	}
	names, values := dispatchedTypes(t)
	payloads := logPathPayloads()
	if len(names) != len(payloads) {
		t.Errorf("%d instruction types and %d payloads", len(names), len(payloads))
	}

	fetch := fetchRemoteInstructionScript
	kubectl := k8s.KubectlPath
	t.Cleanup(func() { fetchRemoteInstructionScript, k8s.KubectlPath = fetch, kubectl })
	fetchRemoteInstructionScript = func(raw string) (string, error) {
		return "", &url.Error{Op: "Get", URL: raw + "&word=" + logMarker, Err: errors.New("refused")}
	}

	for _, exit := range []string{"0", "1"} {
		bin := t.TempDir()
		// kubectl and helm answer with content, so nothing of their output may be in
		// the log. The other programs work on the node only. Their output stays in
		// the log to explain a failure, with secrets masked. Each one repeats its
		// arguments, so a value of the request in them shows too.
		content := "#!/bin/sh\necho 'printed " + logMarker + "' \"$*\"\necho 'Error from server (Invalid): " + logMarker + "' >&2\nexit " + exit + "\n"
		own := "#!/bin/sh\necho \"called with $*\"\necho 'password=" + logMarker + "' >&2\nexit " + exit + "\n"
		for _, tool := range []string{"kubectl", "helm", "systemctl", "systemd-run", "service", "setsid", "wg", "wg-quick", "ip", "iptables",
			"nft", "ufw", "kubeadm", "kubelet", "etcdctl", "crictl", "ctr", "apt", "apt-get", "apt-mark", "apt-cache", "apt-config", "dpkg",
			"dpkg-query", "dnsmasq", "curl", "reboot", "shutdown", "sudo", "runos", "sleep"} {
			script := own
			if tool == "kubectl" || tool == "helm" {
				script = content
			}
			if err := os.WriteFile(filepath.Join(bin, tool), []byte(script), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		// Only the stand-ins are in the path, so no real program can run.
		t.Setenv("PATH", bin)
		k8s.KubectlPath = filepath.Join(bin, "kubectl")

		for _, name := range names {
			payload, ok := payloads[name]
			if !ok {
				t.Errorf("%s has no payload: add one with the marker in every field that carries content", name)
				continue
			}
			t.Run(name+" exit "+exit, func(t *testing.T) {
				in := &l2sec.ToNodeAgent{Type: values[name], Tag: "tag-1", JsonB64: b64JSON(t, payload)}
				got := logOf(t, func() {
					safeHandleInstructionWith(1, in, func(in *l2sec.ToNodeAgent) *l2sec.FromNodeAgent {
						return handleInstructionWithSend(in, func(*l2sec.FromNodeAgent) error { return nil })
					})
				})
				if values[name] == "" || !strings.Contains(got, values[name]) {
					t.Errorf("the log does not name the instruction %q:\n%s", values[name], got)
				}
				for _, line := range strings.Split(got, "\n") {
					if strings.Contains(line, logMarker) {
						t.Errorf("a log line holds the marker: %s", line)
					}
				}
			})
		}
	}
}

// logOf returns the log lines and all text on stdout and stderr.
func logOf(t *testing.T, run func()) string {
	t.Helper()
	var lines bytes.Buffer
	logger, stdout, stderr := roslog.L, os.Stdout, os.Stderr
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	roslog.L = slog.New(slog.NewJSONHandler(&lines, &slog.HandlerOptions{Level: slog.LevelDebug}))
	os.Stdout, os.Stderr = w, w
	streams := make(chan []byte, 1)
	go func() { b, _ := io.ReadAll(r); streams <- b }()
	func() {
		defer func() { roslog.L, os.Stdout, os.Stderr = logger, stdout, stderr; w.Close() }()
		run()
	}()
	select {
	case b := <-streams:
		return lines.String() + string(b)
	case <-time.After(10 * time.Second):
		t.Fatal("a program still holds the output")
		return ""
	}
}
