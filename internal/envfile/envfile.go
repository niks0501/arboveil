package envfile

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/niks0501/arboveil/internal/config"
	"github.com/niks0501/arboveil/internal/fileinput"
	"github.com/niks0501/arboveil/internal/gitwt"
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

// Document represents a parsed .env file preserving comments, blank lines, quotes, multi-line quoted values, and line endings.
type Document struct {
	lines  []envLine
	crlf   bool
	index  map[string]int // key -> last line index
	hasEOF bool           // whether original content ended with a newline
}

// Parse parses a .env file losslessly, including multi-line quoted values such as PEM private keys.
func Parse(content string) *Document {
	doc := &Document{
		crlf:   strings.Contains(content, "\r\n"),
		index:  make(map[string]int),
		hasEOF: strings.HasSuffix(content, "\n"),
	}
	if content == "" {
		return doc
	}
	eol := "\n"
	if doc.crlf {
		eol = "\r\n"
	}
	normalized := strings.ReplaceAll(content, "\r\n", "\n")
	rawLines := strings.Split(normalized, "\n")
	if doc.hasEOF && len(rawLines) > 0 && rawLines[len(rawLines)-1] == "" {
		rawLines = rawLines[:len(rawLines)-1]
	}

	for i := 0; i < len(rawLines); i++ {
		el, nextIdx := parseLineBlock(rawLines, i, eol)
		i = nextIdx
		if el.kind == lineKV {
			doc.index[el.key] = len(doc.lines)
		}
		doc.lines = append(doc.lines, el)
	}
	return doc
}

func parseLineBlock(rawLines []string, start int, eol string) (envLine, int) {
	raw := rawLines[start]
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || strings.HasPrefix(trimmed, "#") {
		return envLine{kind: lineRaw, raw: raw}, start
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
		return envLine{kind: lineRaw, raw: raw}, start
	}

	keyPart := rest[:eqIdx]
	key := strings.TrimSpace(keyPart)
	if key == "" || strings.ContainsAny(key, " \t#") {
		return envLine{kind: lineRaw, raw: raw}, start
	}

	afterEq := rest[eqIdx+1:]
	valLeadLen := len(afterEq) - len(strings.TrimLeft(afterEq, " \t"))
	sep := keyPart[len(key):] + "=" + afterEq[:valLeadLen]
	valPart := afterEq[valLeadLen:]

	var val string
	var quote byte
	var comment string
	closed := true
	// Whitespace after '=' followed by '#' starts an inline comment on an empty value,
	// not a value starting with '#'; keep the whitespace on the comment so Set preserves separation.
	if valLeadLen > 0 && strings.HasPrefix(valPart, "#") {
		sep = keyPart[len(key):] + "="
		comment = afterEq
	} else {
		val, quote, comment, closed = parseValueAndComment(valPart)
	}
	endIdx := start

	// Accumulate continuation lines for multi-line quoted values until the matching unescaped closing quote.
	if quote != 0 && !closed {
		var buf strings.Builder
		buf.WriteString(val)
		foundClose := false
		for j := start + 1; j < len(rawLines); j++ {
			buf.WriteString(eol)
			line := rawLines[j]
			if closePos := findClosingQuote(line, quote); closePos >= 0 {
				buf.WriteString(line[:closePos])
				comment = line[closePos+1:]
				endIdx = j
				foundClose = true
				break
			}
			buf.WriteString(line)
			endIdx = j
		}
		if foundClose {
			val = buf.String()
		} else {
			// Unterminated quote reaching EOF: preserve raw block verbatim so Render never fabricates a quote.
			rawBlock := strings.Join(rawLines[start:endIdx+1], eol)
			return envLine{kind: lineRaw, raw: rawBlock}, endIdx
		}
	}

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
	}, endIdx
}

func findClosingQuote(s string, q byte) int {
	escaped := false
	for i := 0; i < len(s); i++ {
		if q == '"' && s[i] == '\\' && !escaped {
			escaped = true
			continue
		}
		if s[i] == q && !escaped {
			return i
		}
		escaped = false
	}
	return -1
}

