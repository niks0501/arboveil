package envfile

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/niks0501/arboveil/internal/aperr"
	"github.com/niks0501/arboveil/internal/fileinput"
)

// MailValues maps the mail settings frameworks read to the local sink. A caller
// writes only the keys an environment already has: adding one can switch a
// framework to another mail transport.
func MailValues(host string, port int) map[string]string {
	p := strconv.Itoa(port)
	// Plain smtp and no credentials: the sink offers no TLS, and real ones must not be kept.
	url := "smtp://" + host + ":" + p
	return map[string]string{
		"SMTP_URL": url, "MAILER_DSN": url,
		"SMTP_HOST": host, "SMTP_PORT": p,
		"EMAIL_HOST": host, "EMAIL_PORT": p,
		"MAIL_SERVER": host,
	}
}

// The switches that make a client demand TLS before it sends.
var mailTLSKeys = []string{
	"EMAIL_USE_TLS", "EMAIL_USE_SSL", "EMAIL_SECURE",
	"MAIL_USE_TLS", "MAIL_USE_SSL", "MAIL_STARTTLS", "MAIL_SSL_TLS", "MAIL_SECURE",
	"SMTP_SECURE", "SMTP_TLS", "SMTP_SSL", "SMTP_USE_TLS", "SMTP_USE_SSL",
	"SMTP_STARTTLS", "SMTP_ENABLE_STARTTLS", "SMTP_REQUIRE_TLS",
}

// Each off value keeps the style of its on value, since apps compare the text.
var mailTLSOff = map[string]string{
	"true": "false", "True": "False", "TRUE": "FALSE", "1": "0",
	"yes": "no", "Yes": "No", "YES": "NO", "on": "off", "On": "Off", "ON": "OFF",
}

// PlainMail returns the new values of the TLS mail settings env has switched on.
// The sink speaks plain SMTP only: a STARTTLS offer would need a certificate
// clients trust, and would fail those that now send plain.
func PlainMail(env map[string]string) map[string]string {
	out := map[string]string{}
	for _, k := range mailTLSKeys {
		v := env[k]
		if off, on := mailTLSOff[v]; on {
			out[k] = off
			continue
		}
		switch strings.ToLower(v) {
		case "tls", "ssl", "starttls":
			out[k] = ""
		}
	}
	if strings.EqualFold(env["MAIL_SCHEME"], "smtps") {
		out["MAIL_SCHEME"] = "smtp"
	}
	return out
}

// RepointMail returns env with the sink's old port replaced by its new one, in
// sink addresses and in mail settings that are only the port.
func RepointMail(env map[string]string, from, to int) map[string]string {
	address := regexp.MustCompile(fmt.Sprintf(`127\.0\.0\.1:%d\b`, from))
	out := maps.Clone(env)
	for k, v := range out {
		if v == strconv.Itoa(from) && (strings.Contains(k, "MAIL") || strings.Contains(k, "SMTP")) {
			out[k] = strconv.Itoa(to)
		} else {
			out[k] = address.ReplaceAllLiteralString(v, "127.0.0.1:"+strconv.Itoa(to))
		}
	}
	return out
}

// RepointMailFile applies RepointMail to a worktree's env file, if it has one.
func RepointMailFile(mainRepoRoot, worktreeRoot, relPath string, from, to int) error {
	path := filepath.Join(worktreeRoot, filepath.FromSlash(relPath))
	raw, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	doc := Parse(string(raw))
	before := doc.Map()
	changed := false
	for k, v := range RepointMail(before, from, to) {
		if v != before[k] {
			doc.Set(k, v)
			changed = true
		}
	}
	if !changed {
		return nil
	}
	if src, err := os.Stat(filepath.Join(mainRepoRoot, filepath.FromSlash(relPath))); err == nil {
		if dest, e := os.Stat(path); e == nil && os.SameFile(src, dest) {
			return aperr.New("ENV_ISOLATE_FAILED", fmt.Sprintf("refusing to rewrite main environment through %s", path), "replace the linked env file with a worktree-local copy")
		}
	}
	return (&fileinput.Snapshot{}).Write(path, []byte(doc.Render()), 0o600, false)
}
