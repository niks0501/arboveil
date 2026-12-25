package envfile

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/niks0501/arboveil/internal/config"
	"github.com/niks0501/arboveil/internal/redact"
)

// Intent (the v0.3 plan's polyglot mail rewrites): with mail_sink on, the mail
// settings a file already has point at the sink and none is added.
func TestIsolatePointsPresentMailSettingsAtSink(t *testing.T) {
	const original = "SMTP_URL=smtps://user:pw@smtp.example.com:465\nSMTP_HOST=smtp.example.com\nSMTP_PORT=465\n" +
		"EMAIL_HOST=smtp.example.com\nEMAIL_PORT=587\nMAILER_DSN=sendgrid://KEY@default\nMAIL_SERVER=smtp.example.com\nAPP_MAIL=\n"
	for _, on := range []bool{true, false} {
		main, linked := t.TempDir(), t.TempDir()
		if err := os.WriteFile(filepath.Join(main, ".env"), []byte(original), 0600); err != nil {
			t.Fatal(err)
		}
		cfg := &config.Config{Env: config.EnvConfig{DefaultPolicy: "copy-safe", Rewrite: map[string]string{"APP_MAIL": "${SMTP_URL}"}},
			Guard: config.GuardConfig{MailSink: on}}
		rctx := RewriteContext{WorktreeSlug: "a"}
		if on {
			rctx.MailHost, rctx.MailPort = "127.0.0.1", 41234
		}
		if _, err := IsolateFile(main, linked, ".env", cfg, rctx, redact.NewMasker()); err != nil {
			t.Fatal(err)
		}
		raw, err := os.ReadFile(filepath.Join(linked, ".env"))
		if err != nil {
			t.Fatal(err)
		}
		got := Parse(string(raw)).Map()
		if !on {
			if got["SMTP_URL"] != "smtps://user:pw@smtp.example.com:465" || got["MAIL_SERVER"] != "smtp.example.com" || got["APP_MAIL"] != "smtps://user:pw@smtp.example.com:465" {
				t.Fatalf("mail_sink off changed mail settings: %v", got)
			}
			continue
		}
		want := map[string]string{
			"SMTP_URL": "smtp://127.0.0.1:41234", "SMTP_HOST": "127.0.0.1", "SMTP_PORT": "41234",
			"EMAIL_HOST": "127.0.0.1", "EMAIL_PORT": "41234", "MAILER_DSN": "smtp://127.0.0.1:41234",
			"MAIL_SERVER": "127.0.0.1", "APP_MAIL": "smtp://127.0.0.1:41234",
		}
		for k, v := range want {
			if got[k] != v {
				t.Errorf("%s = %q, want %q", k, got[k], v)
			}
		}
		for _, k := range []string{"SMTP_USER", "EMAIL_URL"} {
			if _, ok := got[k]; ok {
				t.Errorf("added %s", k)
			}
		}
	}
}