func parseValueAndComment(s string) (val string, quote byte, comment string, closed bool) {
	if s == "" {
		return "", 0, "", true
	}
	if s[0] == '"' || s[0] == '\'' {
		q := s[0]
		if closePos := findClosingQuote(s[1:], q); closePos >= 0 {
			return s[1 : 1+closePos], q, s[2+closePos:], true
		}
		return s[1:], q, "", false
	}
	for i := 0; i < len(s); i++ {
		if s[i] == '#' && i > 0 && (s[i-1] == ' ' || s[i-1] == '\t') {
			j := i
			for j > 0 && (s[j-1] == ' ' || s[j-1] == '\t') {
				j--
			}
			return s[:j], 0, s[j:], true
		}
	}
	trimmed := strings.TrimRight(s, " \t")
	return trimmed, 0, s[len(trimmed):], true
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
	if len(d.lines) > 0 && d.hasEOF {
		b.WriteString(eol)
	}
	return b.String()
}

// RewriteContext provides all dynamic values interpolated during lossless .env isolation.
type RewriteContext struct {
	WorktreeSlug   string
	Origin         string
	ServiceOrigins map[string]string
	DBDatabase     string
	// MainEnv is the main checkout's merged settings, which one env file alone may not show.
	// DBServer is the host:port the worktree's database is on.
	DBServer   string
	MainEnv    map[string]string
	MailHost   string
	MailPort   int
	InboxURL   string
	WebhookURL string
	// RedisDB is the leased database; zero in prefix mode and without isolation.
	RedisDB int
	// RedisEndpoint is the server RedisDB was leased on; no other is numbered.
	RedisEndpoint string
	RedisMode     string // "db", "prefix", or empty without isolation
	WorktreeSlot  int
	StoragePath   string
	// Approve sees what a file will hold before it is written and may refuse it.
	Approve func(values map[string]string) error
	preview bool
}

