package envfile

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/niks0501/arboveil/internal/config"
	"github.com/niks0501/arboveil/internal/redact"
)

type lineKind int

const (
	lineRaw lineKind = iota
	lineKV
)

type envLine struct {
	kind          lineKind
	raw           string
	leadingSpace  string
	exportPrefix  string
	key           string
	sep           string // "=" with surrounding whitespace
	quote         byte   // 0, '\'', or '"'
	value         string
	inlineComment string
}

// Document represents a parsed .env file preserving comments, blank lines, quotes, and line endings.
type Document struct {
	lines  []envLine
	crlf   bool
	index  map[string]int // key -> last line index
	hasEOF bool           // whether original content ended with a newline
}

// Parse parses a .env file losslessly.
func Parse(content string) *Document {
	doc := &Document{
		crlf:   strings.Contains(content, "\r\n"),
		index:  make(map[string]int),
		hasEOF: strings.HasSuffix(content, "\n"),
	}
	if content == "" {
		return doc
	}
	normalized := strings.ReplaceAll(content, "\r\n", "\n")
	rawLines := strings.Split(normalized, "\n")
	// Avoid duplicating a trailing empty line caused by trailing newline.
	if doc.hasEOF && len(rawLines) > 0 && rawLines[len(rawLines)-1] == "" {
		rawLines = rawLines[:len(rawLines)-1]
	}
	for _, raw := range rawLines {
		el := parseLine(raw)
		if el.kind == lineKV {
			doc.index[el.key] = len(doc.lines)
		}
		doc.lines = append(doc.lines, el)
	}
	return doc
}

func parseLine(raw string) envLine {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || strings.HasPrefix(trimmed, "#") {
		return envLine{kind: lineRaw, raw: raw}
	}

	leadLen := len(raw) - len(strings.TrimLeft(raw, " \t"))
	lead := raw[:leadLen]
	rest := raw[leadLen:]

	exportPrefix := ""
	if strings.HasPrefix(rest, "export ") || strings.HasPrefix(rest, "export\t") {
		idx := len("export")
		for idx < len(rest) && (rest[idx] == ' ' || rest[idx] == '\t') {
			idx++
		}
		exportPrefix = rest[:idx]
		rest = rest[idx:]
	}

	eqIdx := strings.IndexByte(rest, '=')
	if eqIdx <= 0 {
		return envLine{kind: lineRaw, raw: raw}
	}

	keyPart := rest[:eqIdx]
	key := strings.TrimSpace(keyPart)
	if key == "" || strings.ContainsAny(key, " \t#") {
		return envLine{kind: lineRaw, raw: raw}
	}

	afterEq := rest[eqIdx+1:]
	valLeadLen := len(afterEq) - len(strings.TrimLeft(afterEq, " \t"))
	sep := keyPart[len(key):] + "=" + afterEq[:valLeadLen]
	valPart := afterEq[valLeadLen:]

	val, quote, comment := parseValueAndComment(valPart)
	return envLine{
		kind:          lineKV,
		raw:           raw,
		leadingSpace:  lead,
		exportPrefix:  exportPrefix,
		key:           key,
		sep:           sep,
		quote:         quote,
		value:         val,
		inlineComment: comment,
	}
}

func parseValueAndComment(s string) (val string, quote byte, comment string) {
	if s == "" {
		return "", 0, ""
	}
	if s[0] == '"' || s[0] == '\'' {
		q := s[0]
		escaped := false
		for i := 1; i < len(s); i++ {
			if q == '"' && s[i] == '\\' && !escaped {
				escaped = true
				continue
			}
			if s[i] == q && !escaped {
				return s[1:i], q, s[i+1:]
			}
			escaped = false
		}
		// Unterminated quote: keep raw unquoted fallback
		return s[1:], q, ""
	}
	// Unquoted: inline comment starts at whitespace followed by '#'
	for i := 0; i < len(s); i++ {
		if s[i] == '#' && i > 0 && (s[i-1] == ' ' || s[i-1] == '\t') {
			// Walk back to include leading spaces before '#'
			j := i
			for j > 0 && (s[j-1] == ' ' || s[j-1] == '\t') {
				j--
			}
			return s[:j], 0, s[j:]
		}
	}
	return strings.TrimRight(s, " \t"), 0, ""
}

