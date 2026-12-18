package envfile

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/niks0501/arboveil/internal/config"
	"github.com/niks0501/arboveil/internal/redact"
)

// Source: SCR-626 & Envtree PRD FR-3 (lossless .env isolation, policies, live-key blocking, secret masking).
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

// Source: SCR-626 (default_policy copy-safe/template-only/strict, live-key blocking, guard overrides).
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
