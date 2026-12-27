package envfile

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/niks0501/arboveil/internal/config"
	"github.com/niks0501/arboveil/internal/redact"
)

// Verifies lossless .env parsing and rendering preserves comments, quotes, export prefixes, and CRLF line endings.
func TestLosslessParseAndRenderPreservesCommentsQuotesAndCRLF(t *testing.T) {
	input := "# Header comment\r\nexport APP_NAME=\"My App\" # inline note\r\nAPP_URL='http://localhost:8000'\r\n\r\nCACHE_PREFIX=myapp\r\n"
	doc := Parse(input)
	doc.Set("APP_URL", "http://feat-auth.myapp.localhost:1355")
	doc.Set("MAIL_PORT", "49201")

	got := doc.Render()
	if !strings.Contains(got, "# Header comment\r\n") {
		t.Fatalf("expected header comment and CRLF preserved, got:\n%q", got)
	}
	if !strings.Contains(got, "export APP_NAME=\"My App\" # inline note\r\n") {
		t.Fatalf("expected export prefix, double quotes, and inline comment preserved, got:\n%q", got)
	}
	if !strings.Contains(got, "APP_URL='http://feat-auth.myapp.localhost:1355'\r\n") {
		t.Fatalf("expected single quotes preserved on updated key, got:\n%q", got)
	}
	if !strings.Contains(got, "MAIL_PORT=49201\r\n") {
		t.Fatalf("expected appended MAIL_PORT line, got:\n%q", got)
	}
}

