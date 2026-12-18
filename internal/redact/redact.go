package redact

import (
	"bytes"
	"encoding/json"
	"regexp"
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
	name string
	re   *regexp.Regexp
}

var livePatterns = []livePattern{
	{name: "stripe_live_secret", re: regexp.MustCompile(`\bsk_live_[A-Za-z0-9_]{6,}\b`)},
	{name: "stripe_live_restricted", re: regexp.MustCompile(`\brk_live_[A-Za-z0-9_]{6,}\b`)},
	{name: "stripe_live_publishable", re: regexp.MustCompile(`\bpk_live_[A-Za-z0-9_]{6,}\b`)},
	{name: "aws_access_key", re: regexp.MustCompile(`\bAKIA[0-9A-Z]{16}\b`)},
	{name: "github_pat", re: regexp.MustCompile(`\b(ghp|gho|ghu|ghs|ghr)_[A-Za-z0-9]{20,}\b`)},
	{name: "slack_token", re: regexp.MustCompile(`\bxox[baprs]-[A-Za-z0-9-]{10,}\b`)},
	{name: "sendgrid_key", re: regexp.MustCompile(`\bSG\.[A-Za-z0-9_-]{12,}\.[A-Za-z0-9_-]{12,}\b`)},
	{name: "openai_key", re: regexp.MustCompile(`\bsk-(?:proj-)?[A-Za-z0-9_-]{20,}\b`)},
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
		if p.re.MatchString(v) {
			return p.name, true
		}
	}
	return "", false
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

// Scrub replaces all registered secrets and recognized live-key patterns in text with [REDACTED].
func (m *Masker) Scrub(text string) string {
	if text == "" {
		return text
	}
	out := text
	if m != nil {
		m.mu.RLock()
		secrets := make([]string, len(m.sorted))
		copy(secrets, m.sorted)
		m.mu.RUnlock()
		for _, s := range secrets {
			out = strings.ReplaceAll(out, s, "[REDACTED]")
		}
	}
	for _, p := range livePatterns {
		out = p.re.ReplaceAllString(out, "[REDACTED]")
	}
	return out
}

// MarshalIndentedJSON scrubs all string values and map keys BEFORE JSON escaping so secrets
// containing <, >, &, ", or \ cannot bypass masking via JSON escape sequences.
func (m *Masker) MarshalIndentedJSON(v any) ([]byte, error) {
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
	enc.SetIndent("", "  ")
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
