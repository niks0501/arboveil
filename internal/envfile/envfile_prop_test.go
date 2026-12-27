package envfile

import (
	"fmt"
	"strings"
	"testing"

	"github.com/niks0501/arboveil/internal/config"
	"github.com/niks0501/arboveil/internal/redact"
	"github.com/niks0501/arboveil/internal/testprop"
	"pgregory.net/rapid"
)

func genEnvKey(t *rapid.T) string {
	return rapid.StringMatching(`[A-Z][A-Z0-9_]{0,14}`).Draw(t, "env_key")
}

func genEnvDocumentText(t *rapid.T, eol string) string {
	nLines := rapid.IntRange(0, 16).Draw(t, "n_lines")
	var parts []string
	for range nLines {
		kind := rapid.IntRange(0, 6).Draw(t, "line_kind")
		lead := rapid.SampledFrom([]string{"", " ", "  ", "\t"}).Draw(t, "lead")
		switch kind {
		case 0:
			parts = append(parts, "")
		case 1:
			comment := rapid.StringMatching(`[A-Za-z0-9 _.:/=-]{0,30}`).Draw(t, "comment")
			parts = append(parts, lead+"#"+comment)
		case 2:
			// Unquoted value without trailing spaces (Parse trims unquoted trailing whitespace).
			exp := rapid.SampledFrom([]string{"", "export ", "export\t"}).Draw(t, "export")
			key := genEnvKey(t)
			sep := rapid.SampledFrom([]string{"=", " = ", "= ", " ="}).Draw(t, "sep")
			val := rapid.StringMatching(`[A-Za-z0-9_.:/@+-]{0,20}`).Draw(t, "unquoted_val")
			inline := ""
			if rapid.Bool().Draw(t, "has_inline") {
				inline = " # " + rapid.StringMatching(`[A-Za-z0-9 _-]{0,16}`).Draw(t, "inline")
			}
			parts = append(parts, lead+exp+key+sep+val+inline)
		case 3:
			// Single-quoted single-line value.
			key := genEnvKey(t)
			val := rapid.StringMatching(`[A-Za-z0-9 _.:/=#"+-]{0,24}`).Draw(t, "sq_val")
			inline := rapid.SampledFrom([]string{"", " # note", "\t# tag"}).Draw(t, "sq_inline")
			parts = append(parts, lead+key+"='"+val+"'"+inline)
		case 4:
			// Double-quoted single-line value (including escaped quotes).
			key := genEnvKey(t)
			val := rapid.StringMatching(`[A-Za-z0-9 _.:/=#+-]{0,20}`).Draw(t, "dq_val")
			if rapid.Bool().Draw(t, "dq_escaped") {
				val += `\"inner\"`
			}
			inline := rapid.SampledFrom([]string{"", " # dq"}).Draw(t, "dq_inline")
			parts = append(parts, lead+key+`="`+val+`"`+inline)
		case 5:
			// Multiline quoted value (e.g., PEM block).
			key := genEnvKey(t)
			q := rapid.SampledFrom([]string{`"`, `'`}).Draw(t, "ml_quote")
			rows := rapid.IntRange(2, 4).Draw(t, "ml_rows")
			var ml []string
			for range rows {
				ml = append(ml, rapid.StringMatching(`[A-Za-z0-9 +/=-]{0,20}`).Draw(t, "ml_row"))
			}
			parts = append(parts, lead+key+"="+q+strings.Join(ml, eol)+q)
		default:
			// Raw unparsed line (no '=' or invalid key).
			parts = append(parts, rapid.StringMatching(`[A-Za-z0-9 _-]{1,20}`).Draw(t, "raw_line"))
		}
	}
	content := strings.Join(parts, eol)
	if content != "" && rapid.Bool().Draw(t, "trailing_eol") {
		content += eol
	}
	return content
}

// Intent: Parse(s).Render() == s losslessly across LF and CRLF files, comments,
// export prefixes, and multiline quoted values.
func TestPropEnvfileLosslessRoundTrip(t *testing.T) {
	testprop.Check(t, func(t *rapid.T) {
		eol := rapid.SampledFrom([]string{"\n", "\r\n"}).Draw(t, "eol")
		content := genEnvDocumentText(t, eol)

		doc := Parse(content)
		got := doc.Render()
		if got != content {
			t.Fatalf("Parse->Render round-trip mismatch:\n  in:  %q\n  out: %q", content, got)
		}
		// Re-parsing rendered output must yield the same key/value map and text.
		doc2 := Parse(got)
		if doc2.Render() != got {
			t.Fatalf("second Render mismatch:\n  first:  %q\n  second: %q", got, doc2.Render())
		}
		m1, m2 := doc.Map(), doc2.Map()
		if len(m1) != len(m2) {
			t.Fatalf("Map len diverged across round-trip: %d vs %d", len(m1), len(m2))
		}
		for k, v := range m1 {
			if m2[k] != v {
				t.Fatalf("key %q diverged across round-trip: %q vs %q", k, v, m2[k])
			}
		}
	})
}