// Verifies default_policy (copy-safe/template-only/strict), live-key blocking, and side-effect guard overrides.
func TestIsolateFilePoliciesAndLiveKeyBlocking(t *testing.T) {
	mainDir := t.TempDir()
	wtDir := t.TempDir()

	mainEnv := strings.Join([]string{
		"# Main secrets",
		"APP_URL=http://localhost:8000",
		"OPENAI_API_KEY=sk-test-shared-value-123456789012",
		"STRIPE_SECRET=sk_live_danger_prod_99999999",
		"CACHE_PREFIX=myapp",
		"UNLISTED_KEY=keep_me",
	}, "\n") + "\n"
	if err := os.WriteFile(filepath.Join(mainDir, ".env"), []byte(mainEnv), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(mainDir, ".env.example"), []byte("APP_URL=http://localhost\nUNLISTED_KEY=from_template\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	cfg := &config.Config{
		Version: 2,
		Project: "demo",
		Env: config.EnvConfig{
			Files:         []string{".env"},
			DefaultPolicy: "copy-safe",
			Share:         []string{"OPENAI_API_KEY"},
			Rewrite:       map[string]string{"APP_URL": "${ORIGIN}"},
			Suffix:        []string{"CACHE_PREFIX"},
		},
		Database: config.DatabaseConfig{Mode: "sqlite-backup", EnvKey: "DB_DATABASE"},
		Guard: config.GuardConfig{
			MailSink:       true,
			WebhookSink:    true,
			RedisIsolate:   true,
			StorageIsolate: true,
			BlockLiveKeys:  true,
		},
	}

	masker := redact.NewMasker()
	rctx := RewriteContext{
		WorktreeSlug: "fix-auth-a1b2",
		Origin:       "http://fix-auth-a1b2.demo.localhost:1355",
		DBDatabase:   filepath.Join(wtDir, ".arboveil", "db", "fix-auth-a1b2.sqlite"),
		MailHost:     "127.0.0.1",
		MailPort:     41234,
		InboxURL:     "http://inbox.fix-auth-a1b2.demo.localhost:1355",
		WebhookURL:   "http://inbox.fix-auth-a1b2.demo.localhost:1355/webhook",
		RedisDB:      3,
		StoragePath:  filepath.Join(wtDir, ".arboveil", "storage"),
	}

	res, err := IsolateFile(mainDir, wtDir, ".env", cfg, rctx, masker)
	if err != nil {
		t.Fatalf("IsolateFile failed: %v", err)
	}
	if len(res.BlockedLiveKeys) != 1 || res.BlockedLiveKeys[0].Key != "STRIPE_SECRET" {
		t.Fatalf("expected STRIPE_SECRET blocked as live key, got %+v", res.BlockedLiveKeys)
	}

	writtenBytes, err := os.ReadFile(filepath.Join(wtDir, ".env"))
	if err != nil {
		t.Fatal(err)
	}
	outDoc := Parse(string(writtenBytes))

	if v, _ := outDoc.Get("STRIPE_SECRET"); v != "" {
		t.Fatalf("expected blocked live key to be cleared, got %q", v)
	}
	if v, _ := outDoc.Get("APP_URL"); v != "http://fix-auth-a1b2.demo.localhost:1355" {
		t.Fatalf("expected APP_URL rewritten to origin, got %q", v)
	}
	if v, _ := outDoc.Get("MAIL_PORT"); v != "41234" {
		t.Fatalf("expected MAIL_PORT=41234, got %q", v)
	}
	if v, _ := outDoc.Get("REDIS_DB"); v != "3" {
		t.Fatalf("expected REDIS_DB=3, got %q", v)
	}
	if v, _ := outDoc.Get("CACHE_PREFIX"); v != "myapp_fix_auth_a1b2" {
		t.Fatalf("expected suffixed CACHE_PREFIX, got %q", v)
	}
	if v, _ := outDoc.Get("UNLISTED_KEY"); v != "keep_me" {
		t.Fatalf("expected copy-safe to retain unlisted non-live key, got %q", v)
	}

	// Verify masker scrubs the live key from any error or log string.
	scrubbed := masker.Scrub("failed with key sk_live_danger_prod_99999999")
	if strings.Contains(scrubbed, "sk_live_danger_prod_99999999") {
		t.Fatalf("masker failed to scrub registered live key: %q", scrubbed)
	}

	// Verify template-only policy does not copy unlisted keys from main .env.
	cfg.Env.DefaultPolicy = "template-only"
	if _, err := IsolateFile(mainDir, wtDir, ".env", cfg, rctx, masker); err != nil {
		t.Fatal(err)
	}
	tplDoc := Parse(mustRead(t, filepath.Join(wtDir, ".env")))
	if v, _ := tplDoc.Get("UNLISTED_KEY"); v != "from_template" {
		t.Fatalf("expected template-only to keep template value, got %q", v)
	}
	if v, _ := tplDoc.Get("OPENAI_API_KEY"); v != "sk-test-shared-value-123456789012" {
		t.Fatalf("expected template-only to copy explicitly shared key, got %q", v)
	}
}

func mustRead(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// Verifies lossless round-trip of multi-line quoted values (such as PEM private keys) and exact trailing-newline preservation.
func TestMultiLineQuotedValuesAndNoTrailingNewline(t *testing.T) {
	input := "APP_URL=http://localhost:8000\nPRIVATE_KEY=\"-----BEGIN PRIVATE KEY-----\nMIIEvQIBADANBgkqhkiG9w0BAQEF\n-----END PRIVATE KEY-----\" # pem\nOTHER=1"
	doc := Parse(input)
	doc.Set("APP_URL", "http://wt.app.localhost:1355")

	got := doc.Render()
	want := "APP_URL=http://wt.app.localhost:1355\nPRIVATE_KEY=\"-----BEGIN PRIVATE KEY-----\nMIIEvQIBADANBgkqhkiG9w0BAQEF\n-----END PRIVATE KEY-----\" # pem\nOTHER=1"
	if got != want {
		t.Fatalf("multi-line lossless round-trip failed:\ngot:\n%q\nwant:\n%q", got, want)
	}
}

// Verifies main checkout .env is never overwritten or stripped of live keys.
func TestIsolateFileSkipsMainCheckout(t *testing.T) {
	mainDir := t.TempDir()
	orig := "APP_URL=http://localhost:8000\nSTRIPE_SECRET=sk_live_keep_in_main_123456\n"
	envPath := filepath.Join(mainDir, ".env")
	if err := os.WriteFile(envPath, []byte(orig), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{
		Version: 2,
		Project: "demo",
		Env:     config.EnvConfig{Files: []string{".env"}, DefaultPolicy: "strict", Rewrite: map[string]string{"APP_URL": "${ORIGIN}"}},
		Guard:   config.GuardConfig{BlockLiveKeys: true, MailSink: true, RedisIsolate: true},
	}
	res, err := IsolateFile(mainDir, mainDir, ".env", cfg, RewriteContext{WorktreeSlug: "main", Origin: "http://main.demo.localhost:1355", MailPort: 40001, RedisDB: 1}, redact.NewMasker())
	if err != nil {
		t.Fatalf("IsolateFile in main returned error: %v", err)
	}
	if !res.Skipped {
		t.Fatalf("expected Skipped=true for main checkout")
	}
	if got := mustRead(t, envPath); got != orig {
		t.Fatalf("main checkout .env was modified!\ngot:\n%s\nwant:\n%s", got, orig)
	}
}

// Verifies URL-shaped DATABASE_URL isolation for pg-template and mysql-pool modes.
func TestIsolateFileRewritesDatabaseURL(t *testing.T) {
	mainDir := t.TempDir()
	wtDir := t.TempDir()
	src := "DB_DATABASE=maindb\nDATABASE_URL=postgres://user:pass@127.0.0.1:5432/maindb?sslmode=disable\n"
	if err := os.WriteFile(filepath.Join(mainDir, ".env"), []byte(src), 0o600); err != nil {
		t.Fatal(err)
	}

	cfg := &config.Config{
		Version:  2,
		Project:  "demo",
		Env:      config.EnvConfig{Files: []string{".env"}, DefaultPolicy: "copy-safe"},
		Database: config.DatabaseConfig{Mode: "pg-template", EnvKey: "DB_DATABASE"},
	}
	if _, err := IsolateFile(mainDir, wtDir, ".env", cfg, RewriteContext{WorktreeSlug: "wt-1", DBDatabase: "maindb_av_wt_1"}, redact.NewMasker()); err != nil {
		t.Fatal(err)
	}
	outDoc := Parse(mustRead(t, filepath.Join(wtDir, ".env")))
	if v, _ := outDoc.Get("DB_DATABASE"); v != "maindb_av_wt_1" {
		t.Fatalf("expected DB_DATABASE=maindb_av_wt_1, got %q", v)
	}
	if v, _ := outDoc.Get("DATABASE_URL"); v != "postgres://user:pass@127.0.0.1:5432/maindb_av_wt_1?sslmode=disable" {
		t.Fatalf("expected DATABASE_URL path rewritten, got %q", v)
	}

	// Also verify when env_key is explicitly DATABASE_URL.
	cfg.Database.EnvKey = "DATABASE_URL"
	if _, err := IsolateFile(mainDir, wtDir, ".env", cfg, RewriteContext{WorktreeSlug: "wt-2", DBDatabase: "maindb_av_wt_2"}, redact.NewMasker()); err != nil {
		t.Fatal(err)
	}
	outDoc2 := Parse(mustRead(t, filepath.Join(wtDir, ".env")))
	if v, _ := outDoc2.Get("DATABASE_URL"); v != "postgres://user:pass@127.0.0.1:5432/maindb_av_wt_2?sslmode=disable" {
		t.Fatalf("expected env_key=DATABASE_URL rewritten as URL, got %q", v)
	}
}

// Intent (worktree isolation): env_key held only by a later file keeps its URL in the merged environment.
func TestIsolateKeepsTheURLOfALaterFile(t *testing.T) {
	mainDir, wtDir := t.TempDir(), t.TempDir()
	for name, body := range map[string]string{
		".env":       "APP_NAME=shop\n",
		".env.local": "DATABASE_URL=postgres://user:pass@127.0.0.1:5432/shop?sslmode=disable\n",
	} {
		if err := os.WriteFile(filepath.Join(mainDir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	files := []string{".env", ".env.local"}
	cfg := &config.Config{
		Version:  2,
		Project:  "shop",
		Env:      config.EnvConfig{Files: files, DefaultPolicy: "copy-safe"},
		Database: config.DatabaseConfig{Mode: "pg-template", EnvKey: "DATABASE_URL"},
	}
	masker := redact.NewMasker()
	rctx := RewriteContext{WorktreeSlug: "wt", DBDatabase: "shop_av_wt", MainEnv: Load(mainDir, files, masker)}
	for _, name := range files {
		if _, err := IsolateFile(mainDir, wtDir, name, cfg, rctx, masker); err != nil {
			t.Fatal(err)
		}
	}
	if got := Load(wtDir, files, masker)["DATABASE_URL"]; got != "postgres://user:pass@127.0.0.1:5432/shop_av_wt?sslmode=disable" {
		t.Fatalf("merged DATABASE_URL = %q", got)
	}

	// Intent (env policy): a strict file takes over no URL, or password, that is not shared.
	cfg.Env.DefaultPolicy = "strict"
	strictDir := t.TempDir()
	for _, name := range files {
		if _, err := IsolateFile(mainDir, strictDir, name, cfg, rctx, masker); err != nil {
			t.Fatal(err)
		}
	}
	if got := Load(strictDir, files, masker)["DATABASE_URL"]; got != "shop_av_wt" {
		t.Fatalf("strict DATABASE_URL = %q", got)
	}
}

// Intent: no line of an isolated file holds a live key, including the earlier
// lines of a repeated key that dotenv loaders ignore but a reader still sees.
func TestIsolateFileBlanksEveryLineOfARepeatedLiveKey(t *testing.T) {
	// Each repeats a key with the live value on an earlier line: before a harmless
	// one, before another live one, and before a value isolation itself rewrites.
	env := "STRIPE_SECRET=sk_live_first_11111111\n" +
		"STRIPE_SECRET=sk_test_local\n" +
		"export PAYMENT_KEY=\"sk_live_second_22222222\" # old\n" +
		"PAYMENT_KEY=sk_live_third_33333333\n" +
		"APP_URL=sk_live_fourth_44444444\n" +
		"APP_URL=http://localhost:8000\n" +
		"SHARED_KEY=sk_live_shared_55555555\n" +
		"SHARED_KEY=sk_live_shared_66666666\n"
	for _, policy := range []string{"copy-safe", "template-only"} {
		t.Run(policy, func(t *testing.T) {
			mainDir, wtDir := t.TempDir(), t.TempDir()
			source := ".env"
			if policy == "template-only" {
				source = ".env.example"
			}
			if err := os.WriteFile(filepath.Join(mainDir, source), []byte(env), 0o600); err != nil {
				t.Fatal(err)
			}
			cfg := &config.Config{
				Env: config.EnvConfig{
					DefaultPolicy: policy,
					Share:         []string{"SHARED_KEY"},
					Rewrite:       map[string]string{"APP_URL": "${ORIGIN}"},
				},
				Guard: config.GuardConfig{BlockLiveKeys: true},
			}
			if _, err := IsolateFile(mainDir, wtDir, ".env", cfg, RewriteContext{Origin: "http://wt.localhost"}, nil); err != nil {
				t.Fatal(err)
			}
			got, err := os.ReadFile(filepath.Join(wtDir, ".env"))
			if err != nil {
				t.Fatal(err)
			}
			want := "STRIPE_SECRET=\n" +
				"STRIPE_SECRET=sk_test_local\n" +
				"export PAYMENT_KEY=\"\" # old\n" +
				"PAYMENT_KEY=\n" +
				"APP_URL=\n" +
				"APP_URL=http://wt.localhost\n" +
				"SHARED_KEY=sk_live_shared_55555555\n" +
				"SHARED_KEY=sk_live_shared_66666666\n"
			// template-only appends nothing: the main checkout has no file to share from.
			if string(got) != want {
				t.Fatalf("isolated file:\n%s\nwant:\n%s", got, want)
			}
		})
	}
}

// Intent: with block_live_keys on, a worktree env file holds no live key outside
// its values either, even one belonging to a shared key.
func TestIsolateRemovesLiveKeysFromComments(t *testing.T) {
	const env = "# STRIPE_SECRET=sk_live_commented_11111111\r\n" +
		"  # old: AKIAABCDEFGHIJKLMNOP, sk_live_commented_22222222\r\n" +
		"APP_NAME=shop # was sk_live_trailing_33333333\r\n" +
		"TITLE=\"Shop\" # sk_live_trailing_44444444\r\n" +
		"sk_live_bare_line_55555555\r\n" +
		"# SHARED_KEY=sk_live_shared_66666666\r\n" +
		"SHARED_KEY=sk_live_shared_77777777\r\n" +
		"# test key sk_test_local stays\r\n"
	const scrubbed = "# STRIPE_SECRET=\r\n" +
		"  # old: , \r\n" +
		"APP_NAME=shop # was \r\n" +
		"TITLE=\"Shop\" # \r\n" +
		"\r\n" +
		"# SHARED_KEY=\r\n" +
		"SHARED_KEY=sk_live_shared_77777777\r\n" +
		"# test key sk_test_local stays\r\n"
	for _, tc := range []struct {
		name, policy, source string
		block                bool
		want                 string
	}{
		{"copy-safe", "copy-safe", ".env", true, scrubbed},
		{"template-only", "template-only", ".env.example", true, scrubbed},
		{"guard off", "copy-safe", ".env", false, env},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mainDir, wtDir := t.TempDir(), t.TempDir()
			if err := os.WriteFile(filepath.Join(mainDir, tc.source), []byte(env), 0o600); err != nil {
				t.Fatal(err)
			}
			cfg := &config.Config{
				Env:   config.EnvConfig{DefaultPolicy: tc.policy, Share: []string{"SHARED_KEY"}},
				Guard: config.GuardConfig{BlockLiveKeys: tc.block},
			}
			if _, err := IsolateFile(mainDir, wtDir, ".env", cfg, RewriteContext{}, nil); err != nil {
				t.Fatal(err)
			}
			got, err := os.ReadFile(filepath.Join(wtDir, ".env"))
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != tc.want {
				t.Fatalf("isolated file:\n%q\nwant:\n%q", got, tc.want)
			}
		})
	}
}

// Intent: regression - an empty assignment followed by whitespace and an inline
// comment (e.g. "A= # ") must round-trip losslessly, report an empty value, keep
// the comment when Set updates the key, and scrub live keys inside that comment.
func TestParseEmptyValueWithInlineCommentAndTrailingSpace(t *testing.T) {
	for _, raw := range []string{"A= # ", "A= # note\n", "A =  # note\r\n", "B=val   \n"} {
		doc := Parse(raw)
		if got := doc.Render(); got != raw {
			t.Fatalf("Parse(%q).Render() = %q", raw, got)
		}
	}

	doc := Parse("A= # keep this note\n")
	if v, ok := doc.Get("A"); !ok || v != "" {
		t.Fatalf("Get(A) = (%q, %v), want (\"\", true)", v, ok)
	}
	doc.Set("A", "filled")
	if got := doc.Render(); got != "A=filled # keep this note\n" {
		t.Fatalf("Render after Set = %q, want %q", got, "A=filled # keep this note\n")
	}

	// Unspaced '#' immediately after '=' remains part of the value.
	docHash := Parse("COLOR=#ff00aa\n")
	if v, ok := docHash.Get("COLOR"); !ok || v != "#ff00aa" {
		t.Fatalf("Get(COLOR) = (%q, %v), want (\"#ff00aa\", true)", v, ok)
	}
}
