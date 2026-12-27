package redact

import (
	"bytes"
	"encoding/json"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
)

// LiveKeyFinding describes a live-looking production credential detected in an env file.
type LiveKeyFinding struct {
	File    string `json:"file"`
	Key     string `json:"key"`
	Pattern string `json:"pattern"`
	Masked  string `json:"masked_value"`
}

type livePattern struct {
	name   string
	hint   string
	minLen int
	re     *regexp.Regexp
}

var livePatterns = []livePattern{
	{name: "stripe_live_secret", hint: "sk_live_", minLen: 14, re: regexp.MustCompile(`\bsk_live_[A-Za-z0-9_]{6,}\b`)},
	{name: "stripe_live_restricted", hint: "rk_live_", minLen: 14, re: regexp.MustCompile(`\brk_live_[A-Za-z0-9_]{6,}\b`)},
	{name: "stripe_live_publishable", hint: "pk_live_", minLen: 14, re: regexp.MustCompile(`\bpk_live_[A-Za-z0-9_]{6,}\b`)},
	{name: "aws_access_key", hint: "AKIA", minLen: 20, re: regexp.MustCompile(`\bAKIA[0-9A-Z]{16}\b`)},
	{name: "github_pat", hint: "gh", minLen: 24, re: regexp.MustCompile(`\b(ghp|gho|ghu|ghs|ghr)_[A-Za-z0-9]{20,}\b`)},
	{name: "slack_token", hint: "xox", minLen: 15, re: regexp.MustCompile(`\bxox[baprs]-[A-Za-z0-9-]{10,}\b`)},
	{name: "sendgrid_key", hint: "SG.", minLen: 28, re: regexp.MustCompile(`\bSG\.[A-Za-z0-9_-]{12,}\.[A-Za-z0-9_-]{12,}\b`)},
	{name: "openai_key", hint: "sk-", minLen: 23, re: regexp.MustCompile(`\bsk-(?:proj-)?[A-Za-z0-9_-]{20,}\b`)},
}

var sensitiveKeyTokens = []string{
	"SECRET",
	"PASSWORD",
	"PASSWD",
	"TOKEN",
	"API_KEY",
	"APIKEY",
	"PRIVATE_KEY",
	"ACCESS_KEY",
	"AUTH_KEY",
	"CREDENTIAL",
	"SIGNING_KEY",
	"ENCRYPTION_KEY",
	"APP_KEY",
	"JWT_KEY",
	"CLIENT_SECRET",
	"WEBHOOK_SECRET",
	"DSN",
}

// IsSensitiveKey reports whether an environment variable name is likely to hold a secret.
func IsSensitiveKey(key string) bool {
	upper := strings.ToUpper(strings.TrimSpace(key))
	if upper == "" {
		return false
	}
	if strings.HasSuffix(upper, "_KEY") || strings.HasSuffix(upper, "_PASS") || strings.HasSuffix(upper, "_SECRET") || strings.HasSuffix(upper, "_TOKEN") {
		return true
	}
	for _, tok := range sensitiveKeyTokens {
		if strings.Contains(upper, tok) {
			return true
		}
	}
	return false
}

// DetectLiveKey returns the pattern name if value matches a live-looking production credential.
func DetectLiveKey(value string) (string, bool) {
	v := strings.TrimSpace(value)
	if v == "" {
		return "", false
	}
	for _, p := range livePatterns {
		if len(v) >= p.minLen && strings.Contains(v, p.hint) && p.re.MatchString(v) {
			return p.name, true
		}
	}
	return "", false
}

// RemoveLiveKeys cuts every live-looking credential out of text and keeps the rest.
func RemoveLiveKeys(text string) string {
	for _, p := range livePatterns {
		if len(text) >= p.minLen && strings.Contains(text, p.hint) {
			text = p.re.ReplaceAllString(text, "")
		}
	}
	return text
}