// Get returns the value for key if present.
func (d *Document) Get(key string) (string, bool) {
	idx, ok := d.index[key]
	if !ok {
		return "", false
	}
	return d.lines[idx].value, true
}

// Keys returns all unique keys in file order.
func (d *Document) Keys() []string {
	seen := make(map[string]struct{}, len(d.index))
	keys := make([]string, 0, len(d.index))
	for _, l := range d.lines {
		if l.kind == lineKV {
			if _, ok := seen[l.key]; !ok {
				seen[l.key] = struct{}{}
				keys = append(keys, l.key)
			}
		}
	}
	return keys
}

// Map returns a snapshot map of all key-value pairs.
func (d *Document) Map() map[string]string {
	m := make(map[string]string, len(d.index))
	for k, idx := range d.index {
		m[k] = d.lines[idx].value
	}
	return m
}

// Set updates an existing key in place (preserving comments, export prefix, and quoting) or appends a new line.
func (d *Document) Set(key, val string) {
	if idx, ok := d.index[key]; ok {
		d.lines[idx].value = val
		if d.lines[idx].quote == 0 && needsQuoting(val) {
			d.lines[idx].quote = '"'
		}
		return
	}
	q := byte(0)
	if needsQuoting(val) {
		q = '"'
	}
	d.index[key] = len(d.lines)
	d.lines = append(d.lines, envLine{
		kind:  lineKV,
		key:   key,
		sep:   "=",
		quote: q,
		value: val,
	})
}

// Delete removes all occurrences of key from the document.
func (d *Document) Delete(key string) {
	if _, ok := d.index[key]; !ok {
		return
	}
	filtered := make([]envLine, 0, len(d.lines))
	newIdx := make(map[string]int, len(d.index))
	for _, l := range d.lines {
		if l.kind == lineKV && l.key == key {
			continue
		}
		if l.kind == lineKV {
			newIdx[l.key] = len(filtered)
		}
		filtered = append(filtered, l)
	}
	d.lines = filtered
	d.index = newIdx
}

func needsQuoting(val string) bool {
	return strings.ContainsAny(val, " \t#\"'\r\n")
}

// Render formats the document back to text losslessly.
func (d *Document) Render() string {
	eol := "\n"
	if d.crlf {
		eol = "\r\n"
	}
	var b strings.Builder
	for i, l := range d.lines {
		if i > 0 {
			b.WriteString(eol)
		}
		if l.kind == lineRaw {
			b.WriteString(l.raw)
			continue
		}
		b.WriteString(l.leadingSpace)
		b.WriteString(l.exportPrefix)
		b.WriteString(l.key)
		b.WriteString(l.sep)
		if l.quote != 0 {
			b.WriteByte(l.quote)
			b.WriteString(l.value)
			b.WriteByte(l.quote)
		} else {
			b.WriteString(l.value)
		}
		b.WriteString(l.inlineComment)
	}
	if len(d.lines) > 0 && (d.hasEOF || true) {
		b.WriteString(eol)
	}
	return b.String()
}

// RewriteContext provides all dynamic values interpolated during lossless .env isolation.
type RewriteContext struct {
	WorktreeSlug   string
	Origin         string
	ServiceOrigins map[string]string
	Ports          map[string]int
	DBDatabase     string
	MailHost       string
	MailPort       int
	InboxURL       string
	WebhookURL     string
	RedisDB        int
	StoragePath    string
}

// RewriteResult summarizes what happened while isolating a single .env file.
type RewriteResult struct {
	File            string                  `json:"file"`
	Source          string                  `json:"source"`
	KeysWritten     int                     `json:"keys_written"`
	RewrittenKeys   []string                `json:"rewritten_keys"`
	SuffixedKeys    []string                `json:"suffixed_keys"`
	BlockedLiveKeys []redact.LiveKeyFinding `json:"blocked_live_keys,omitempty"`
}

var varRefRe = regexp.MustCompile(`\$\{([A-Za-z0-9_.-]+)\}`)

// Interpolate expands ${VAR} references using vars and existing doc values.
func Interpolate(tmpl string, vars map[string]string, fallback map[string]string) string {
	return varRefRe.ReplaceAllStringFunc(tmpl, func(match string) string {
		m := varRefRe.FindStringSubmatch(match)
		if len(m) != 2 {
			return match
		}
		name := m[1]
		if v, ok := vars[name]; ok {
			return v
		}
		if v, ok := fallback[name]; ok {
			return v
		}
		return match
	})
}

