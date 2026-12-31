package arboveil_test

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

const (
	rapidImportPath    = "pgregory.net/rapid"
	testpropImportPath = "github.com/niks0501/arboveil/internal/testprop"
	sqlImportPath      = "database/sql"
	testingImportPath  = "testing"
)

type sqlTypeInfo struct {
	structs map[string]map[string]bool // structName -> fieldName -> isSQL
	funcs   map[string]bool            // funcName -> returnsSQL
}

func newSQLTypeInfo() *sqlTypeInfo {
	return &sqlTypeInfo{
		structs: map[string]map[string]bool{},
		funcs:   map[string]bool{},
	}
}

func importAliases(file *ast.File, target string) (aliases map[string]bool, dot bool) {
	aliases = map[string]bool{}
	for _, imp := range file.Imports {
		path, err := strconv.Unquote(imp.Path.Value)
		if err != nil || path != target {
			continue
		}
		if imp.Name == nil {
			base := path
			if idx := strings.LastIndexByte(path, '/'); idx >= 0 {
				base = path[idx+1:]
			}
			aliases[base] = true
			continue
		}
		switch imp.Name.Name {
		case "_":
			continue
		case ".":
			dot = true
		default:
			aliases[imp.Name.Name] = true
		}
	}
	return aliases, dot
}

func hasImport(file *ast.File, target string) bool {
	for _, imp := range file.Imports {
		path, err := strconv.Unquote(imp.Path.Value)
		if err == nil && path == target {
			return true
		}
	}
	return false
}

func isSQLTypeName(name string) bool {
	switch name {
	case "DB", "Conn", "Tx", "Stmt":
		return true
	}
	return false
}

func isSQLTypeExpr(expr ast.Expr, sqlAliases map[string]bool, sqlDot bool) bool {
	if expr == nil {
		return false
	}
	switch t := ast.Unparen(expr).(type) {
	case *ast.StarExpr:
		return isSQLTypeExpr(t.X, sqlAliases, sqlDot)
	case *ast.SelectorExpr:
		id, ok := ast.Unparen(t.X).(*ast.Ident)
		if !ok {
			return false
		}
		return sqlAliases[id.Name] && isSQLTypeName(t.Sel.Name)
	case *ast.Ident:
		return sqlDot && isSQLTypeName(t.Name)
	}
	return false
}

func collectSQLTypeInfo(file *ast.File, info *sqlTypeInfo) {
	sqlAliases, sqlDot := importAliases(file, sqlImportPath)
	if len(sqlAliases) == 0 && !sqlDot {
		return
	}
	for _, decl := range file.Decls {
		switch d := decl.(type) {
		case *ast.GenDecl:
			for _, spec := range d.Specs {
				ts, ok := spec.(*ast.TypeSpec)
				if !ok {
					continue
				}
				st, ok := ts.Type.(*ast.StructType)
				if !ok || st.Fields == nil {
					continue
				}
				for _, field := range st.Fields.List {
					if !isSQLTypeExpr(field.Type, sqlAliases, sqlDot) {
						continue
					}
					if info.structs[ts.Name.Name] == nil {
						info.structs[ts.Name.Name] = map[string]bool{}
					}
					for _, name := range field.Names {
						info.structs[ts.Name.Name][name.Name] = true
					}
				}
			}
		case *ast.FuncDecl:
			if d.Recv != nil || d.Type.Results == nil || len(d.Type.Results.List) == 0 {
				continue
			}
			first := d.Type.Results.List[0]
			if isSQLTypeExpr(first.Type, sqlAliases, sqlDot) {
				info.funcs[d.Name.Name] = true
			}
		}
	}
}

func isBlankIdent(expr ast.Expr) bool {
	id, ok := ast.Unparen(expr).(*ast.Ident)
	return ok && id.Name == "_"
}

func isTestingParamType(expr ast.Expr, testingAliases map[string]bool, testingDot bool) bool {
	if expr == nil {
		return false
	}
	switch t := ast.Unparen(expr).(type) {
	case *ast.StarExpr:
		return isTestingParamType(t.X, testingAliases, testingDot)
	case *ast.SelectorExpr:
		id, ok := ast.Unparen(t.X).(*ast.Ident)
		if !ok || !testingAliases[id.Name] {
			return false
		}
		return t.Sel.Name == "T" || t.Sel.Name == "B" || t.Sel.Name == "F" || t.Sel.Name == "TB"
	case *ast.Ident:
		return testingDot && (t.Name == "T" || t.Name == "B" || t.Name == "F" || t.Name == "TB")
	}
	return false
}

