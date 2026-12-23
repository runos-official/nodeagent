package k8s

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/url"
	"regexp"
	"strings"

	"gopkg.in/yaml.v3"
)

// This file gives the agent log the kind, the name and the sizes of what the
// agent hands to kubectl and helm, and never the content.

// maxLoggedObjects bounds the objects that one log line names.
const maxLoggedObjects = 50

// plainNameRe is the shape of a Kubernetes kind, name, namespace or version.
var plainNameRe = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9._-]{0,251}[A-Za-z0-9])?$`)

// plainName returns s when it has the shape of a name, "" for no name, and "?"
// for any other text.
func plainName(s string) string {
	if s == "" || plainNameRe.MatchString(s) {
		return s
	}
	return "?"
}

// kubectlTarget is what the log says about a kubectl call.
type kubectlTarget struct {
	verb, kind, name, namespace string
	argBytes                    int
}

func (t kubectlTarget) facts() []any {
	return []any{"verb", t.verb, "kind", t.kind, "name", t.name, "namespace", t.namespace, "argBytes", t.argBytes}
}

// verbShape says what the words after a kubectl verb are. Words that are not
// listed here, such as those of "config", never go to the log.
type verbShape int

const (
	verbOnly   verbShape = iota
	kindName             // get <kind> <name>, get <kind>/<name>
	createKind           // create <kind> [<subtype>] <name>
	podName              // logs <pod>
	nodeName             // drain <node>
	subKind              // rollout <action> <kind>/<name>
)

var kubectlVerbs = map[string]verbShape{
	"get": kindName, "patch": kindName, "delete": kindName, "describe": kindName, "label": kindName,
	"annotate": kindName, "scale": kindName, "wait": kindName, "taint": kindName, "top": kindName,
	"create": createKind,
	"logs":   podName, "exec": podName,
	"cordon": nodeName, "uncordon": nodeName, "drain": nodeName,
	"rollout": subKind, "set": subKind,
	"apply": verbOnly, "replace": verbOnly, "config": verbOnly, "version": verbOnly, "auth": verbOnly,
	"api-resources": verbOnly, "api-versions": verbOnly, "cluster-info": verbOnly, "cp": verbOnly,
	"run": verbOnly, "expose": verbOnly, "certificate": verbOnly, "kustomize": verbOnly,
}

// valueFlags take the next word as their value, switchFlags take none. After
// any other flag without "=" the next word can be a value, so the reading stops.
var (
	valueFlags = wordSet("-n --namespace -p --patch --patch-file --type -o --output -l --selector -f --filename -c --container " +
		"--token --from-literal --from-file --from-env-file --field-selector --timeout --for --subresource --kubeconfig --context " +
		"--replicas --grace-period --field-manager --tail --since --sort-by --server --as")
	switchFlags = wordSet("-A --all-namespaces --all --force --ignore-not-found --overwrite --server-side --force-conflicts --no-headers " +
		"--ignore-daemonsets --delete-emptydir-data --disable-eviction -i -t -it --stdin --tty --previous -w --watch --raw --show-labels --local")
)

func wordSet(words string) map[string]bool {
	set := map[string]bool{}
	for _, w := range strings.Fields(words) {
		set[w] = true
	}
	return set
}

// describeKubectl reads the verb, the kind, the name and the namespace from a
// kubectl argument list. It drops every word that it does not know for sure.
func describeKubectl(args []string) kubectlTarget {
	var t kubectlTarget
	for _, a := range args {
		t.argBytes += len(a)
	}
	var words []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			break
		}
		if !strings.HasPrefix(a, "-") {
			words = append(words, a)
			continue
		}
		flag, value, joined := strings.Cut(a, "=")
		if !joined && valueFlags[flag] && i+1 < len(args) {
			i++
			value = args[i]
		} else if !joined && !switchFlags[flag] {
			break
		}
		if flag == "-n" || flag == "--namespace" {
			t.namespace = plainName(value)
		}
	}
	if len(words) == 0 {
		return t
	}
	shape, known := kubectlVerbs[words[0]]
	if !known {
		t.verb = "other"
		return t
	}
	t.verb = words[0]
	word := func(i int) string {
		if i < len(words) {
			return words[i]
		}
		return ""
	}
	switch shape {
	case kindName:
		t.kind, t.name = kindAndName(word(1), word(2))
	case subKind:
		t.kind, t.name = kindAndName(word(2), word(3))
	case createKind:
		t.kind, t.name = kindAndName(word(1), word(2))
		if t.kind == "secret" || t.kind == "service" || t.kind == "svc" {
			t.name = plainName(word(3))
		}
	case podName:
		t.kind, t.name = "pod", plainName(word(1))
	case nodeName:
		t.kind, t.name = "node", plainName(word(1))
	}
	return t
}

func kindAndName(first, second string) (kind, name string) {
	if k, n, ok := strings.Cut(first, "/"); ok {
		return plainName(k), plainName(n)
	}
	return plainName(first), plainName(second)
}

// kubectlError is a failed kubectl call. Its Error is for the control plane and
// holds the whole error text. Its LogText is for the agent log.
type kubectlError struct {
	target kubectlTarget
	cause  error
	stderr string
}

func (e *kubectlError) Error() string {
	return fmt.Sprintf("failed to run kubectl command: %v\nError details: %s", e.cause, e.stderr)
}

func (e *kubectlError) Unwrap() error { return e.cause }

// LogText names the call and the reason without any value.
func (e *kubectlError) LogText() string {
	facts := e.target.facts()
	text := "failed to run kubectl command: " + e.cause.Error()
	if reason := refusalReason(e.stderr); reason != "" {
		text += " (" + reason + ")"
	}
	for i := 0; i+1 < len(facts); i += 2 {
		text += fmt.Sprintf(" %v=%v", facts[i], facts[i+1])
	}
	return text + fmt.Sprintf(" errorBytes=%d", len(e.stderr))
}

// refusalRe matches the reason of an API server, a fixed word of Kubernetes.
var refusalRe = regexp.MustCompile(`Error from server \(([A-Za-z]{1,40})\)`)

func refusalReason(stderr string) string {
	if m := refusalRe.FindStringSubmatch(stderr); m != nil {
		return m[1]
	}
	return ""
}

// manifestObjects names the objects of a manifest as "<kind> <namespace>/<name>".
func manifestObjects(manifest []byte) (objects []string) {
	// A description for the log must never stop an apply.
	defer func() {
		if recover() != nil {
			objects = append(objects, "unreadable")
		}
	}()
	decoder := yaml.NewDecoder(bytes.NewReader(manifest))
	more := 0
	for {
		var object struct {
			Kind     string `yaml:"kind"`
			Metadata struct {
				Name      string `yaml:"name"`
				Namespace string `yaml:"namespace"`
			} `yaml:"metadata"`
		}
		err := decoder.Decode(&object)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			// The decoder can not go on after a syntax error.
			objects = append(objects, "unreadable")
			break
		}
		if object.Kind == "" {
			continue // an empty document
		}
		if len(objects) == maxLoggedObjects {
			more++
			continue
		}
		name := plainName(object.Metadata.Name)
		if object.Metadata.Namespace != "" {
			name = plainName(object.Metadata.Namespace) + "/" + name
		}
		objects = append(objects, plainName(object.Kind)+" "+name)
	}
	if more > 0 {
		objects = append(objects, fmt.Sprintf("and %d more", more))
	}
	return objects
}

// chartFacts names a helm install. A repository URL gives its host only.
func chartFacts(repoURL, release, chart, namespace, version string) []any {
	host := "?"
	if u, err := url.Parse(repoURL); err == nil {
		host = u.Host
	}
	return []any{"repoHost", host, "release", plainName(release), "chart", plainName(chart),
		"namespace", plainName(namespace), "version", plainName(strings.ReplaceAll(version, "+", "-"))}
}