// RewriteResult summarizes what happened while isolating a single .env file.
type RewriteResult struct {
	File            string                  `json:"file"`
	Source          string                  `json:"source"`
	Skipped         bool                    `json:"skipped,omitempty"`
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

// Isolated is what IsolateTracked would write across cfg's env files, merged as Load merges them,
// without writing any.
func Isolated(mainRepoRoot, worktreeRoot string, cfg *config.Config, rctx RewriteContext, masker *redact.Masker) (map[string]string, error) {
	out := map[string]string{}
	rctx.preview = true
	rctx.Approve = func(values map[string]string) error {
		for k, v := range values {
			if _, ok := out[k]; !ok {
				out[k] = v
			}
		}
		return nil
	}
	for _, rel := range cfg.Env.Files {
		if _, err := IsolateFile(mainRepoRoot, worktreeRoot, rel, cfg, rctx, masker); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// IsolateFile generates an isolated .env file in worktreeRoot from mainRepoRoot according to cfg.
// It refuses to overwrite files in place when worktreeRoot equals mainRepoRoot.
func IsolateFile(mainRepoRoot, worktreeRoot, relPath string, cfg *config.Config, rctx RewriteContext, masker *redact.Masker) (*RewriteResult, error) {
	return IsolateTracked(mainRepoRoot, worktreeRoot, relPath, cfg, rctx, masker, &fileinput.Snapshot{})
}

func IsolateTracked(mainRepoRoot, worktreeRoot, relPath string, cfg *config.Config, rctx RewriteContext, masker *redact.Masker, inputs *fileinput.Snapshot) (*RewriteResult, error) {
	mainEnvPath := filepath.Join(mainRepoRoot, filepath.FromSlash(relPath))

	// Never rewrite the main repository's .env in place (protects live keys and developer config).
	if gitwt.PathEqual(mainRepoRoot, worktreeRoot) {
		if masker != nil {
			if b, err := os.ReadFile(mainEnvPath); err == nil {
				for k, v := range Parse(string(b)).Map() {
					masker.AddEnv(k, v)
				}
			}
		}
		return &RewriteResult{
			File:    relPath,
			Source:  "skipped (main checkout preserved untouched)",
			Skipped: true,
		}, nil
	}

	exampleCandidates := []string{
		mainEnvPath + ".example",
		filepath.Join(worktreeRoot, filepath.FromSlash(relPath)+".example"),
		mainEnvPath + ".template",
	}

	var mainDoc *Document
	if b, err := inputs.ReadFile(mainEnvPath); err != nil {
		return nil, err
	} else if b != nil {
		mainDoc = Parse(string(b))
	}
	var exampleDoc *Document
	exampleSrc := ""
	if cfg.Env.DefaultPolicy == "template-only" || cfg.Env.DefaultPolicy != "strict" && mainDoc == nil {
		for _, cand := range exampleCandidates {
			if b, err := inputs.ReadFile(cand); err != nil {
				return nil, err
			} else if b != nil {
				exampleDoc = Parse(string(b))
				exampleSrc = cand
				break
			}
		}
	}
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
			doc.hasEOF = true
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
		doc.hasEOF = true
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
			doc.hasEOF = true
			sourceUsed = "empty"
		}
	}

	res := &RewriteResult{
		File:   relPath,
		Source: sourceUsed,
	}

	blocked := func(k, v string) (string, bool) { return blockedLiveKey(cfg, k, v) }
	// passed is the main value of k when the policy would write it into a worktree file.
	passed := func(k string) string {
		_, shared := shareSet[k]
		_, suffixed := suffixSet[k]
		switch cfg.Env.DefaultPolicy {
		case "template-only":
			if !shared {
				return ""
			}
		case "strict":
			if !shared && !suffixed {
				return ""
			}
		}
		if _, no := blocked(k, rctx.MainEnv[k]); no {
			return ""
		}
		return rctx.MainEnv[k]
	}

	if cfg.Guard.BlockLiveKeys {
		for _, k := range doc.Keys() {
			v, _ := doc.Get(k)
			if pattern, no := blocked(k, v); no {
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

	vars := map[string]string{
		"ORIGIN":        rctx.Origin,
		"WORKTREE_SLUG": rctx.WorktreeSlug,
		"SLUG":          rctx.WorktreeSlug,
		"SLUG_DNS":      dnsSlug(rctx.WorktreeSlug),
		"DB_DATABASE":   rctx.DBDatabase,
		"INBOX_URL":     rctx.InboxURL,
		"WEBHOOK_URL":   rctx.WebhookURL,
		"STORAGE_PATH":  rctx.StoragePath,
	}
	if rctx.MailPort > 0 {
		vars["MAIL_HOST"] = rctx.MailHost
		vars["MAIL_PORT"] = fmt.Sprintf("%d", rctx.MailPort)
		if cfg.Guard.MailSink {
			vars["SMTP_URL"] = MailValues(rctx.MailHost, rctx.MailPort)["SMTP_URL"]
		}
	}
	if rctx.WorktreeSlot > 0 {
		vars["WORKTREE_SLOT"] = fmt.Sprintf("%d", rctx.WorktreeSlot)
	}
	// Read before anything is rewritten. A file reaching another server stays on that server's database.
	redisDB := 0
	// A lease that names no endpoint has no server to compare with.
	if cfg.Guard.RedisIsolate && (rctx.RedisEndpoint == "" || LeaseServes(doc.Map(), rctx.RedisEndpoint)) {
		redisDB = rctx.RedisDB
	}
	if redisDB > 0 {
		vars["REDIS_DB"] = fmt.Sprintf("%d", rctx.RedisDB)
	}
	for name, origin := range rctx.ServiceOrigins {
		vars["SERVICE_ORIGIN_"+strings.ToUpper(strings.ReplaceAll(name, "-", "_"))] = origin
		vars["SERVICE_ORIGIN."+name] = origin
	}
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

	// Apply DB isolation env key, rewriting URL-shaped DSNs (e.g. DATABASE_URL) instead of replacing them with a bare DB name.
	if cfg.Database.Mode != "none" && cfg.Database.EnvKey != "" && rctx.DBDatabase != "" {
		before := doc.Map()
		existingVal, hasExisting := doc.Get(cfg.Database.EnvKey)
		if hasExisting {
			if rewritten, ok := RewriteDatabaseURL(existingVal, rctx.DBDatabase); ok {
				doc.Set(cfg.Database.EnvKey, rewritten)
			} else {
				doc.Set(cfg.Database.EnvKey, rctx.DBDatabase)
			}
		} else if rewritten, ok := RewriteDatabaseURL(passed(cfg.Database.EnvKey), rctx.DBDatabase); ok {
			// The first file wins the merge, so a bare name here would hide the URL a later file holds.
			doc.Set(cfg.Database.EnvKey, rewritten)
		} else {
			doc.Set(cfg.Database.EnvKey, rctx.DBDatabase)
		}
		res.RewrittenKeys = append(res.RewrittenKeys, cfg.Database.EnvKey)

		isolated := IsolatedDatabaseVars(before, rctx.DBServer, cfg.Database.EnvKey, cfg.Database.Mode, rctx.DBDatabase)
		for _, k := range DatabaseKeys {
			if v, ok := isolated[k]; ok {
				doc.Set(k, v)
				res.RewrittenKeys = append(res.RewrittenKeys, k)
			}
		}
	}

	if cfg.Guard.MailSink && rctx.MailPort > 0 {
		doc.Set("MAIL_MAILER", "smtp")
		doc.Set("MAIL_HOST", rctx.MailHost)
		doc.Set("MAIL_PORT", fmt.Sprintf("%d", rctx.MailPort))
		doc.Set("MAIL_ENCRYPTION", "null")
		res.RewrittenKeys = append(res.RewrittenKeys, "MAIL_HOST", "MAIL_PORT")
		values := MailValues(rctx.MailHost, rctx.MailPort)
		for _, k := range slices.Sorted(maps.Keys(values)) {
			if _, ok := doc.Get(k); ok {
				doc.Set(k, values[k])
				res.RewrittenKeys = append(res.RewrittenKeys, k)
			}
		}
		plain := PlainMail(doc.Map())
		for _, k := range slices.Sorted(maps.Keys(plain)) {
			doc.Set(k, plain[k])
			res.RewrittenKeys = append(res.RewrittenKeys, k)
		}
	}
	if cfg.Guard.WebhookSink && rctx.WebhookURL != "" {
		doc.Set("ARBOVEIL_INBOX_URL", rctx.InboxURL)
		doc.Set("ARBOVEIL_WEBHOOK_URL", rctx.WebhookURL)
	}
	redis := ReadRedis(doc.Map())
	isolateRedis := cfg.Guard.RedisIsolate && (rctx.RedisDB > 0 || rctx.RedisMode == "prefix")
	if isolateRedis {
		prefix := RedisPrefix(rctx.WorktreeSlug)
		if redisDB > 0 {
			db := fmt.Sprintf("%d", redisDB)
			doc.Set("REDIS_DB", db)
			doc.Set("REDIS_CACHE_DB", db)
			res.RewrittenKeys = append(res.RewrittenKeys, "REDIS_DB")
		}
		if _, suffixed := suffixSet["CACHE_PREFIX"]; !suffixed {
			doc.Set("CACHE_PREFIX", prefix)
		}
		for _, k := range RedisURLKeys {
			v, ok := doc.Get(k)
			if !ok {
				continue
			}
			u, ok := parseRedisURL(v)
			if !ok || rctx.RedisEndpoint != "" && RedisEndpoint(u.Hostname(), u.Port()) != rctx.RedisEndpoint {
				continue
			}
			if rewritten, ok := RewriteRedisURL(v, rctx.RedisDB); ok {
				doc.Set(k, rewritten)
				res.RewrittenKeys = append(res.RewrittenKeys, k)
			}
		}
		for _, k := range redisPrefixKeys {
			_, present := doc.Get(k)
			// A worktree sharing a database has only the prefix to separate it, so add one.
			if k == "REDIS_PREFIX" && redisDB == 0 {
				present = true
			}
			if _, suffixed := suffixSet[k]; present && !suffixed {
				doc.Set(k, prefix)
				res.RewrittenKeys = append(res.RewrittenKeys, k)
			}
		}
	}
	if cfg.Guard.StorageIsolate && rctx.StoragePath != "" {
		doc.Set("ARBOVEIL_STORAGE_PATH", rctx.StoragePath)
	}
	// Keys the config shares or suffixes already say what they should hold.
	kept := maps.Clone(shareSet)
	maps.Copy(kept, suffixSet)
	if cfg.Guard.StorageIsolate && rctx.WorktreeSlug != "" {
		res.RewrittenKeys = append(res.RewrittenKeys, isolateSidecars(doc, rctx.MainEnv, passed, kept, cfg, rctx.WorktreeSlug)...)
	}
	// Without a name of its own, a worktree's stack is named after its directory, which can repeat.
	_, named := doc.Get("COMPOSE_PROJECT_NAME")
	if _, keep := kept["COMPOSE_PROJECT_NAME"]; !keep && rctx.WorktreeSlug != "" && (named || config.ComposeFile(worktreeRoot) != "" || config.ComposeFile(mainRepoRoot) != "") {
		doc.Set("COMPOSE_PROJECT_NAME", cfg.Project+"_av_"+rctx.WorktreeSlug)
		res.RewrittenKeys = append(res.RewrittenKeys, "COMPOSE_PROJECT_NAME")
	}

	rewriteKeys := make([]string, 0, len(cfg.Env.Rewrite))
	for k := range cfg.Env.Rewrite {
		rewriteKeys = append(rewriteKeys, k)
	}
	sort.Strings(rewriteKeys)
	currentMap := doc.Map()
	if isolateRedis {
		// Only fill what the file lacks, so a reference to a present key still reads it.
		for k, v := range map[string]string{"REDIS_URL": redisURL(redis, redisDB), "REDIS_PREFIX": RedisPrefix(rctx.WorktreeSlug)} {
			if _, ok := currentMap[k]; !ok {
				vars[k] = v
			}
		}
	}
	for _, k := range rewriteKeys {
		rendered := Interpolate(cfg.Env.Rewrite[k], vars, currentMap)
		doc.Set(k, rendered)
		currentMap[k] = rendered
		res.RewrittenKeys = append(res.RewrittenKeys, k)
	}
	// Set reaches only the last line of a key, so an earlier line would keep its live key in the file.
	doc.blankShadowed(func(k, v string) bool {
		_, no := blocked(k, v)
		return no
	})
	if cfg.Guard.BlockLiveKeys {
		doc.scrubNonValues()
	}

	destPath := filepath.Join(worktreeRoot, filepath.FromSlash(relPath))
	if src, err := os.Stat(mainEnvPath); err == nil {
		if dest, e := os.Stat(destPath); e == nil && os.SameFile(src, dest) {
			return nil, fmt.Errorf("refusing to rewrite main environment through %s", destPath)
		}
	}
	if rctx.Approve != nil {
		if err := rctx.Approve(doc.Map()); err != nil {
			return nil, err
		}
	}
	if rctx.preview {
		return res, nil
	}
	if err := os.MkdirAll(filepath.Dir(destPath), 0o755); err != nil {
		return nil, err
	}
	if err := inputs.Write(destPath, []byte(doc.Render()), 0o600, false); err != nil {
		return nil, err
	}
	res.KeysWritten = len(doc.Keys())
	return res, nil
}

// blockedLiveKey reports whether block_live_keys keeps this value out of a worktree file.
func blockedLiveKey(cfg *config.Config, key, value string) (string, bool) {
	pattern, isLive := redact.DetectLiveKey(value)
	shared := cfg.Env.DefaultPolicy != "strict" && slices.Contains(cfg.Env.Share, key)
	return pattern, cfg.Guard.BlockLiveKeys && isLive && !shared
}

// scrubNonValues removes live keys from comments, trailing text and unparsed
// lines. env.share passes values only, so a shared key is removed here too.
func (d *Document) scrubNonValues() {
	for i := range d.lines {
		d.lines[i].raw = redact.RemoveLiveKeys(d.lines[i].raw)
		d.lines[i].inlineComment = redact.RemoveLiveKeys(d.lines[i].inlineComment)
	}
}

// blankShadowed empties the earlier lines of repeated keys that match.
func (d *Document) blankShadowed(match func(key, value string) bool) {
	for i, l := range d.lines {
		if l.kind == lineKV && d.index[l.key] != i && match(l.key, l.value) {
			d.lines[i].value = ""
		}
	}
}
