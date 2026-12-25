package state

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
)

const stateDir = "internal/daemon/internal/state/"

// Each map is keyed by repo-relative slash path; the value is why the file is
// exempt. Staleness is enforced by checkAllowlistStaleness: an entry whose file
// disappears or stops using its exempted API fails the test.
type boundaryRules struct {
	// databaseSQL: files that may import database/sql.
	databaseSQL map[string]string
	// sqliteDriver: files that may import a SQLite driver, call sql.OpenDB, or
	// pass a non-constant driver name to sql.Open.
	sqliteDriver map[string]string
	// stateDBStat: files that may name state.db, only as an os.Stat argument.
	stateDBStat map[string]string
}

var productionRules = boundaryRules{
	databaseSQL: map[string]string{
		"internal/db/db.go":       "provisions user SQLite, Postgres and MySQL databases; never opens state.db",
		"internal/db/clone.go":    "clones MySQL schemas through database/sql; imports no SQLite driver",
		"internal/db/postgres.go": "provisions user Postgres databases; never opens state.db",
		"internal/db/gc.go":       "lists and drops derived user databases; never opens state.db",
	},
	sqliteDriver: map[string]string{
		"internal/db/db.go": "user SQLite Online Backup of the configured golden database",
	},
	stateDBStat: map[string]string{
		"internal/cli/hook.go": "read-only os.Stat existence check on the daemon registry",
	},
}

// Enforces the single-daemon-writer invariant: no production Go file outside
// internal/daemon/internal/state may import database/sql or a SQLite driver,
// open a connection through sql.Open or sql.OpenDB with a SQLite or unresolved
// driver, or name state.db, except the documented allowlists above.
func TestSingleStateWriterBoundary(t *testing.T) {
	root := findRepoRoot(t)
	res, err := checkStateWriterBoundary(root, productionRules)
	if err != nil {
		t.Fatalf("checkStateWriterBoundary(%s): %v", root, err)
	}
	if res.scanned == 0 {
		t.Fatalf("expected to scan production Go files under %s, found 0", root)
	}
	violations := append(res.violations, checkAllowlistStaleness(root, productionRules, res)...)
	if len(violations) > 0 {
		t.Fatalf("single-state-writer boundary violations:\n%s", strings.Join(violations, "\n"))
	}
}

func findRepoRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatalf("could not locate go.mod above %s", dir)
		}
		dir = parent
	}
}

type boundaryResult struct {
	violations []string
	scanned    int
	// Exemptions each allowlisted file actually used, keyed like the rules maps.
	usedDatabaseSQL  map[string]bool
	usedSQLiteDriver map[string]bool
	usedStateDBStat  map[string]bool
}

func checkStateWriterBoundary(root string, rules boundaryRules) (*boundaryResult, error) {
	res := &boundaryResult{
		usedDatabaseSQL:  map[string]bool{},
		usedSQLiteDriver: map[string]bool{},
		usedStateDBStat:  map[string]bool{},
	}
	fset := token.NewFileSet()
	err := filepath.WalkDir(root, func(filePath string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		name := d.Name()
		if d.IsDir() {
			if filePath == root {
				return nil
			}
			rel, relErr := filepath.Rel(root, filePath)
			if relErr != nil {
				return relErr
			}
			if strings.HasPrefix(name, ".") || name == "vendor" || name == "node_modules" || name == "testdata" || filepath.ToSlash(rel) == "bench" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			return nil
		}
		rel, relErr := filepath.Rel(root, filePath)
		if relErr != nil {
			return relErr
		}
		rel = filepath.ToSlash(rel)
		if strings.HasPrefix(rel, stateDir) {
			return nil
		}
		res.scanned++

		file, parseErr := parser.ParseFile(fset, filePath, nil, 0)
		if parseErr != nil {
			return parseErr
		}
		checkFileStateBoundary(fset, file, rel, rules, res)
		return nil
	})
	return res, err
}