func isCleanupCall(call *ast.CallExpr, testingVars map[string]bool) bool {
	sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "Cleanup" {
		return false
	}
	id, ok := ast.Unparen(sel.X).(*ast.Ident)
	return ok && testingVars[id.Name]
}

func isSQLExecCall(call *ast.CallExpr, isSQLExpr func(ast.Expr) bool) bool {
	sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
	if !ok {
		return false
	}
	if sel.Sel.Name != "Exec" && sel.Sel.Name != "ExecContext" {
		return false
	}
	return isSQLExpr(sel.X)
}

func scanTestQuality(path string, src any, pkgSQL *sqlTypeInfo, report func(string)) error {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, path, src, parser.ParseComments|parser.SkipObjectResolution)
	if err != nil {
		return err
	}
	fail := func(n ast.Node, rule string) {
		report(fmt.Sprintf("%s: %s", fset.Position(n.Pos()), rule))
	}

	isTest := strings.HasSuffix(path, "_test.go")
	isTestHelper := strings.HasPrefix(path, "internal/testprop/")

	if !isTest && !isTestHelper {
		for _, imp := range file.Imports {
			impPath, err := strconv.Unquote(imp.Path.Value)
			if err != nil {
				continue
			}
			switch impPath {
			case testpropImportPath:
				fail(imp, "production imports internal/testprop")
			case rapidImportPath:
				fail(imp, "production imports pgregory.net/rapid")
			case testingImportPath:
				fail(imp, "production imports testing")
			}
		}
		return nil
	}

	// Guard against bypassing internal/testprop for rapid.Check outside internal/testprop.
	if !isTestHelper {
		rapidAliases, rapidDot := importAliases(file, rapidImportPath)
		if len(rapidAliases) > 0 || rapidDot {
			ast.Inspect(file, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				switch fn := ast.Unparen(call.Fun).(type) {
				case *ast.SelectorExpr:
					if id, ok := ast.Unparen(fn.X).(*ast.Ident); ok && rapidAliases[id.Name] && fn.Sel.Name == "Check" {
						fail(call, "rapid.Check bypasses internal/testprop; use testprop.Check")
					}
				case *ast.Ident:
					if rapidDot && fn.Name == "Check" {
						fail(call, "rapid.Check bypasses internal/testprop; use testprop.Check")
					}
				}
				return true
			})
		}
	}

	if !isTest {
		return nil
	}

	info := newSQLTypeInfo()
	if pkgSQL != nil {
		for name, fields := range pkgSQL.structs {
			info.structs[name] = fields
		}
		for name, ok := range pkgSQL.funcs {
			info.funcs[name] = ok
		}
	}
	collectSQLTypeInfo(file, info)

	sqlAliases, sqlDot := importAliases(file, sqlImportPath)
	testingAliases, testingDot := importAliases(file, testingImportPath)

	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Body == nil {
			continue
		}
		sqlVars := map[string]bool{}
		structVars := map[string]string{} // varName -> structTypeName
		testingVars := map[string]bool{}

		recordFieldType := func(name string, expr ast.Expr) {
			if isSQLTypeExpr(expr, sqlAliases, sqlDot) {
				sqlVars[name] = true
				return
			}
			if isTestingParamType(expr, testingAliases, testingDot) {
				testingVars[name] = true
				return
			}
			if star, ok := ast.Unparen(expr).(*ast.StarExpr); ok {
				if id, ok := ast.Unparen(star.X).(*ast.Ident); ok && info.structs[id.Name] != nil {
					structVars[name] = id.Name
				}
			} else if id, ok := ast.Unparen(expr).(*ast.Ident); ok && info.structs[id.Name] != nil {
				structVars[name] = id.Name
			}
		}

		if fn.Recv != nil {
			for _, field := range fn.Recv.List {
				for _, name := range field.Names {
					recordFieldType(name.Name, field.Type)
				}
			}
		}
		if fn.Type.Params != nil {
			for _, field := range fn.Type.Params.List {
				for _, name := range field.Names {
					recordFieldType(name.Name, field.Type)
				}
			}
		}

		var isSQLExpr func(ast.Expr) bool
		isSQLExpr = func(expr ast.Expr) bool {
			if expr == nil {
				return false
			}
			switch e := ast.Unparen(expr).(type) {
			case *ast.Ident:
				return sqlVars[e.Name]
			case *ast.SelectorExpr:
				if id, ok := ast.Unparen(e.X).(*ast.Ident); ok {
					if stName, ok := structVars[id.Name]; ok && info.structs[stName][e.Sel.Name] {
						return true
					}
				}
				return false
			case *ast.CallExpr:
				switch cf := ast.Unparen(e.Fun).(type) {
				case *ast.SelectorExpr:
					if id, ok := ast.Unparen(cf.X).(*ast.Ident); ok {
						if sqlAliases[id.Name] && (cf.Sel.Name == "Open" || cf.Sel.Name == "OpenDB") {
							return true
						}
					}
					if isSQLExpr(cf.X) {
						switch cf.Sel.Name {
						case "Conn", "Begin", "BeginTx", "Prepare", "PrepareContext":
							return true
						}
					}
				case *ast.Ident:
					if sqlDot && (cf.Name == "Open" || cf.Name == "OpenDB") {
						return true
					}
					if info.funcs[cf.Name] {
						return true
					}
				}
			}
			return false
		}

		// Track local SQL variables assigned inside the function before checking calls.
		var walkStmt func(stmt ast.Stmt, inCleanup bool)
		var walkExpr func(expr ast.Expr, inCleanup bool)
		var walkBlock func(block *ast.BlockStmt, inCleanup bool)

		walkExpr = func(expr ast.Expr, inCleanup bool) {
			if expr == nil {
				return
			}
			switch e := expr.(type) {
			case *ast.FuncLit:
				walkBlock(e.Body, inCleanup)
			case *ast.CallExpr:
				cleanupArg := inCleanup || isCleanupCall(e, testingVars)
				for _, arg := range e.Args {
					walkExpr(arg, cleanupArg)
				}
				walkExpr(e.Fun, inCleanup)
			case *ast.UnaryExpr:
				walkExpr(e.X, inCleanup)
			case *ast.BinaryExpr:
				walkExpr(e.X, inCleanup)
				walkExpr(e.Y, inCleanup)
			case *ast.ParenExpr:
				walkExpr(e.X, inCleanup)
			case *ast.CompositeLit:
				for _, elt := range e.Elts {
					walkExpr(elt, inCleanup)
				}
			case *ast.KeyValueExpr:
				walkExpr(e.Key, inCleanup)
				walkExpr(e.Value, inCleanup)
			}
		}

		checkAssign := func(s *ast.AssignStmt, inCleanup bool) {
			if len(s.Rhs) == 1 {
				rhs := s.Rhs[0]
				if call, ok := ast.Unparen(rhs).(*ast.CallExpr); ok {
					if len(s.Lhs) >= 1 && isSQLExpr(call) {
						if id, ok := ast.Unparen(s.Lhs[0]).(*ast.Ident); ok && id.Name != "_" {
							sqlVars[id.Name] = true
						}
					}
					if !inCleanup && isSQLExecCall(call, isSQLExpr) && len(s.Lhs) == 2 && isBlankIdent(s.Lhs[1]) {
						fail(s, "discarded SQL Exec/ExecContext error in test outside cleanup")
					}
				}
			}
			for _, rhs := range s.Rhs {
				walkExpr(rhs, inCleanup)
			}
		}

		walkStmt = func(stmt ast.Stmt, inCleanup bool) {
			if stmt == nil {
				return
			}
			switch s := stmt.(type) {
			case *ast.BlockStmt:
				walkBlock(s, inCleanup)
			case *ast.DeferStmt:
				if s.Call != nil {
					walkExpr(s.Call, true)
				}
			case *ast.GoStmt:
				if s.Call != nil {
					walkExpr(s.Call, inCleanup)
				}
			case *ast.DeclStmt:
				if gd, ok := s.Decl.(*ast.GenDecl); ok {
					for _, spec := range gd.Specs {
						vs, ok := spec.(*ast.ValueSpec)
						if !ok {
							continue
						}
						for _, name := range vs.Names {
							recordFieldType(name.Name, vs.Type)
						}
						for _, val := range vs.Values {
							walkExpr(val, inCleanup)
						}
					}
				}
			case *ast.AssignStmt:
				checkAssign(s, inCleanup)
			case *ast.ExprStmt:
				if call, ok := ast.Unparen(s.X).(*ast.CallExpr); ok {
					if !inCleanup && isSQLExecCall(call, isSQLExpr) {
						fail(s, "discarded SQL Exec/ExecContext error in test outside cleanup")
					}
				}
				walkExpr(s.X, inCleanup)
			case *ast.IfStmt:
				walkStmt(s.Init, inCleanup)
				walkExpr(s.Cond, inCleanup)
				walkBlock(s.Body, inCleanup)
				walkStmt(s.Else, inCleanup)
			case *ast.ForStmt:
				walkStmt(s.Init, inCleanup)
				walkExpr(s.Cond, inCleanup)
				walkStmt(s.Post, inCleanup)
				walkBlock(s.Body, inCleanup)
			case *ast.RangeStmt:
				walkExpr(s.X, inCleanup)
				walkBlock(s.Body, inCleanup)
			case *ast.SwitchStmt:
				walkStmt(s.Init, inCleanup)
				walkExpr(s.Tag, inCleanup)
				walkBlock(s.Body, inCleanup)
			case *ast.TypeSwitchStmt:
				walkStmt(s.Init, inCleanup)
				walkStmt(s.Assign, inCleanup)
				walkBlock(s.Body, inCleanup)
			case *ast.CaseClause:
				for _, e := range s.List {
					walkExpr(e, inCleanup)
				}
				for _, b := range s.Body {
					walkStmt(b, inCleanup)
				}
			case *ast.SelectStmt:
				walkBlock(s.Body, inCleanup)
			case *ast.CommClause:
				walkStmt(s.Comm, inCleanup)
				for _, b := range s.Body {
					walkStmt(b, inCleanup)
				}
			case *ast.ReturnStmt:
				for _, r := range s.Results {
					walkExpr(r, inCleanup)
				}
			case *ast.LabeledStmt:
				walkStmt(s.Stmt, inCleanup)
			case *ast.SendStmt:
				walkExpr(s.Chan, inCleanup)
				walkExpr(s.Value, inCleanup)
			}
		}

		walkBlock = func(block *ast.BlockStmt, inCleanup bool) {
			if block == nil {
				return
			}
			for _, s := range block.List {
				walkStmt(s, inCleanup)
			}
		}

		walkBlock(fn.Body, false)
	}
	return nil
}

