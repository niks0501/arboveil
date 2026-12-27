package db

import (
	"fmt"
	"strings"
	"testing"

	"github.com/niks0501/arboveil/internal/testprop"
	"pgregory.net/rapid"
)

func genSQLIdent(t *rapid.T, label string) string {
	return rapid.StringMatching(`[a-z][a-z0-9_]{1,12}`).Draw(t, label)
}

func randomCase(t *rapid.T, s string) string {
	if rapid.Bool().Draw(t, "upper_case") {
		return strings.ToUpper(s)
	}
	return s
}

// Intent: MySQL DDL schema rebinding keeps string literals, comments, and
// non-leading qualified chains byte-identical, rebinds every leading src
// qualifier to backtick-quoted dst, and is idempotent.
func TestPropRebindPreservesProtectedTokensAndRebindsLeadingSrc(t *testing.T) {
	testprop.Check(t, func(t *rapid.T) {
		src := genSQLIdent(t, "src")
		dst := src + "_av_" + rapid.StringMatching(`[a-z0-9_]{2,8}`).Draw(t, "dst_suffix")
		other := "other_" + genSQLIdent(t, "other")
		tbl := genSQLIdent(t, "tbl")
		col := genSQLIdent(t, "col")

		nParts := rapid.IntRange(2, 12).Draw(t, "n_parts")
		inParts := make([]string, 0, nParts)
		wantParts := make([]string, 0, nParts)

		for range nParts {
			sp1 := rapid.SampledFrom([]string{"", " "}).Draw(t, "sp1")
			sp2 := rapid.SampledFrom([]string{"", " "}).Draw(t, "sp2")
			switch rapid.IntRange(0, 6).Draw(t, "part_kind") {
			case 0:
				// Single-quoted string literal (including '' and \' escapes) mentioning src.tbl.
				lit := fmt.Sprintf("'%s.%s ''%s.%s'' \\'%s.%s\\''", src, tbl, src, col, src, tbl)
				inParts = append(inParts, lit)
				wantParts = append(wantParts, lit)
			case 1:
				// Double-quoted string literal mentioning src.tbl.
				lit := fmt.Sprintf(`"%s.%s ""%s.%s"""`, src, tbl, src, col)
				inParts = append(inParts, lit)
				wantParts = append(wantParts, lit)
			case 2:
				// Block comment mentioning src.tbl.
				cmt := fmt.Sprintf("/* %s.%s `%s`.`%s` */", src, tbl, src, col)
				inParts = append(inParts, cmt)
				wantParts = append(wantParts, cmt)
			case 3:
				// Line comments (-- and #) mentioning src.tbl.
				prefix := rapid.SampledFrom([]string{"-- ", "#"}).Draw(t, "line_cmt_pfx")
				cmt := fmt.Sprintf("%s%s.%s `%s`.`%s`\n", prefix, src, tbl, src, col)
				inParts = append(inParts, cmt)
				wantParts = append(wantParts, cmt)
			case 4:
				// Non-leading qualified chain: other.src.col must stay byte-identical.
				quoted := rapid.Bool().Draw(t, "non_leading_quoted")
				var chain string
				if quoted {
					chain = fmt.Sprintf("`%s`%s.%s`%s`%s.%s`%s`", other, sp1, sp2, src, sp1, sp2, col)
				} else {
					chain = fmt.Sprintf("%s%s.%s%s%s.%s%s", other, sp1, sp2, src, sp1, sp2, col)
				}
				inParts = append(inParts, chain)
				wantParts = append(wantParts, chain)
			case 5:
				// Leading unquoted src qualifier (case-insensitive) must rebind to ident(dst).
				tail := fmt.Sprintf("%s.%s%s", sp1, sp2, tbl)
				if rapid.Bool().Draw(t, "three_part") {
					tail += "." + col
				}
				inParts = append(inParts, randomCase(t, src)+tail)
				wantParts = append(wantParts, ident(dst)+tail)
			default:
				// Leading backtick-quoted src qualifier (case-insensitive) must rebind to ident(dst).
				tail := fmt.Sprintf("%s.%s`%s`", sp1, sp2, tbl)
				if rapid.Bool().Draw(t, "star_tail") {
					tail = sp1 + "." + sp2 + "*"
				}
				inParts = append(inParts, "`"+randomCase(t, src)+"`"+tail)
				wantParts = append(wantParts, ident(dst)+tail)
			}
		}

		ddl := "SELECT " + strings.Join(inParts, ", ")
		want := "SELECT " + strings.Join(wantParts, ", ")

		got := rebind(ddl, src, dst)
		if got != want {
			t.Fatalf("rebind mismatch:\n  ddl:  %q\n  got:  %q\n  want: %q", ddl, got, want)
		}
		// Idempotence: rebinding an already-rebound DDL changes nothing.
		if again := rebind(got, src, dst); again != got {
			t.Fatalf("rebind not idempotent:\n  first:  %q\n  second: %q", got, again)
		}
	})
}

// Intent: rebind never panics on arbitrary SQL text and is always idempotent
// when src and dst are distinct identifiers.
func TestPropRebindArbitraryTextIdempotent(t *testing.T) {
	testprop.Check(t, func(t *rapid.T) {
		src := genSQLIdent(t, "src")
		dst := src + "_av_" + rapid.StringMatching(`[a-z0-9_]{2,8}`).Draw(t, "dst_suffix")
		ddl := rapid.StringN(0, 200, 200).Draw(t, "ddl")
		if rapid.Bool().Draw(t, "append_ref") {
			ddl = ddl + "\nSELECT " + src + ".t"
		}

		once := rebind(ddl, src, dst)
		twice := rebind(once, src, dst)
		if twice != once {
			t.Fatalf("rebind not idempotent on arbitrary input %q:\n  once:  %q\n  twice: %q", ddl, once, twice)
		}
		// Without any case-insensitive mention of src, rebind must be a no-op.
		if !strings.Contains(strings.ToLower(ddl), strings.ToLower(src)) && once != ddl {
			t.Fatalf("rebind altered DDL without %q:\n  in:  %q\n  out: %q", src, ddl, once)
		}
	})
}
