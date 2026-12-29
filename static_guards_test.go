package arboveil_test

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

var forbiddenDirective = regexp.MustCompile(`^//\s*(nolint|lint:ignore|go:linkname)\b`)

// Parse source rather than the host's build list: Windows syscall boundaries
// must also be checked on Linux, and vice versa.
func scanGo(path string, src any, allowed map[string]bool, report func(string)) error {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, path, src, parser.ParseComments|parser.SkipObjectResolution)
	if err != nil {
		return err
	}
	fail := func(n ast.Node, rule string) { report(fmt.Sprintf("%s: %s", fset.Position(n.Pos()), rule)) }
	for _, group := range file.Comments {
		for _, c := range group.List {
			if forbiddenDirective.MatchString(c.Text) {
				fail(c, "forbidden directive: "+c.Text)
			}
		}
	}
	if strings.HasSuffix(path, "_test.go") {
		for _, d := range file.Decls {
			fn, ok := d.(*ast.FuncDecl)
			if !ok || fn.Recv != nil || !strings.HasPrefix(fn.Name.Name, "Test") || fn.Body == nil || len(fn.Body.List) == 0 {
				continue
			}
			expr, ok := fn.Body.List[0].(*ast.ExprStmt)
			if !ok {
				continue
			}
			call, ok := expr.X.(*ast.CallExpr)
			if !ok {
				continue
			}
			sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
			if !ok {
				continue
			}
			receiver, ok := ast.Unparen(sel.X).(*ast.Ident)
			if !ok {
				continue
			}
			if len(fn.Type.Params.List) != 1 || len(fn.Type.Params.List[0].Names) != 1 || fn.Type.Params.List[0].Names[0].Name != receiver.Name {
				continue
			}
			switch sel.Sel.Name {
			case "Skip", "SkipNow", "Skipf":
				fail(call, "unconditional test skip")
			}
		}
		return nil
	}
	for _, imp := range file.Imports {
		name, _ := strconv.Unquote(imp.Path.Value)
		if name == "unsafe" {
			if _, ok := allowed[path]; !ok {
				fail(imp, "unsafe outside Windows syscall boundary")
			} else {
				allowed[path] = true
			}
		}
	}
	ast.Inspect(file, func(n ast.Node) bool {
		switch v := n.(type) {
		case *ast.CallExpr:
			if id, ok := ast.Unparen(v.Fun).(*ast.Ident); ok && id.Name == "panic" {
				fail(v, "production panic")
			}
		case *ast.InterfaceType:
			if len(v.Methods.List) == 0 {
				fail(v, "use any instead of interface{}")
			}
		}
		return true
	})
	return nil
}

func checkUnsafeEntries(allowed map[string]bool, report func(string)) {
	for path, seen := range allowed {
		if !seen {
			report("stale unsafe allowance: " + path)
		}
	}
}

func TestStaticGuards(t *testing.T) {
	allowed := map[string]bool{"internal/supervisor/job_windows.go": false, "internal/supervisor/memory_windows.go": false, "internal/supervisor/tree_windows.go": false}
	report := func(s string) { t.Error(s) }
	err := filepath.WalkDir(".", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if d.Name() == "testdata" || (filepath.Dir(path) == "." && path != "." && path != "internal" && path != "cmd") {
				return filepath.SkipDir
			}
			return nil
		}
		if filepath.Ext(path) != ".go" {
			return nil
		}
		return scanGo(filepath.ToSlash(path), nil, allowed, report)
	})
	if err != nil {
		t.Fatal(err)
	}
	checkUnsafeEntries(allowed, report)
}

// The repository verification policy permits conditional platform skips, not
// tests disabled at entry or production shortcuts hidden behind build tags.
func TestGuardDiagnostics(t *testing.T) {
	for _, tc := range []struct{ path, body, want string }{
		{"main.go", "//nolint:errcheck", "nolint"},
		{"main.go", "//lint:ignore SA4006 reason", "lint:ignore"},
		{"main.go", "//go:linkname local remote", "go:linkname"},
		{"main.go", `func run(){panic("failed")}`, "production panic"},
		{"main.go", "var value interface { }", "use any"},
		{"main.go", "import sys `unsafe`", "unsafe outside"},
		{"main_test.go", `func TestDB(t *testing.T){t.Skip("disabled")}`, "unconditional"},
		{"main_test.go", `func TestDB(t *testing.T){t.SkipNow()}`, "unconditional"},
		{"main_test.go", `func TestDB(t *testing.T){t.Skipf("disabled")}`, "unconditional"},
		{"main_test.go", `func TestDB(t *testing.T){if testing.Short(){t.SkipNow()}}`, ""},
	} {
		var got []string
		if err := scanGo(tc.path, "package app\n"+tc.body, nil, func(s string) { got = append(got, s) }); err != nil {
			t.Fatal(err)
		}
		if (tc.want == "" && len(got) != 0) || !strings.Contains(strings.Join(got, "\n"), tc.want) {
			t.Errorf("%s: want %q, got %v", tc.body, tc.want, got)
		}
	}
	var stale string
	checkUnsafeEntries(map[string]bool{"job_windows.go": false}, func(s string) { stale = s })
	if stale != "stale unsafe allowance: job_windows.go" {
		t.Errorf("missing stale allowance: %q", stale)
	}
}
