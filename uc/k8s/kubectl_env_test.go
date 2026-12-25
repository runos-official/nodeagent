package k8s

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// kubectlEnvSeen runs call with a kubectl that writes its environment to a file,
// and returns that environment without what the shell adds itself.
func kubectlEnvSeen(t *testing.T, call func()) []string {
	t.Helper()
	bin := t.TempDir()
	seen := filepath.Join(bin, "env")
	stub := "#!/bin/sh\nenv >'" + seen + "'\n"
	if err := os.WriteFile(filepath.Join(bin, "kubectl"), []byte(stub), 0o755); err != nil {
		t.Fatal(err)
	}
	original := KubectlPath
	KubectlPath = filepath.Join(bin, "kubectl")
	defer func() { KubectlPath = original }()
	call()
	raw, err := os.ReadFile(seen)
	if err != nil {
		t.Fatal(err)
	}
	var env []string
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		switch name, _, _ := strings.Cut(line, "="); name {
		case "PWD", "OLDPWD", "SHLVL", "_":
		default:
			env = append(env, line)
		}
	}
	slices.Sort(env)
	return env
}

// kubectl reads preferences and switches from its environment and from the home
// folder. They can change what a request does, although its arguments are
// checked. So kubectl gets a fixed list and nothing else.
func TestKubectlGetsAFixedEnvironment(t *testing.T) {
	for _, proxy := range []string{"HTTP_PROXY", "http_proxy", "HTTPS_PROXY", "https_proxy", "NO_PROXY", "no_proxy"} {
		t.Setenv(proxy, "")
		os.Unsetenv(proxy)
	}
	t.Setenv("PATH", "/usr/bin:/bin")
	for name, value := range map[string]string{
		"HOME":                    "/home/someone",
		"KUBERC":                  "/home/someone/preferences",
		"KUBECTL_KUBERC":          "true",
		"KUBECTL_APPLYSET":        "true",
		"KUBECTL_COMMAND_HEADERS": "1",
		"KUBECONFIG":              "/home/someone/config",
		"KUBECACHEDIR":            "/home/someone/cache",
		"KUBE_EDITOR":             "vi",
		"RUNOS_TEST_ANYTHING":     "1",
	} {
		t.Setenv(name, value)
	}
	fixed := []string{
		"KUBECACHEDIR=/run/runos/kubectl-cache",
		"KUBECONFIG=/etc/kubernetes/admin.conf",
		"KUBERC=off",
		"PATH=/usr/bin:/bin",
	}
	calls := map[string]func(){
		"a kubectl instruction": func() {
			if _, err := RunKubectlCommand([]string{"get", "nodes"}); err != nil {
				t.Error(err)
			}
		},
		"an applied manifest": func() {
			if err := ApplyYamlResourceFile([]byte("apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: a\n")); err != nil {
				t.Error(err)
			}
		},
	}
	for name, call := range calls {
		t.Run(name, func(t *testing.T) {
			if got := kubectlEnvSeen(t, call); !slices.Equal(got, fixed) {
				t.Errorf("environment = %q, want %q", got, fixed)
			}
		})
		// A node can reach its API server through a proxy only, or needs the
		// exception for it. Both spellings pass, as they are.
		t.Run(name+" behind a proxy", func(t *testing.T) {
			t.Setenv("HTTPS_PROXY", "http://proxy.example:3128")
			t.Setenv("no_proxy", "192.0.2.10,.svc")
			want := append([]string{"HTTPS_PROXY=http://proxy.example:3128", "no_proxy=192.0.2.10,.svc"}, fixed...)
			slices.Sort(want)
			if got := kubectlEnvSeen(t, call); !slices.Equal(got, want) {
				t.Errorf("environment = %q, want %q", got, want)
			}
		})
	}
}