func checkFileStateBoundary(fset *token.FileSet, file *ast.File, rel string, rules boundaryRules, res *boundaryResult) {
	_, sqlAllowed := rules.databaseSQL[rel]
	_, driverAllowed := rules.sqliteDriver[rel]
	_, statAllowed := rules.stateDBStat[rel]
	report := func(pos token.Pos, format string, args ...any) {
		res.violations = append(res.violations, fmt.Sprintf("%s:%d: %s", rel, fset.Position(pos).Line, fmt.Sprintf(format, args...)))
	}

	sqlAliases := map[string]bool{}
	osAliases := map[string]bool{}
	filepathAliases := map[string]bool{}
	sqlDotImport := false

	for _, imp := range file.Imports {
		impPath, err := strconv.Unquote(imp.Path.Value)
		if err != nil {
			continue
		}
		if impPath == "database/sql" {
			if sqlAllowed {
				res.usedDatabaseSQL[rel] = true
			} else {
				report(imp.Pos(), "forbidden database/sql import outside %s (route state persistence through that package; allowlist: productionRules.databaseSQL)", strings.TrimSuffix(stateDir, "/"))
			}
		}
		if isSQLiteDriverImport(impPath) {
			if driverAllowed {
				res.usedSQLiteDriver[rel] = true
			} else {
				report(imp.Pos(), "forbidden SQLite driver import %q outside %s (allowlist: productionRules.sqliteDriver)", impPath, strings.TrimSuffix(stateDir, "/"))
			}
		}
		localName := path.Base(impPath)
		if imp.Name != nil {
			localName = imp.Name.Name
		}
		switch impPath {
		case "database/sql":
			if localName == "." {
				sqlDotImport = true
			} else if localName != "_" {
				sqlAliases[localName] = true
			}
		case "os":
			if localName != "_" && localName != "." {
				osAliases[localName] = true
			}
		case "path/filepath":
			if localName != "_" && localName != "." {
				filepathAliases[localName] = true
			}
		}
	}

	stringConsts := collectStringConsts(file)

	var parents []ast.Node
	ast.Inspect(file, func(n ast.Node) bool {
		if n == nil {
			parents = parents[:len(parents)-1]
			return false
		}
		descend := true
		switch node := n.(type) {
		case *ast.ImportSpec:
			// Import paths are checked above; "modernc.org/sqlite" is not a state.db name.
			return false
		case *ast.CallExpr:
			if !driverAllowed {
				if isSQLFuncCall(node, sqlAliases, sqlDotImport, "OpenDB") {
					report(node.Pos(), "forbidden sql.OpenDB outside %s: its connector cannot be proven non-SQLite (allowlist: productionRules.sqliteDriver)", strings.TrimSuffix(stateDir, "/"))
				}
				if isSQLFuncCall(node, sqlAliases, sqlDotImport, "Open") && len(node.Args) >= 1 {
					if driver, ok := resolveStringExpr(node.Args[0], stringConsts); !ok {
						report(node.Pos(), "forbidden sql.Open with unresolved driver expression outside %s: it could name SQLite (allowlist: productionRules.sqliteDriver)", strings.TrimSuffix(stateDir, "/"))
					} else if strings.Contains(strings.ToLower(driver), "sqlite") {
						report(node.Pos(), "forbidden sql.Open(%q, ...) outside %s (allowlist: productionRules.sqliteDriver)", driver, strings.TrimSuffix(stateDir, "/"))
					}
				}
			}
		case *ast.BasicLit, *ast.BinaryExpr:
			if val, ok := resolveStringExpr(node.(ast.Expr), stringConsts); ok && strings.Contains(strings.ToLower(val), "state.db") {
				if statAllowed && isReadOnlyOSStat(parents, node.(ast.Expr), osAliases, filepathAliases) {
					res.usedStateDBStat[rel] = true
				} else {
					report(n.Pos(), "forbidden state.db access %q outside %s (route state persistence through that package and daemon RPCs; allowlist: productionRules.stateDBStat, os.Stat only)", val, strings.TrimSuffix(stateDir, "/"))
				}
				descend = false
			}
		}
		parents = append(parents, n)
		if !descend {
			// Children are skipped, so ast.Inspect will not send the closing nil.
			parents = parents[:len(parents)-1]
		}
		return descend
	})
}

// checkAllowlistStaleness fails an exemption whose file is gone or no longer
// uses the API it was exempted for, so a removed need cannot leave an open door.
func checkAllowlistStaleness(root string, rules boundaryRules, res *boundaryResult) []string {
	var out []string
	check := func(list string, m map[string]string, used map[string]bool, api string) {
		keys := make([]string, 0, len(m))
		for k := range m {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, rel := range keys {
			if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(rel))); err != nil {
				out = append(out, fmt.Sprintf("stale allowlist %s: %s no longer exists; remove the entry", list, rel))
			} else if !used[rel] {
				out = append(out, fmt.Sprintf("stale allowlist %s: %s no longer uses %s; remove the entry", list, rel, api))
			}
		}
	}
	check("databaseSQL", rules.databaseSQL, res.usedDatabaseSQL, "database/sql")
	check("sqliteDriver", rules.sqliteDriver, res.usedSQLiteDriver, "a SQLite driver import")
	check("stateDBStat", rules.stateDBStat, res.usedStateDBStat, "os.Stat on state.db")
	return out
}

