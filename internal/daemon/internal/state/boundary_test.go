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
	"strconv"
	"strings"
	"testing"
)

// Enforces the single-daemon-writer invariant: no production Go file outside
// internal/daemon/internal/state may import a SQLite driver, open a SQLite
// connection, or access state.db, except the two narrow allowlisted helpers
// (user SQLite clones in internal/db/db.go and read-only os.Stat in
// internal/cli/hook.go).
func TestSingleStateWriterBoundary(t *testing.T) {
	root := findRepoRoot(t)
	violations, scanned, err := checkStateWriterBoundary(root)
	if err != nil {
		t.Fatalf("checkStateWriterBoundary(%s): %v", root, err)
	}
	if scanned == 0 {
		t.Fatalf("expected to scan production Go files under %s, found 0", root)
	}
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

func checkStateWriterBoundary(root string) (violations []string, scanned int, err error) {
	fset := token.NewFileSet()
	err = filepath.WalkDir(root, func(filePath string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		name := d.Name()
		if d.IsDir() {
			if filePath != root && (strings.HasPrefix(name, ".") || name == "vendor" || name == "node_modules" || name == "testdata") {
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
		if strings.HasPrefix(rel, "internal/daemon/internal/state/") {
			return nil
		}
		scanned++

		file, parseErr := parser.ParseFile(fset, filePath, nil, 0)
		if parseErr != nil {
			return parseErr
		}
		violations = append(violations, checkFileStateBoundary(fset, file, rel)...)
		return nil
	})
	return violations, scanned, err
}

func checkFileStateBoundary(fset *token.FileSet, file *ast.File, rel string) []string {
	var violations []string
	sqlAliases := map[string]bool{}
	osAliases := map[string]bool{}
	filepathAliases := map[string]bool{}
	sqlDotImport := false

	for _, imp := range file.Imports {
		impPath, err := strconv.Unquote(imp.Path.Value)
		if err != nil {
			continue
		}
		if isSQLiteDriverImport(impPath) && rel != "internal/db/db.go" {
			pos := fset.Position(imp.Pos())
			violations = append(violations, fmt.Sprintf(
				"%s:%d: forbidden SQLite driver import %q outside internal/daemon/internal/state (route registry access through internal/daemon/internal/state; allowlisted user clone helper: internal/db/db.go)",
				rel, pos.Line, impPath,
			))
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
		switch node := n.(type) {
		case *ast.CallExpr:
			if rel != "internal/db/db.go" && isSQLOpenCall(node, sqlAliases, sqlDotImport) && len(node.Args) >= 1 {
				if driver, ok := resolveStringExpr(node.Args[0], stringConsts); ok && strings.Contains(strings.ToLower(driver), "sqlite") {
					pos := fset.Position(node.Pos())
					violations = append(violations, fmt.Sprintf(
						"%s:%d: forbidden sql.Open(%q, ...) outside internal/daemon/internal/state (route registry access through internal/daemon/internal/state; allowlisted user clone helper: internal/db/db.go)",
						rel, pos.Line, driver,
					))
				}
			}
		case *ast.BasicLit:
			if node.Kind == token.STRING && !isImportSpecParent(parents) {
				if val, err := strconv.Unquote(node.Value); err == nil && strings.Contains(strings.ToLower(val), "state.db") {
					if !(rel == "internal/cli/hook.go" && isReadOnlyOSStat(parents, node, osAliases, filepathAliases)) {
						pos := fset.Position(node.Pos())
						violations = append(violations, fmt.Sprintf(
							"%s:%d: forbidden state.db access %q outside internal/daemon/internal/state (route state persistence through internal/daemon/internal/state and daemon RPCs)",
							rel, pos.Line, val,
						))
					}
				}
			}
		}
		parents = append(parents, n)
		return true
	})

	return violations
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

func isSQLOpenCall(call *ast.CallExpr, sqlAliases map[string]bool, sqlDotImport bool) bool {
	if isPkgCall(call, sqlAliases, "Open") {
		return true
	}
	if sqlDotImport {
		if ident, ok := call.Fun.(*ast.Ident); ok && ident.Name == "Open" {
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

func isImportSpecParent(parents []ast.Node) bool {
	if len(parents) == 0 {
		return false
	}
	_, ok := parents[len(parents)-1].(*ast.ImportSpec)
	return ok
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