// Intent: Set and Delete are idempotent, Delete removes all shadowed duplicates
// of a key, and Parse never panics on arbitrary text while preserving valid
// Map/Keys consistency.
func TestPropEnvfileSetDeleteIdempotenceAndArbitraryParse(t *testing.T) {
	testprop.Check(t, func(t *rapid.T) {
		eol := rapid.SampledFrom([]string{"\n", "\r\n"}).Draw(t, "eol")
		content := genEnvDocumentText(t, eol)
		doc := Parse(content)

		key := genEnvKey(t)
		val := rapid.StringMatching(`[A-Za-z0-9 _.:/@#+-]{0,24}`).Draw(t, "set_val")

		doc.Set(key, val)
		afterFirstSet := doc.Render()
		gotVal, ok := doc.Get(key)
		if !ok || gotVal != val {
			t.Fatalf("Get(%q) after Set = (%q, %v), want (%q, true)", key, gotVal, ok, val)
		}
		doc.Set(key, val)
		if afterSecondSet := doc.Render(); afterSecondSet != afterFirstSet {
			t.Fatalf("Set(%q, %q) not idempotent:\n  first:  %q\n  second: %q", key, val, afterFirstSet, afterSecondSet)
		}

		doc.Delete(key)
		afterFirstDel := doc.Render()
		if v, exists := doc.Get(key); exists {
			t.Fatalf("Get(%q) after Delete = (%q, true), want false", key, v)
		}
		if reparsed, exists := Parse(afterFirstDel).Get(key); exists {
			t.Fatalf("key %q survived Delete after re-parse as %q in:\n%s", key, reparsed, afterFirstDel)
		}
		doc.Delete(key)
		if afterSecondDel := doc.Render(); afterSecondDel != afterFirstDel {
			t.Fatalf("Delete(%q) not idempotent:\n  first:  %q\n  second: %q", key, afterFirstDel, afterSecondDel)
		}

		// Paired no-crash + consistency invariant on arbitrary random strings.
		arb := rapid.StringN(0, 200, 200).Draw(t, "arbitrary_env")
		arbDoc := Parse(arb)
		keys := arbDoc.Keys()
		snap := arbDoc.Map()
		if len(keys) != len(snap) {
			t.Fatalf("Keys() len %d != Map() len %d for %q", len(keys), len(snap), arb)
		}
		for _, k := range keys {
			v, exists := arbDoc.Get(k)
			if !exists || snap[k] != v {
				t.Fatalf("inconsistent Get/Map for key %q", k)
			}
		}
	})
}

func genEnvLiveKey(t *rapid.T, idx int) (key, sentinel string) {
	sentinel = fmt.Sprintf("LK%02d%s", idx, rapid.StringMatching(`[A-Z0-9]{8}`).Draw(t, "lk_sent"))
	switch rapid.IntRange(0, 5).Draw(t, "lk_kind") {
	case 0:
		return "sk_live_" + sentinel, sentinel
	case 1:
		return "rk_live_" + sentinel, sentinel
	case 2:
		return "pk_live_" + sentinel, sentinel
	case 3:
		return "AKIA" + sentinel + "ABCD", sentinel
	case 4:
		return "ghp_abcdefghijkl" + sentinel, sentinel
	default:
		return "sk-abcdefghijkl" + sentinel, sentinel
	}
}

// Intent: under BlockLiveKeys, zero live keys survive in active values, shadowed
// earlier duplicate assignments, multiline quoted values, inline comments,
// full-line comments, or unparsed raw lines.
func TestPropEnvfileBlockLiveKeysLeavesZeroSurvivors(t *testing.T) {
	testprop.Check(t, func(t *rapid.T) {
		eol := rapid.SampledFrom([]string{"\n", "\r\n"}).Draw(t, "eol")
		nKeys := rapid.IntRange(1, 4).Draw(t, "n_live_keys")
		sentinels := make([]string, nKeys)
		var lines []string

		for i := range nKeys {
			lk, sent := genEnvLiveKey(t, i)
			sentinels[i] = sent
			envKey := fmt.Sprintf("SECRET_%d", i)
			placement := rapid.IntRange(0, 5).Draw(t, "placement")
			switch placement {
			case 0:
				// Plain active assignment.
				lines = append(lines, envKey+"="+lk)
			case 1:
				// Shadowed earlier duplicate line.
				lines = append(lines, envKey+"="+lk)
				lines = append(lines, envKey+"=safe_override")
			case 2:
				// Full-line comment.
				lines = append(lines, "# old token: "+lk)
			case 3:
				// Inline comment on a safe assignment.
				lines = append(lines, envKey+"=safe_val # fallback "+lk)
			case 4:
				// Multiline double-quoted value containing a live key.
				lines = append(lines, envKey+`="header`+eol+lk+eol+`footer"`)
			default:
				// Unparsed raw line (no '=') or unterminated quote.
				lines = append(lines, "NOTE "+lk)
			}
		}

		content := strings.Join(lines, eol) + eol
		doc := Parse(content)
		cfg := &config.Config{
			Env:   config.EnvConfig{DefaultPolicy: "copy-safe"},
			Guard: config.GuardConfig{BlockLiveKeys: true},
		}

		// Execute the exact in-memory live-key stripping sequence used by IsolateTracked.
		for _, k := range doc.Keys() {
			v, _ := doc.Get(k)
			if _, blocked := blockedLiveKey(cfg, k, v); blocked {
				doc.Set(k, "")
			}
		}
		doc.blankShadowed(func(k, v string) bool {
			_, blocked := blockedLiveKey(cfg, k, v)
			return blocked
		})
		doc.scrubNonValues()

		rendered := doc.Render()
		if pat, found := redact.DetectLiveKey(rendered); found {
			t.Fatalf("live key pattern %q survived in rendered .env:\n%s", pat, rendered)
		}
		for _, sent := range sentinels {
			if strings.Contains(rendered, sent) {
				t.Fatalf("live key sentinel %q survived in rendered .env:\n%s", sent, rendered)
			}
		}
	})
}