func isSQLiteDriverImport(importPath string) bool {
	return strings.Contains(strings.ToLower(importPath), "sqlite")
}

func collectStringConsts(file *ast.File) map[string]string {
	consts := map[string]string{}
	for _, decl := range file.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok || gen.Tok != token.CONST {
			continue
		}
		for _, spec := range gen.Specs {
			vs, ok := spec.(*ast.ValueSpec)
			if !ok {
				continue
			}
			for i, name := range vs.Names {
				if i >= len(vs.Values) {
					continue
				}
				if s, ok := resolveStringExpr(vs.Values[i], consts); ok {
					consts[name.Name] = s
				}
			}
		}
	}
	return consts
}

func resolveStringExpr(expr ast.Expr, consts map[string]string) (string, bool) {
	switch e := expr.(type) {
	case *ast.BasicLit:
		if e.Kind == token.STRING {
			s, err := strconv.Unquote(e.Value)
			return s, err == nil
		}
	case *ast.ParenExpr:
		return resolveStringExpr(e.X, consts)
	case *ast.Ident:
		s, ok := consts[e.Name]
		return s, ok
	case *ast.BinaryExpr:
		if e.Op == token.ADD {
			left, lok := resolveStringExpr(e.X, consts)
			right, rok := resolveStringExpr(e.Y, consts)
			if lok && rok {
				return left + right, true
			}
		}
	}
	return "", false
}

func isSQLFuncCall(call *ast.CallExpr, sqlAliases map[string]bool, sqlDotImport bool, funcName string) bool {
	if isPkgCall(call, sqlAliases, funcName) {
		return true
	}
	if sqlDotImport {
		if ident, ok := call.Fun.(*ast.Ident); ok && ident.Name == funcName {
			return true
		}
	}
	return false
}

func isPkgCall(call *ast.CallExpr, aliases map[string]bool, funcName string) bool {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != funcName {
		return false
	}
	ident, ok := sel.X.(*ast.Ident)
	return ok && aliases[ident.Name]
}

func isReadOnlyOSStat(parents []ast.Node, lit ast.Expr, osAliases, filepathAliases map[string]bool) bool {
	if len(parents) == 0 {
		return false
	}
	parentCall, ok := parents[len(parents)-1].(*ast.CallExpr)
	if !ok || !containsArg(parentCall.Args, lit) {
		return false
	}
	if isPkgCall(parentCall, osAliases, "Stat") {
		return true
	}
	if !isPkgCall(parentCall, filepathAliases, "Join") || len(parents) < 2 {
		return false
	}
	grandparentCall, ok := parents[len(parents)-2].(*ast.CallExpr)
	if !ok || !containsArg(grandparentCall.Args, parentCall) {
		return false
	}
	return isPkgCall(grandparentCall, osAliases, "Stat")
}

func containsArg(args []ast.Expr, target ast.Expr) bool {
	for _, arg := range args {
		if arg == target {
			return true
		}
	}
	return false
}

// Self-tests: synthetic trees prove the scanner rejects each bypass the
// allowlists must not admit, and that the three real exempt files pass.

