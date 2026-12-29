package arboveil_test

import (
	"fmt"
	"go/ast"
	"go/build"
	"go/constant"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/niks0501/arboveil/internal/aperr"
)

const module = "github.com/niks0501/arboveil"
const errorPackage = module + "/internal/aperr"

// Use the same export data as the build, including dependencies outside GOROOT.
func policyImporter(t *testing.T, fset *token.FileSet) types.Importer {
	t.Helper()
	out, err := exec.Command("go", "list", "-deps", "-export", "-f", `{{if .Export}}{{.ImportPath}}={{.Export}}{{end}}`, "./...").CombinedOutput()
	if err != nil {
		t.Fatalf("go list: %v\n%s", err, out)
	}
	archives := map[string]string{}
	for line := range strings.Lines(string(out)) {
		if path, file, ok := strings.Cut(strings.TrimSpace(line), "="); ok {
			archives[path] = file
		}
	}
	return importer.ForCompiler(fset, "gc", func(path string) (io.ReadCloser, error) { return os.Open(archives[path]) })
}

// Missing local policies used to silently inherit the external-code fallback.
// Check the type of each value, not the spelling of a constructor or import.
func TestLocalErrorPolicies(t *testing.T) {
	fset := token.NewFileSet()
	deps := policyImporter(t, fset)
	packages := map[string][]*ast.File{}
	foreign := map[string][]*ast.File{}
	err := filepath.WalkDir(".", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if d.Name() == "testdata" || (path != "." && filepath.Dir(path) == "." && path != "internal" && path != "cmd") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		file, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		dir := filepath.Dir(path)
		pkg := module + "/" + filepath.ToSlash(dir)
		active, err := build.Default.MatchFile(dir, d.Name())
		if err != nil {
			return err
		}
		if active {
			packages[pkg] = append(packages[pkg], file)
		} else {
			foreign[pkg] = append(foreign[pkg], file)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(packages[errorPackage]) == 0 {
		t.Fatal("missing error package")
	}
	inspect := func(pkg string, files, check []*ast.File, native bool) {
		cfg := types.Config{Importer: deps}
		if !native {
			// Inactive implementations can redeclare host symbols and use foreign
			// syscalls. Resolve their local types too; native CI compiles each target.
			cfg.Error = func(error) {}
		}
		info := &types.Info{Types: map[ast.Expr]types.TypeAndValue{}}
		if _, err := cfg.Check(pkg, fset, files, info); native && err != nil {
			t.Fatal(err)
		}
		for _, file := range check {
			checkPolicies(file, info, func(n ast.Node, why string) { t.Errorf("%s: %s", fset.Position(n.Pos()), why) })
		}
	}
	for pkg, files := range packages {
		inspect(pkg, files, files, true)
	}
	for pkg, files := range foreign {
		checkForeignPolicies(pkg, fset, deps, files, packages[pkg], func(n ast.Node, why string) { t.Errorf("%s: %s", fset.Position(n.Pos()), why) })
	}
}

func checkForeignPolicies(pkg string, fset *token.FileSet, deps types.Importer, foreign, active []*ast.File, fail func(ast.Node, string)) {
	// Inactive implementations can redeclare host symbols and use foreign
	// syscalls. Check each file first in its own pass so a sibling
	// redeclaration cannot skip its bodies; native CI compiles each target.
	for i, target := range foreign {
		ordered := make([]*ast.File, 0, len(foreign)+len(active))
		ordered = append(ordered, target)
		ordered = append(ordered, foreign[:i]...)
		ordered = append(ordered, foreign[i+1:]...)
		ordered = append(ordered, active...)
		info := &types.Info{Types: map[ast.Expr]types.TypeAndValue{}}
		cfg := types.Config{Importer: deps, Error: func(error) {}}
		_, _ = cfg.Check(pkg, fset, ordered, info)
		checkPolicies(target, info, fail)
	}
}

func errorType(t types.Type, name string) bool {
	if t == nil {
		return false
	}
	if ptr, ok := types.Unalias(t).(*types.Pointer); ok {
		t = ptr.Elem()
	}
	named, ok := types.Unalias(t).(*types.Named)
	return ok && named.Obj().Pkg() != nil && named.Obj().Pkg().Path() == errorPackage && named.Obj().Name() == name
}

func checkPolicies(file *ast.File, info *types.Info, fail func(ast.Node, string)) {
	text := func(e ast.Expr) string {
		if v := info.Types[e].Value; v != nil && v.Kind() == constant.String {
			return constant.StringVal(v)
		}
		return ""
	}
	forwarded := func(e ast.Expr) bool {
		sel, ok := ast.Unparen(e).(*ast.SelectorExpr)
		return ok && sel.Sel.Name == "Code" && errorType(info.TypeOf(sel.X), "Error")
	}
	require := func(e ast.Expr) {
		code := text(e)
		if policy := aperr.Classify(code); policy.Category == "unknown" || policy.Category == "" || policy.RecommendedMode == "" || policy.FallbackHint == "" {
			fail(e, fmt.Sprintf("missing explicit fallback policy for %q", code))
		}
	}
	wire := func(e ast.Expr) {
		if !forwarded(e) && !errorType(info.TypeOf(e), "Code") {
			require(e)
		}
	}
	emptyCmp := map[ast.Expr]bool{}
	ast.Inspect(file, func(n ast.Node) bool {
		if b, ok := n.(*ast.BinaryExpr); ok && (b.Op == token.EQL || b.Op == token.NEQ) {
			if errorType(info.TypeOf(b.X), "Code") && info.Types[b.Y].Value != nil && text(b.Y) == "" {
				emptyCmp[b.Y] = true
			}
			if errorType(info.TypeOf(b.Y), "Code") && info.Types[b.X].Value != nil && text(b.X) == "" {
				emptyCmp[b.X] = true
			}
		}
		if e, ok := n.(ast.Expr); ok && errorType(info.TypeOf(e), "Code") && !emptyCmp[e] {
			if info.Types[e].Value != nil {
				require(e)
				return false
			}
			switch x := e.(type) {
			case *ast.CallExpr:
				if info.Types[x.Fun].IsType() && !forwarded(x.Args[0]) {
					fail(e, "dynamic error code conversion")
				}
			case *ast.BinaryExpr:
				fail(e, "dynamic error code expression")
			}
		}
		switch x := n.(type) {
		case *ast.CompositeLit:
			if errorType(info.TypeOf(x), "Error") {
				// Only the constructor may lower a checked Code to the wire string.
				for _, elt := range x.Elts {
					if kv, ok := elt.(*ast.KeyValueExpr); ok && fmt.Sprint(kv.Key) == "Code" {
						if call, ok := kv.Value.(*ast.CallExpr); ok && info.Types[call.Fun].IsType() && len(call.Args) == 1 && errorType(info.TypeOf(call.Args[0]), "Code") {
							return true
						}
					}
				}
				fail(x, "construct structured errors through aperr.New or aperr.Wrap")
			}
		case *ast.KeyValueExpr:
			if text(x.Key) == "code" {
				wire(x.Value)
			}
		case *ast.AssignStmt:
			for i, lhs := range x.Lhs {
				if forwarded(lhs) {
					fail(lhs, "cannot overwrite structured error code")
				}
				if x.Tok == token.ADD_ASSIGN && errorType(info.TypeOf(lhs), "Code") {
					fail(lhs, "dynamic error code expression")
				}
				if idx, ok := ast.Unparen(lhs).(*ast.IndexExpr); ok && text(idx.Index) == "code" {
					if len(x.Rhs) != len(x.Lhs) {
						fail(lhs, "unverified wire error code")
					} else {
						wire(x.Rhs[i])
					}
				}
			}
		case *ast.UnaryExpr:
			if x.Op == token.AND && forwarded(x.X) {
				fail(x, "cannot take address of structured error code")
			}
		}
		return true
	})
}

// Exercise the paths that used to escape the handwritten list, including a
// constructor value passed under a different name and a raw RPC envelope.
func TestPolicyDiagnostics(t *testing.T) {
	fset := token.NewFileSet()
	deps := policyImporter(t, fset)
	for _, tc := range []struct{ body, want string }{
		{`const code="SLUG_"+"COLLISION"; _=fault.New(code,"","")`, ""},
		{`const code="LEASE_"+"UNVERIFIED"; wrap:=fault.Wrap; _=wrap(nil,code,"","")`, "LEASE_UNVERIFIED"},
		{`_ = fault.New("REDIS_SLOT_CONFLICT","","")`, "REDIS_SLOT_CONFLICT"},
		{`type local=fault.Code; _=fault.New(local(input),"","")`, "dynamic error code"},
		{`type failure=fault.Error; _=&failure{Code:input}`, "construct structured errors"},
		{`var e fault.Error; e.Code=input`, "overwrite"},
		{`_=map[string]any{"code":"STALE_TARGET"}`, "STALE_TARGET"},
		{`m:=map[string]any{};m["code"]=input`, "missing explicit"},
	} {
		src := `package example;import fault "` + errorPackage + `";func setup(input string){_=fault.From(nil);` + tc.body + `}`
		file, err := parser.ParseFile(fset, "setup_windows.go", src, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		info := &types.Info{Types: map[ast.Expr]types.TypeAndValue{}}
		cfg := types.Config{Importer: deps}
		if _, err := cfg.Check("example", fset, []*ast.File{file}, info); err != nil {
			t.Fatal(err)
		}
		var got []string
		checkPolicies(file, info, func(_ ast.Node, why string) { got = append(got, why) })
		if (tc.want == "") != (len(got) == 0) || !strings.Contains(strings.Join(got, "; "), tc.want) {
			t.Errorf("%s: want %q, got %v", tc.body, tc.want, got)
		}
	}
	// Two inactive platform files declaring the same function must each have
	// their own body inspected so a redeclaration does not skip the second file.
	first, err := parser.ParseFile(fset, "setup_darwin.go", `package example;import "`+errorPackage+`";func helper(){_=aperr.New("INTERNAL_ERROR","","")}`, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	second, err := parser.ParseFile(fset, "setup_windows.go", `package example;import "`+errorPackage+`";func helper(){_=aperr.New("UNDECLARED_WIN_CODE","","")}`, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	foreignFiles := []*ast.File{first, second}
	var collided []string
	checkForeignPolicies("example", fset, deps, foreignFiles, nil, func(_ ast.Node, why string) { collided = append(collided, why) })
	if !strings.Contains(strings.Join(collided, "; "), "UNDECLARED_WIN_CODE") {
		t.Errorf("colliding foreign files skipped undeclared code: got %v", collided)
	}
}