// MaskValue returns a safe redacted representation of a secret value without leaking its content.
func MaskValue(value string) string {
	v := strings.TrimSpace(value)
	if v == "" {
		return ""
	}
	if len(v) <= 6 {
		return "***"
	}
	// Preserve only a short non-sensitive prefix if it has a known marker like sk_live_ -> sk_l...***
	return v[:3] + "***"
}

// Masker scrubs registered secret literals and live-key patterns from arbitrary output strings.
type Masker struct {
	mu      sync.RWMutex
	secrets map[string]struct{}
	sorted  []string
}

// NewMasker creates an empty secret masker.
func NewMasker() *Masker {
	return &Masker{
		secrets: make(map[string]struct{}),
	}
}

// Add registers a secret value to scrub from outputs. Very short values (<4 chars) are ignored to avoid corrupting JSON syntax.
func (m *Masker) Add(val string) {
	v := strings.TrimSpace(val)
	if len(v) < 4 {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, exists := m.secrets[v]; exists {
		return
	}
	m.secrets[v] = struct{}{}
	m.sorted = append(m.sorted, v)
	// Longest first prevents partial prefix replacement from leaving fragments behind.
	sort.Slice(m.sorted, func(i, j int) bool {
		return len(m.sorted[i]) > len(m.sorted[j])
	})
}

// AddEnv registers secret values from a key/value pair when the key is sensitive or matches a live key pattern.
func (m *Masker) AddEnv(key, val string) {
	if IsSensitiveKey(key) {
		m.Add(val)
		return
	}
	if _, ok := DetectLiveKey(val); ok {
		m.Add(val)
	}
}

func (m *Masker) LongestSecret() int {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if len(m.sorted) == 0 {
		return 0
	}
	return len(m.sorted[0])
}

// Scrub replaces all registered secrets and recognized live-key patterns in text with [REDACTED].
func (m *Masker) Scrub(text string) string {
	if text == "" {
		return text
	}
	out := text
	if m != nil {
		m.mu.RLock()
		for _, s := range m.sorted {
			out = strings.ReplaceAll(out, s, "[REDACTED]")
		}
		m.mu.RUnlock()
	}
	for _, p := range livePatterns {
		if len(out) >= p.minLen && strings.Contains(out, p.hint) {
			out = p.re.ReplaceAllString(out, "[REDACTED]")
		}
	}
	return out
}

// spans lists where text holds a registered secret or a live key, in order and
// with overlapping finds joined, so that replacing one find cannot hide the rest
// of another.
func (m *Masker) spans(text string) [][]int {
	var found [][]int
	if m != nil {
		m.mu.RLock()
		for _, s := range m.sorted {
			first := len(found)
			for at := 0; ; {
				i := strings.Index(text[at:], s)
				if i < 0 {
					break
				}
				from := at + i
				// Joined here as well: a repetitive secret overlaps itself at
				// every byte.
				if n := len(found); n > first && from < found[n-1][1] {
					found[n-1][1] = from + len(s)
				} else {
					found = append(found, []int{from, from + len(s)})
				}
				at = from + 1
			}
		}
		m.mu.RUnlock()
	}
	for _, p := range livePatterns {
		if len(text) >= p.minLen && strings.Contains(text, p.hint) {
			found = append(found, p.re.FindAllStringIndex(text, -1)...)
		}
	}
	slices.SortFunc(found, func(a, b []int) int { return a[0] - b[0] })
	joined := found[:0]
	for _, s := range found {
		if n := len(joined); n > 0 && s[0] < joined[n-1][1] {
			joined[n-1][1] = max(joined[n-1][1], s[1])
			continue
		}
		joined = append(joined, s)
	}
	return joined
}

// Cover widens text[from:to] until no secret crosses either end, so that a
// caller replacing that span leaves no part of one behind.
func (m *Masker) Cover(text string, from, to int) (int, int) {
	for _, s := range m.spans(text) {
		if s[0] < from && s[1] > from {
			from = s[0]
		}
		if s[0] < to && s[1] > to {
			to = s[1]
		}
	}
	return from, to
}

// ScrubCut is Scrub for a text that was cut, also saying where position cut of text ends up, so that a
// caller can trim by the original bytes. A cut inside a redacted span moves to
// its start.
func (m *Masker) ScrubCut(text string, cut int) (string, int) {
	if text == "" {
		return text, 0
	}
	const marker = "[REDACTED]"
	out := text
	replace := func(spans [][]int) {
		if len(spans) == 0 {
			return
		}
		var b strings.Builder
		last, moved := 0, cut
		for _, s := range spans {
			b.WriteString(out[last:s[0]])
			b.WriteString(marker)
			last = s[1]
			switch {
			case s[1] <= cut:
				moved += len(marker) - (s[1] - s[0])
			case s[0] < cut:
				moved -= cut - s[0]
			}
		}
		b.WriteString(out[last:])
		out, cut = b.String(), moved
	}
	replace(m.spans(text))
	// A replacement can leave a new word boundary, and so a new match.
	for _, p := range livePatterns {
		if len(out) >= p.minLen && strings.Contains(out, p.hint) {
			replace(p.re.FindAllStringIndex(out, -1))
		}
	}
	return out, cut
}

// ScrubRequestURI formats u like u.RequestURI() while redacting query values,
// bare query segments, opaque credentials, and any registered secrets or
// live-key patterns in the path or query keys (including percent-encoded forms)
// without mutating u.
func (m *Masker) ScrubRequestURI(u *url.URL) string {
	if u == nil {
		return ""
	}
	if u.Opaque != "" {
		raw := u.Opaque
		if strings.HasPrefix(raw, "//") && u.Scheme != "" {
			raw = u.Scheme + ":" + raw
		}
		pathPart, embeddedQuery, hasEmbeddedQuery := strings.Cut(raw, "?")
		cleanPath := m.scrubURLPart(stripOpaqueUserinfo(pathPart), false)
		switch {
		case hasEmbeddedQuery && u.RawQuery != "":
			if embeddedQuery == "" {
				return cleanPath + "?" + m.scrubRawQuery(u.RawQuery)
			}
			return cleanPath + "?" + m.scrubRawQuery(embeddedQuery) + "&" + m.scrubRawQuery(u.RawQuery)
		case hasEmbeddedQuery:
			return cleanPath + "?" + m.scrubRawQuery(embeddedQuery)
		case u.RawQuery != "":
			return cleanPath + "?" + m.scrubRawQuery(u.RawQuery)
		case u.ForceQuery:
			return cleanPath + "?"
		default:
			return cleanPath
		}
	}

	rawPath := u.EscapedPath()
	if rawPath == "" {
		rawPath = "/"
	}
	cleanPath := m.scrubURLPart(rawPath, false)
	if u.RawQuery != "" {
		return cleanPath + "?" + m.scrubRawQuery(u.RawQuery)
	}
	if u.ForceQuery {
		return cleanPath + "?"
	}
	return cleanPath
}

// ScrubRequestURIString applies the same URL protections as ScrubRequestURI to
// an already-formatted request URI string.
func (m *Masker) ScrubRequestURIString(rawURI string) string {
	if rawURI == "" {
		return ""
	}
	pathPart, queryPart, hasQuery := strings.Cut(rawURI, "?")
	if !strings.HasPrefix(pathPart, "/") {
		pathPart = stripOpaqueUserinfo(pathPart)
	}
	cleanPath := m.scrubURLPart(pathPart, false)
	if !hasQuery {
		return cleanPath
	}
	if queryPart == "" {
		return cleanPath + "?"
	}
	return cleanPath + "?" + m.scrubRawQuery(queryPart)
}

func (m *Masker) scrubURLPart(s string, query bool) string {
	if s == "" {
		return ""
	}
	scrubbedRaw := m.Scrub(s)
	if !strings.ContainsRune(scrubbedRaw, '%') && (!query || !strings.ContainsRune(scrubbedRaw, '+')) {
		return scrubbedRaw
	}
	decoded := unescapePercent(scrubbedRaw, query)
	scrubbedDecoded := m.Scrub(decoded)
	if scrubbedDecoded != decoded {
		return scrubbedDecoded
	}
	return scrubbedRaw
}

func (m *Masker) scrubRawQuery(raw string) string {
	if raw == "" {
		return ""
	}
	// Scrub before splitting so registered secrets containing '&' or ';' cannot split across keys.
	scrubbed := m.Scrub(raw)
	var b strings.Builder
	b.Grow(len(scrubbed))
	for i := 0; i < len(scrubbed); {
		j := i
		for j < len(scrubbed) && scrubbed[j] != '&' && scrubbed[j] != ';' {
			j++
		}
		part := scrubbed[i:j]
		if part != "" {
			if key, val, hasEq := strings.Cut(part, "="); hasEq {
				cleanKey := m.scrubURLPart(key, true)
				// A percent- or plus-encoded secret spanning the '=' delimiter would miss
				// both raw Scrub(raw) and scrubURLPart(key); redact the whole segment.
				if m.scrubURLPart(key+"=", true) != cleanKey+"=" {
					b.WriteString("[REDACTED]")
				} else {
					b.WriteString(cleanKey)
					b.WriteByte('=')
					if val != "" {
						b.WriteString("[REDACTED]")
					}
				}
			} else {
				b.WriteString("[REDACTED]")
			}
		}
		if j < len(scrubbed) {
			b.WriteByte(scrubbed[j])
			i = j + 1
		} else {
			break
		}
	}
	return b.String()
}

func stripOpaqueUserinfo(s string) string {
	idx := strings.Index(s, "//")
	if idx < 0 {
		return s
	}
	rest := s[idx+2:]
	end := strings.IndexAny(rest, "/?#")
	authority := rest
	if end >= 0 {
		authority = rest[:end]
	}
	at := strings.LastIndexByte(authority, '@')
	if at < 0 {
		return s
	}
	return s[:idx+2] + "[REDACTED]@" + rest[at+1:]
}

func unescapePercent(s string, query bool) string {
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		if query && s[i] == '+' {
			b.WriteByte(' ')
			continue
		}
		if s[i] == '%' && i+2 < len(s) {
			hi, ok1 := fromHex(s[i+1])
			lo, ok2 := fromHex(s[i+2])
			if ok1 && ok2 {
				b.WriteByte(hi<<4 | lo)
				i += 2
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

func fromHex(c byte) (byte, bool) {
	switch {
	case '0' <= c && c <= '9':
		return c - '0', true
	case 'a' <= c && c <= 'f':
		return c - 'a' + 10, true
	case 'A' <= c && c <= 'F':
		return c - 'A' + 10, true
	default:
		return 0, false
	}
}

// MarshalIndentedJSON scrubs all string values and map keys BEFORE JSON escaping so secrets
// containing <, >, &, ", or \ cannot bypass masking via JSON escape sequences.
func (m *Masker) MarshalIndentedJSON(v any) ([]byte, error) {
	return m.marshalJSON(v, "  ")
}

// MarshalCompactJSON is MarshalIndentedJSON on one line, for readers that pay by the byte.
func (m *Masker) MarshalCompactJSON(v any) ([]byte, error) {
	return m.marshalJSON(v, "")
}

func (m *Masker) marshalJSON(v any, indent string) ([]byte, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var generic any
	if err := dec.Decode(&generic); err != nil {
		return nil, err
	}
	scrubbed := m.scrubAny(generic)

	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", indent)
	if err := enc.Encode(scrubbed); err != nil {
		return nil, err
	}
	return bytes.TrimRight(buf.Bytes(), "\n"), nil
}

func (m *Masker) scrubAny(v any) any {
	switch x := v.(type) {
	case string:
		return m.Scrub(x)
	case []any:
		out := make([]any, len(x))
		for i, item := range x {
			out[i] = m.scrubAny(item)
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, val := range x {
			out[m.Scrub(k)] = m.scrubAny(val)
		}
		return out
	default:
		return v
	}
}