func TestTestQualityGuards(t *testing.T) {
	dirFiles := map[string][]string{}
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
		slash := filepath.ToSlash(path)
		dir := filepath.ToSlash(filepath.Dir(path))
		dirFiles[dir] = append(dirFiles[dir], slash)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	report := func(s string) { t.Error(s) }
	for _, files := range dirFiles {
		pkgSQL := newSQLTypeInfo()
		for _, path := range files {
			fset := token.NewFileSet()
			file, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
			if err != nil {
				t.Fatal(err)
			}
			collectSQLTypeInfo(file, pkgSQL)
		}
		for _, path := range files {
			if err := scanTestQuality(path, nil, pkgSQL, report); err != nil {
				t.Fatal(err)
			}
		}
	}
}

func TestTestQualityGuardDiagnostics(t *testing.T) {
	for _, tc := range []struct {
		name string
		path string
		body string
		want string
	}{
		// Discarded SQL Exec / ExecContext errors outside cleanup.
		{
			name: "discarded Exec both results",
			path: "pkg/a_test.go",
			body: `import ("database/sql"; "testing")
func TestA(t *testing.T) { var db *sql.DB; _, _ = db.Exec("INSERT INTO t VALUES (1)") }`,
			want: "discarded SQL Exec/ExecContext error",
		},
		{
			name: "discarded ExecContext error only",
			path: "pkg/a_test.go",
			body: `import ("context"; "database/sql"; "testing")
func TestA(t *testing.T) { var db *sql.DB; res, _ := db.ExecContext(context.Background(), "DELETE FROM t"); _ = res }`,
			want: "discarded SQL Exec/ExecContext error",
		},
		{
			name: "discarded Exec as bare expression",
			path: "pkg/a_test.go",
			body: `import ("database/sql"; "testing")
func TestA(t *testing.T) { var db *sql.DB; db.Exec("INSERT INTO t VALUES (1)") }`,
			want: "discarded SQL Exec/ExecContext error",
		},
		{
			name: "discarded Exec via sql alias and sql.Open",
			path: "pkg/a_test.go",
			body: `import (dbsql "database/sql"; "testing")
func TestA(t *testing.T) { conn, _ := dbsql.Open("sqlite", ":memory:"); _, _ = conn.Exec("CREATE TABLE t (id INT)") }`,
			want: "discarded SQL Exec/ExecContext error",
		},
		{
			name: "discarded Exec inside non-cleanup goroutine",
			path: "pkg/a_test.go",
			body: `import ("database/sql"; "testing")
func TestA(t *testing.T) { var db *sql.DB; go func() { _, _ = db.Exec("INSERT INTO t VALUES (1)") }() }`,
			want: "discarded SQL Exec/ExecContext error",
		},
		// Legitimate SQL uses.
		{
			name: "checked Exec error ignoring result",
			path: "pkg/a_test.go",
			body: `import ("database/sql"; "testing")
func TestA(t *testing.T) { var db *sql.DB; if _, err := db.Exec("INSERT INTO t VALUES (1)"); err != nil { t.Fatal(err) } }`,
			want: "",
		},
		{
			name: "discarded Exec inside t.Cleanup",
			path: "pkg/a_test.go",
			body: `import ("database/sql"; "testing")
func TestA(t *testing.T) { var db *sql.DB; t.Cleanup(func() { _, _ = db.Exec("DROP TABLE t") }) }`,
			want: "",
		},
		{
			name: "discarded Exec inside defer",
			path: "pkg/a_test.go",
			body: `import ("database/sql"; "testing")
func TestA(t *testing.T) { var db *sql.DB; defer db.Exec("SELECT RELEASE_LOCK('x')") }`,
			want: "",
		},
		{
			name: "unrelated non-SQL Exec method",
			path: "pkg/a_test.go",
			body: `import "testing"
type fake struct{}
func (fake) Exec(string) (int, error) { return 0, nil }
func TestA(t *testing.T) { var f fake; _, _ = f.Exec("noop") }`,
			want: "",
		},
		{
			name: "comment and string mentioning Exec",
			path: "pkg/a_test.go",
			body: `import ("database/sql"; "testing")
func TestA(t *testing.T) { var _ *sql.DB; _ = "_, _ = db.Exec(\"x\")" /* _, _ = db.Exec("x") */ }`,
			want: "",
		},
		// Rapid wrapper bypass and production test-helper imports.
		{
			name: "direct rapid.Check bypass",
			path: "pkg/prop_test.go",
			body: `import ("testing"; "pgregory.net/rapid")
func TestProp(t *testing.T) { rapid.Check(t, func(rt *rapid.T) {}) }`,
			want: "bypasses internal/testprop",
		},
		{
			name: "aliased rapid.Check bypass",
			path: "pkg/prop_test.go",
			body: `import ("testing"; r "pgregory.net/rapid")
func TestProp(t *testing.T) { r.Check(t, func(rt *r.T) {}) }`,
			want: "bypasses internal/testprop",
		},
		{
			name: "dot-imported rapid Check bypass",
			path: "pkg/prop_test.go",
			body: `import ("testing"; . "pgregory.net/rapid")
func TestProp(t *testing.T) { Check(t, func(rt *T) {}) }`,
			want: "bypasses internal/testprop",
		},
		{
			name: "legitimate testprop.Check with rapid.T",
			path: "pkg/prop_test.go",
			body: `import ("testing"; "pgregory.net/rapid"; "github.com/niks0501/arboveil/internal/testprop")
func TestProp(t *testing.T) { testprop.Check(t, func(rt *rapid.T) { _ = rapid.Int().Draw(rt, "n") }) }`,
			want: "",
		},
		{
			name: "unrelated Check call without rapid import",
			path: "pkg/a_test.go",
			body: `import "testing"
type checker struct{}
func (checker) Check(*testing.T, func()) {}
func TestA(t *testing.T) { var rapid checker; rapid.Check(t, func() {}) }`,
			want: "",
		},
		{
			name: "production imports internal/testprop",
			path: "internal/pkg/prod.go",
			body: `import _ "github.com/niks0501/arboveil/internal/testprop"`,
			want: "production imports internal/testprop",
		},
		{
			name: "production imports rapid",
			path: "internal/pkg/prod.go",
			body: `import _ "pgregory.net/rapid"`,
			want: "production imports pgregory.net/rapid",
		},
		{
			name: "production imports testing",
			path: "internal/pkg/prod.go",
			body: `import _ "testing"`,
			want: "production imports testing",
		},
		{
			name: "testprop itself may import rapid and testing",
			path: "internal/testprop/testprop.go",
			body: `import ("testing"; "pgregory.net/rapid")
func Check(t *testing.T, prop func(*rapid.T)) { rapid.Check(t, prop) }`,
			want: "",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var got []string
			if err := scanTestQuality(tc.path, "package app\n"+tc.body, nil, func(s string) { got = append(got, s) }); err != nil {
				t.Fatal(err)
			}
			joined := strings.Join(got, "\n")
			if tc.want == "" && len(got) != 0 {
				t.Fatalf("expected no error, got %v", got)
			}
			if tc.want != "" && !strings.Contains(joined, tc.want) {
				t.Fatalf("want %q, got %v", tc.want, got)
			}
		})
	}
}
