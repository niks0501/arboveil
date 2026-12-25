package envfile

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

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
			return fmt.Errorf("refusing to rewrite main environment through %s", path)
		}
	}
	return (&fileinput.Snapshot{}).Write(path, []byte(doc.Render()), 0o600, false)
}