// IsolateFile generates an isolated .env file in worktreeRoot from mainRepoRoot according to cfg.
func IsolateFile(mainRepoRoot, worktreeRoot, relPath string, cfg *config.Config, rctx RewriteContext, masker *redact.Masker) (*RewriteResult, error) {
	mainEnvPath := filepath.Join(mainRepoRoot, filepath.FromSlash(relPath))
	exampleCandidates := []string{
		mainEnvPath + ".example",
		filepath.Join(worktreeRoot, filepath.FromSlash(relPath)+".example"),
		mainEnvPath + ".template",
	}

	var mainDoc *Document
	if b, err := os.ReadFile(mainEnvPath); err == nil {
		mainDoc = Parse(string(b))
	}
	var exampleDoc *Document
	exampleSrc := ""
	for _, cand := range exampleCandidates {
		if b, err := os.ReadFile(cand); err == nil {
			exampleDoc = Parse(string(b))
			exampleSrc = cand
			break
		}
	}

	// Register all sensitive source values in masker immediately so they can never leak in logs or errors.
	if masker != nil && mainDoc != nil {
		for k, v := range mainDoc.Map() {
			masker.AddEnv(k, v)
		}
	}

	shareSet := make(map[string]struct{}, len(cfg.Env.Share))
	for _, k := range cfg.Env.Share {
		shareSet[k] = struct{}{}
	}
	suffixSet := make(map[string]struct{}, len(cfg.Env.Suffix))
	for _, k := range cfg.Env.Suffix {
		suffixSet[k] = struct{}{}
	}

	var doc *Document
	sourceUsed := ""
	switch cfg.Env.DefaultPolicy {
	case "template-only":
		if exampleDoc != nil {
			doc = exampleDoc
			sourceUsed = exampleSrc
		} else {
			doc = Parse("")
			sourceUsed = "empty"
		}
		if mainDoc != nil {
			for _, k := range cfg.Env.Share {
				if v, ok := mainDoc.Get(k); ok {
					doc.Set(k, v)
				}
			}
		}
	case "strict":
		doc = Parse("")
		sourceUsed = "strict"
		if mainDoc != nil {
			for _, k := range cfg.Env.Share {
				if v, ok := mainDoc.Get(k); ok {
					doc.Set(k, v)
				}
			}
			for _, k := range cfg.Env.Suffix {
				if v, ok := mainDoc.Get(k); ok {
					doc.Set(k, v)
				}
			}
		}
	default: // copy-safe
		if mainDoc != nil {
			doc = mainDoc
			sourceUsed = mainEnvPath
		} else if exampleDoc != nil {
			doc = exampleDoc
			sourceUsed = exampleSrc
		} else {
			doc = Parse("")
			sourceUsed = "empty"
		}
	}

	res := &RewriteResult{
		File:   relPath,
		Source: sourceUsed,
	}

	// Guard against accidental live-key proliferation into parallel worktrees.
	if cfg.Guard.BlockLiveKeys {
		for _, k := range doc.Keys() {
			v, _ := doc.Get(k)
			pattern, isLive := redact.DetectLiveKey(v)
			if !isLive {
				continue
			}
			_, explicitlyShared := shareSet[k]
			if cfg.Env.DefaultPolicy == "strict" || !explicitlyShared {
				res.BlockedLiveKeys = append(res.BlockedLiveKeys, redact.LiveKeyFinding{
					File:    relPath,
					Key:     k,
					Pattern: pattern,
					Masked:  redact.MaskValue(v),
				})
				doc.Set(k, "")
			}
		}
	}

	// Build interpolation map.
	vars := map[string]string{
		"ORIGIN":        rctx.Origin,
		"WORKTREE_SLUG": rctx.WorktreeSlug,
		"SLUG":          rctx.WorktreeSlug,
		"DB_DATABASE":   rctx.DBDatabase,
		"MAIL_HOST":     rctx.MailHost,
		"INBOX_URL":     rctx.InboxURL,
		"WEBHOOK_URL":   rctx.WebhookURL,
		"STORAGE_PATH":  rctx.StoragePath,
	}
	if rctx.MailPort > 0 {
		vars["MAIL_PORT"] = fmt.Sprintf("%d", rctx.MailPort)
	}
	if rctx.RedisDB > 0 {
		vars["REDIS_DB"] = fmt.Sprintf("%d", rctx.RedisDB)
	}
	for name, origin := range rctx.ServiceOrigins {
		vars["SERVICE_ORIGIN_"+strings.ToUpper(strings.ReplaceAll(name, "-", "_"))] = origin
		vars["SERVICE_ORIGIN."+name] = origin
	}
	for k, p := range rctx.Ports {
		vars[k] = fmt.Sprintf("%d", p)
		doc.Set(k, fmt.Sprintf("%d", p))
	}

	// Apply explicit suffix keys (append clean worktree slug idempotently).
	slugSuffix := "_" + strings.ReplaceAll(rctx.WorktreeSlug, "-", "_")
	for _, k := range cfg.Env.Suffix {
		baseVal, ok := doc.Get(k)
		if !ok || baseVal == "" {
			baseVal = strings.ToLower(k)
		}
		if !strings.HasSuffix(baseVal, slugSuffix) {
			doc.Set(k, baseVal+slugSuffix)
		}
		res.SuffixedKeys = append(res.SuffixedKeys, k)
	}

	// Apply DB isolation env key if configured.
	if cfg.Database.Mode != "none" && cfg.Database.EnvKey != "" && rctx.DBDatabase != "" {
		doc.Set(cfg.Database.EnvKey, rctx.DBDatabase)
		res.RewrittenKeys = append(res.RewrittenKeys, cfg.Database.EnvKey)
	}

	// Apply outbound side-effect guard overrides.
	if cfg.Guard.MailSink && rctx.MailPort > 0 {
		doc.Set("MAIL_MAILER", "smtp")
		doc.Set("MAIL_HOST", rctx.MailHost)
		doc.Set("MAIL_PORT", fmt.Sprintf("%d", rctx.MailPort))
		doc.Set("MAIL_ENCRYPTION", "null")
		res.RewrittenKeys = append(res.RewrittenKeys, "MAIL_HOST", "MAIL_PORT")
	}
	if cfg.Guard.WebhookSink && rctx.WebhookURL != "" {
		doc.Set("ARBOVEIL_INBOX_URL", rctx.InboxURL)
		doc.Set("ARBOVEIL_WEBHOOK_URL", rctx.WebhookURL)
	}
	if cfg.Guard.RedisIsolate && rctx.RedisDB > 0 {
		doc.Set("REDIS_DB", fmt.Sprintf("%d", rctx.RedisDB))
		doc.Set("REDIS_CACHE_DB", fmt.Sprintf("%d", rctx.RedisDB))
		if _, hasPrefix := suffixSet["CACHE_PREFIX"]; !hasPrefix {
			prefix := "av_" + strings.ReplaceAll(rctx.WorktreeSlug, "-", "_") + "_"
			doc.Set("CACHE_PREFIX", prefix)
		}
		res.RewrittenKeys = append(res.RewrittenKeys, "REDIS_DB")
	}
	if cfg.Guard.StorageIsolate && rctx.StoragePath != "" {
		doc.Set("ARBOVEIL_STORAGE_PATH", rctx.StoragePath)
	}

	// Apply explicit [env.rewrite] templates in deterministic key order.
	rewriteKeys := make([]string, 0, len(cfg.Env.Rewrite))
	for k := range cfg.Env.Rewrite {
		rewriteKeys = append(rewriteKeys, k)
	}
	sort.Strings(rewriteKeys)
	currentMap := doc.Map()
	for _, k := range rewriteKeys {
		rendered := Interpolate(cfg.Env.Rewrite[k], vars, currentMap)
		doc.Set(k, rendered)
		currentMap[k] = rendered
		res.RewrittenKeys = append(res.RewrittenKeys, k)
	}

	destPath := filepath.Join(worktreeRoot, filepath.FromSlash(relPath))
	if err := os.MkdirAll(filepath.Dir(destPath), 0o755); err != nil {
		return nil, err
	}
	if err := os.WriteFile(destPath, []byte(doc.Render()), 0o600); err != nil {
		return nil, err
	}
	res.KeysWritten = len(doc.Keys())
	return res, nil
}