func writeTree(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for rel, src := range files {
		full := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func scanTree(t *testing.T, files map[string]string) []string {
	t.Helper()
	root := writeTree(t, files)
	res, err := checkStateWriterBoundary(root, productionRules)
	if err != nil {
		t.Fatalf("scan: %v", err)
	}
	return res.violations
}

func requireViolation(t *testing.T, violations []string, want string) {
	t.Helper()
	for _, v := range violations {
		if strings.Contains(v, want) {
			return
		}
	}
	t.Fatalf("expected a violation containing %q, got %q", want, violations)
}

func TestBoundaryRejectsSQLiteDriverImport(t *testing.T) {
	v := scanTree(t, map[string]string{
		"internal/foo/foo.go": "package foo\n\nimport _ \"modernc.org/sqlite\"\n",
	})
	requireViolation(t, v, "forbidden SQLite driver import")
}

func TestBoundaryRejectsDynamicSQLOpen(t *testing.T) {
	v := scanTree(t, map[string]string{
		"internal/foo/foo.go": "package foo\n\nimport \"database/sql\"\n\nvar drv = \"sqlite\"\n\nfunc open(p string) { sql.Open(drv, p) }\n",
	})
	requireViolation(t, v, "forbidden database/sql import")
	requireViolation(t, v, "unresolved driver expression")
}

func TestBoundaryRejectsResolvedSQLiteOpenViaAliasAndConst(t *testing.T) {
	v := scanTree(t, map[string]string{
		"internal/foo/foo.go": "package foo\n\nimport s \"database/sql\"\n\nconst drv = \"sql\" + \"ite\"\n\nfunc open(p string) { s.Open(drv, p) }\n",
	})
	requireViolation(t, v, `forbidden sql.Open("sqlite"`)
}

func TestBoundaryRejectsSQLOpenDB(t *testing.T) {
	aliased := scanTree(t, map[string]string{
		"internal/foo/foo.go": "package foo\n\nimport s \"database/sql\"\n\nfunc open(c any) { s.OpenDB(nil) }\n",
	})
	requireViolation(t, aliased, "forbidden sql.OpenDB")
	dot := scanTree(t, map[string]string{
		"internal/foo/foo.go": "package foo\n\nimport . \"database/sql\"\n\nfunc open() { OpenDB(nil) }\n",
	})
	requireViolation(t, dot, "forbidden sql.OpenDB")
}

func TestBoundaryRejectsSplitStateDBName(t *testing.T) {
	lit := scanTree(t, map[string]string{
		"internal/foo/foo.go": "package foo\n\nvar p = \"state\" + \".db\"\n",
	})
	requireViolation(t, lit, "forbidden state.db access")
	cst := scanTree(t, map[string]string{
		"internal/foo/foo.go": "package foo\n\nconst base = \"state\"\nconst name = base + \".db\"\n",
	})
	requireViolation(t, cst, "forbidden state.db access")
}

func TestBoundaryRejectsStateDBInsideAllowlistedDBFiles(t *testing.T) {
	for _, rel := range []string{"internal/db/db.go", "internal/db/clone.go"} {
		v := scanTree(t, map[string]string{
			rel: "package db\n\nvar p = \"state.db\"\n",
		})
		requireViolation(t, v, rel+":3: forbidden state.db access")
	}
}

func TestBoundaryRejectsNonStatAccessInHook(t *testing.T) {
	v := scanTree(t, map[string]string{
		"internal/cli/hook.go": "package cli\n\nimport (\n\t\"os\"\n\t\"path/filepath\"\n)\n\nfunc f(h string) {\n\tos.OpenFile(filepath.Join(h, \"state.db\"), os.O_RDWR, 0)\n}\n",
	})
	requireViolation(t, v, "internal/cli/hook.go:9: forbidden state.db access")
}

func TestBoundaryRejectsStaleAllowlistEntries(t *testing.T) {
	// Files exist but use none of their exempted APIs; the third is missing.
	root := writeTree(t, map[string]string{
		"internal/db/db.go":    "package db\n",
		"internal/db/clone.go": "package db\n",
	})
	res, err := checkStateWriterBoundary(root, productionRules)
	if err != nil {
		t.Fatal(err)
	}
	stale := checkAllowlistStaleness(root, productionRules, res)
	requireViolation(t, stale, "databaseSQL: internal/db/db.go no longer uses database/sql")
	requireViolation(t, stale, "sqliteDriver: internal/db/db.go no longer uses a SQLite driver import")
	requireViolation(t, stale, "stateDBStat: internal/cli/hook.go no longer exists")
}

func TestBoundaryAcceptsRealAllowlistedFiles(t *testing.T) {
	repo := findRepoRoot(t)
	files := map[string]string{}
	for _, rel := range []string{"internal/db/db.go", "internal/db/clone.go", "internal/db/postgres.go", "internal/db/gc.go", "internal/cli/hook.go"} {
		src, err := os.ReadFile(filepath.Join(repo, filepath.FromSlash(rel)))
		if err != nil {
			t.Fatalf("read %s: %v", rel, err)
		}
		files[rel] = string(src)
	}
	root := writeTree(t, files)
	res, err := checkStateWriterBoundary(root, productionRules)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.violations) > 0 {
		t.Fatalf("real allowlisted files rejected:\n%s", strings.Join(res.violations, "\n"))
	}
	if stale := checkAllowlistStaleness(root, productionRules, res); len(stale) > 0 {
		t.Fatalf("real allowlisted files flagged stale:\n%s", strings.Join(stale, "\n"))
	}
}
