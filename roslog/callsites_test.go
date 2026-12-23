package roslog

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// contentKeys are the names of log fields that carry the text of a command, a
// document or an answer. Their value must be a size or go through Mask.
var contentKeys = map[string]bool{
	"output": true, "stdout": true, "stderr": true, "command": true, "cmd": true, "args": true, "body": true, "response": true,
	"payload": true, "request": true, "manifest": true, "patch": true, "values": true, "params": true, "query": true, "url": true,
	"script": true, "content": true, "contents": true, "data": true, "json": true, "yaml": true, "headers": true, "env": true,
	"proxy": true,
}

// safeCalls give a size or a masked text.
var safeCalls = map[string]bool{"len": true, "Mask": true, "redactSecrets": true, "redactArgs": true, "commandFacts": true, "proxyAddress": true}

// knownFields are fields with such a name whose value was read and is not
// content. Add one only after you know every value that it can have.
var knownFields = map[string]string{
	"backend/add_nodelog.go:request":              "a node event, which the customer sees in the Console",
	"backend/update_status.go:request":            "node id and status",
	"backend/get_control_plane_nodes.go:request":  "node id",
	"uc/sync/sync.go:request":                     "node id",
	"backend/update_status.go:response":           "status code and message of Nodeward",
	"backend/add_nodelog.go:response":             "status code and message of Nodeward",
	"backend/get_control_plane_nodes.go:response": "ids and addresses of the control plane nodes",
}

// terminalFiles serve only a command that a person runs, so they print to a
// terminal. What they print was read: versions, paths and fixed text.
var terminalFiles = map[string]string{
	"uc/install/update_node_agent.go": "runos update",
	"uc/certificate/renew.go":         "runos certificate renew",
	"uc/registernode/registernode.go": "runos register",
}

// TestNoLogLineCarriesContent reads every log call of the agent. A new line that
// logs a command, a document or an answer fails here before it can run.
func TestNoLogLineCarriesContent(t *testing.T) {
	root, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "go.mod")); err != nil {
		t.Fatalf("repository root not found at %s: %v", root, err)
	}
	calls := 0
	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if d.Name() == ".git" || d.Name() == "vendor" || d.Name() == "tools" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		rel, _ := filepath.Rel(root, path)
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			return err
		}
		n, problems := checkLogCalls(fset, file, filepath.ToSlash(rel))
		calls += n
		for _, p := range problems {
			t.Error(p)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if calls < 300 {
		t.Errorf("only %d log calls found, so the test does not read the agent", calls)
	}
}

// checkLogCalls returns the number of log calls in file and what is wrong.
func checkLogCalls(fset *token.FileSet, file *ast.File, rel string) (calls int, problems []string) {
	// Commands of a person print to a terminal. The rest prints to the agent log.
	terminal := strings.HasPrefix(rel, "cmd/") || strings.HasPrefix(rel, "roslog/") || rel == "main.go" ||
		terminalFiles[rel] != ""
	report := func(n ast.Node, text string) {
		problems = append(problems, rel+":"+strconv.Itoa(fset.Position(n.Pos()).Line)+": "+text)
	}
	ast.Inspect(file, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.SelectorExpr:
			if pkg, ok := n.X.(*ast.Ident); ok && pkg.Name == "os" && !terminal && (n.Sel.Name == "Stdout" || n.Sel.Name == "Stderr") {
				report(n, "os."+n.Sel.Name+" of the service is the agent log")
			}
		case *ast.CallExpr:
			fun, ok := n.Fun.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			pkg, ok := fun.X.(*ast.Ident)
			if !ok {
				return true
			}
			if pkg.Name == "fmt" && strings.HasPrefix(fun.Sel.Name, "Print") && !terminal {
				report(n, "fmt."+fun.Sel.Name+" writes to the agent log; use roslog")
			}
			if pkg.Name != "roslog" || fun.Sel.Name == "Mask" {
				return true
			}
			calls++
			for i, arg := range n.Args {
				lit, ok := arg.(*ast.BasicLit)
				if !ok || lit.Kind != token.STRING || i+1 >= len(n.Args) {
					continue
				}
				key, _ := strconv.Unquote(lit.Value)
				if contentKeys[strings.ToLower(key)] && !isSafe(n.Args[i+1]) && knownFields[rel+":"+key] == "" {
					report(arg, "the field \""+key+"\" can carry content; log its size, or use roslog.Mask for the agent's own commands")
				}
			}
		}
		return true
	})
	return calls, problems
}

func isSafe(value ast.Expr) bool {
	call, ok := value.(*ast.CallExpr)
	if !ok {
		return false
	}
	switch fun := call.Fun.(type) {
	case *ast.Ident:
		return safeCalls[fun.Name]
	case *ast.SelectorExpr:
		return safeCalls[fun.Sel.Name]
	}
	return false
}

// The check itself finds each forbidden form.
func TestCheckLogCallsFindsEachForm(t *testing.T) {
	const src = `package x
func f() {
	roslog.I("m", "output", string(out))
	roslog.E("m", err, "Args", args)
	fmt.Printf("%v", args)
	cmd.Stdout = os.Stdout
	roslog.I("m", "output", len(out), "command", roslog.Mask(c), "name", name)
}`
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "x.go", src, 0)
	if err != nil {
		t.Fatal(err)
	}
	if calls, problems := checkLogCalls(fset, file, "x/x.go"); calls != 3 || len(problems) != 4 {
		t.Errorf("%d calls, problems:\n%s\nwant 3 calls and 4 problems", calls, strings.Join(problems, "\n"))
	}
}
