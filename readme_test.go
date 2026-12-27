package arboveil_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"regexp"
	"strings"
	"testing"
)

// README.md's contributor invariants cite specific files, not just package-wide test names.
func TestREADMEPromiseLinks(t *testing.T) {
	root, err := os.OpenRoot(".")
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	readme, err := root.ReadFile("README.md")
	if err != nil {
		t.Fatal(err)
	}

	_, table, ok := strings.Cut(string(readme), "| Promise | Code owner | Representative test |")
	if !ok {
		t.Fatal("README.md: missing contributor promise table")
	}
	link := regexp.MustCompile(`^\[([^]]+)\]\(([^)]+_test\.go)\)$`)
	name := regexp.MustCompile("^`(Test[A-Z0-9_]\\w*)`$")
	rows, checked := 0, 0
	for i, line := range strings.Split(table, "\n") {
		if i < 2 { // Remainder of the header and the Markdown separator.
			continue
		}
		if !strings.HasPrefix(line, "|") {
			break
		}
		cells := strings.Split(line, "|")
		if len(cells) < 5 {
			t.Fatalf("README.md: incomplete promise row: %s", line)
		}
		rows++
		promise := strings.TrimSpace(cells[1])
		for ref := range strings.SplitSeq(cells[3], ",") {
			parts := link.FindStringSubmatch(strings.TrimSpace(ref))
			if parts == nil {
				t.Errorf("README.md: %s: link each representative test to its _test.go file, got %q", promise, ref)
				continue
			}
			label, path := parts[1], parts[2]
			tests := testsInFile(t, root, path)
			for item := range strings.SplitSeq(label, " and ") {
				match := name.FindStringSubmatch(item)
				if match == nil || !tests[match[1]] {
					t.Errorf("README.md: %s: replace %s with a Go test declared in %s or update the link", promise, item, path)
					continue
				}
				checked++
			}
		}
	}
	t.Logf("Checked %d test names across %d README promises", checked, rows)
	if rows < 9 {
		t.Errorf("README.md: found %d contributor promises, want at least 9", rows)
	}
}

func testsInFile(t *testing.T, root *os.Root, path string) map[string]bool {
	t.Helper()
	src, err := root.ReadFile(path)
	if err != nil {
		t.Fatalf("README.md: update the test link: %v", err)
	}
	file, err := parser.ParseFile(token.NewFileSet(), path, src, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	tests := make(map[string]bool)
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Recv != nil || fn.Body == nil || fn.Type.TypeParams != nil {
			continue
		}
		if fn.Type.Params.NumFields() != 1 || fn.Type.Results.NumFields() != 0 {
			continue
		}
		ptr, ok := fn.Type.Params.List[0].Type.(*ast.StarExpr)
		if !ok {
			continue
		}
		if typ, ok := ptr.X.(*ast.SelectorExpr); ok && typ.Sel.Name == "T" {
			tests[fn.Name.Name] = true
		}
	}
	return tests
}
