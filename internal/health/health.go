package health

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/niks0501/arboveil/internal/aperr"
	"github.com/niks0501/arboveil/internal/gitwt"
	"github.com/niks0501/arboveil/internal/redact"
)

const (
	// EnvDisable is the environment kill switch for Arboveil CLI preflight and hooks.
	EnvDisable = "ARBOVEIL_DISABLE"

	maxFailureHistory = 50
	// AutoBreakerMode auto-pauses a failing repo/harness until version update, valid drift payload, doctor pass, or bypass off.
	AutoBreakerMode = "auto-breaker"
)

// BypassRecord is persisted to gitignored local state (~/.arboveil/bypass.json or .arboveil/bypass.json).
type BypassRecord struct {
	Enabled   bool   `json:"enabled"`
	Scope     string `json:"scope"`  // "project" | "global"
	Source    string `json:"source"` // "manual"
	Reason    string `json:"reason,omitempty"`
	UpdatedAt string `json:"updated_at"`
}

// FailureRecord captures a redacted hook or integration failure in ~/.arboveil/health.json.
type FailureRecord struct {
	Timestamp       string `json:"timestamp"`
	Repo            string `json:"repo"`
	Harness         string `json:"harness"`
	Code            string `json:"code"`
	Category        string `json:"category"`
	Message         string `json:"message"`
	ArboveilVersion string `json:"arboveil_version,omitempty"`
	GitVersion      string `json:"git_version,omitempty"`
}

// BreakerState tracks per-repo/harness auto-breaker state stamped with Arboveil and Git versions.
type BreakerState struct {
	Open                bool   `json:"open"`
	Repo                string `json:"repo"`
	Harness             string `json:"harness"`
	Reason              string `json:"reason,omitempty"`
	Code                string `json:"code,omitempty"`
	ConsecutiveFailures int    `json:"consecutive_failures"`
	TrippedAt           string `json:"tripped_at,omitempty"`
	ArboveilVersion     string `json:"arboveil_version,omitempty"`
	GitVersion          string `json:"git_version,omitempty"`
}

// HealthFile is stored at <homeDir>/health.json.
type HealthFile struct {
	Version      int                     `json:"version"`
	BreakerMode  string                  `json:"breaker_mode"`
	Failures     []FailureRecord         `json:"failures"`
	Breakers     map[string]BreakerState `json:"breakers"`
	LastResetAt  string                  `json:"last_reset_at,omitempty"`
	LastResetWhy string                  `json:"last_reset_why,omitempty"`
}

// KillSwitchEnabled reports whether ARBOVEIL_DISABLE=1 is set in the environment.
func KillSwitchEnabled() bool {
	return strings.TrimSpace(os.Getenv(EnvDisable)) == "1"
}

// GlobalBypassPath returns <homeDir>/bypass.json.
func GlobalBypassPath(homeDir string) string {
	return filepath.Join(homeDir, "bypass.json")
}

// ProjectBypassPath returns <repoRoot>/.arboveil/bypass.json (local gitignored state).
func ProjectBypassPath(repoRoot string) string {
	return filepath.Join(repoRoot, ".arboveil", "bypass.json")
}

// HealthPath returns <homeDir>/health.json.
func HealthPath(homeDir string) string {
	return filepath.Join(homeDir, "health.json")
}

// RepoKey returns a stable normalized key for a repository/worktree path.
func RepoKey(path string) string {
	if path == "" {
		return "unknown"
	}
	return strings.ToLower(filepath.ToSlash(gitwt.NormalizePath(path)))
}

func breakerKey(repoKey, harness string) string {
	h := strings.ToLower(strings.TrimSpace(harness))
	if h == "" {
		h = "generic"
	}
	return repoKey + "::" + h
}

// ReadBypass reads a bypass record if present and enabled.
func ReadBypass(path string) (*BypassRecord, error) {
	b, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var rec BypassRecord
	if err := json.Unmarshal(b, &rec); err != nil {
		return nil, err
	}
	return &rec, nil
}

// WriteBypass writes a bypass record atomically.
func WriteBypass(path string, rec BypassRecord) error {
	if rec.UpdatedAt == "" {
		rec.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	}
	if rec.Source == "" {
		rec.Source = "manual"
	}
	return writeJSONAtomic(path, rec)
}

// EnsureLocalIgnore guarantees <repoRoot>/.arboveil/bypass.json is ignored locally via
// .git/info/exclude when .gitignore does not already ignore it, keeping tracked files untouched.
func EnsureLocalIgnore(repoRoot string) {
	if repoRoot == "" {
		return
	}
	check := exec.Command("git", "check-ignore", "-q", ".arboveil/bypass.json")
	check.Dir = repoRoot
	if err := check.Run(); err == nil {
		return
	}
	wt, err := gitwt.Detect(repoRoot)
	if err != nil || wt.GitCommonDir == "" {
		return
	}
	excludePath := filepath.Join(wt.GitCommonDir, "info", "exclude")
	_ = os.MkdirAll(filepath.Dir(excludePath), 0o755)
	existing, _ := os.ReadFile(excludePath)
	for _, line := range strings.Split(strings.ReplaceAll(string(existing), "\r\n", "\n"), "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == ".arboveil/" || trimmed == ".arboveil" || trimmed == "/.arboveil/" || trimmed == "/.arboveil" {
			return
		}
	}
	var buf strings.Builder
	buf.Write(existing)
	if len(existing) > 0 && !strings.HasSuffix(string(existing), "\n") {
		buf.WriteByte('\n')
	}
	buf.WriteString(".arboveil/\n")
	_ = os.WriteFile(excludePath, []byte(buf.String()), 0o644)
}

// ClearBypass removes a bypass file if it exists.
func ClearBypass(path string) error {
	err := os.Remove(path)
	if os.IsNotExist(err) {
		return nil
	}
	return err
}

// EffectiveBypass describes why Arboveil is currently bypassed, if at all.
type EffectiveBypass struct {
	Bypassed bool   `json:"bypassed"`
	Scope    string `json:"scope,omitempty"`  // "env" | "global" | "project" | "breaker"
	Source   string `json:"source,omitempty"` // "env" | "manual" | "auto-breaker"
	Reason   string `json:"reason,omitempty"`
}

// CheckBypass evaluates env kill switch, global bypass, and project bypass in order.
func CheckBypass(homeDir, repoRoot string) EffectiveBypass {
	if KillSwitchEnabled() {
		return EffectiveBypass{
			Bypassed: true,
			Scope:    "env",
			Source:   "env",
			Reason:   EnvDisable + "=1",
		}
	}
	if homeDir != "" {
		if rec, err := ReadBypass(GlobalBypassPath(homeDir)); err == nil && rec != nil && rec.Enabled {
			reason := rec.Reason
			if reason == "" {
				reason = "global bypass enabled"
			}
			return EffectiveBypass{
				Bypassed: true,
				Scope:    "global",
				Source:   rec.Source,
				Reason:   reason,
			}
		}
	}
	if repoRoot != "" {
		if rec, err := ReadBypass(ProjectBypassPath(repoRoot)); err == nil && rec != nil && rec.Enabled {
			reason := rec.Reason
			if reason == "" {
				reason = "project bypass enabled"
			}
			return EffectiveBypass{
				Bypassed: true,
				Scope:    "project",
				Source:   rec.Source,
				Reason:   reason,
			}
		}
	}
	return EffectiveBypass{}
}

// LoadHealth reads <homeDir>/health.json, returning an empty initialized HealthFile if missing or unreadable.
func LoadHealth(homeDir string) *HealthFile {
	h := &HealthFile{
		Version:     1,
		BreakerMode: AutoBreakerMode,
		Failures:    []FailureRecord{},
		Breakers:    map[string]BreakerState{},
	}
	if homeDir == "" {
		return h
	}
	b, err := os.ReadFile(HealthPath(homeDir))
	if err != nil {
		return h
	}
	if err := json.Unmarshal(b, h); err != nil {
		return &HealthFile{
			Version:     1,
			BreakerMode: AutoBreakerMode,
			Failures:    []FailureRecord{},
			Breakers:    map[string]BreakerState{},
		}
	}
	if h.Breakers == nil {
		h.Breakers = map[string]BreakerState{}
	}
	if h.Failures == nil {
		h.Failures = []FailureRecord{}
	}
	if h.BreakerMode == "" {
		h.BreakerMode = AutoBreakerMode
	}
	return h
}

// SaveHealth writes <homeDir>/health.json atomically.
func SaveHealth(homeDir string, h *HealthFile) error {
	if homeDir == "" {
		return nil
	}
	if h.Version == 0 {
		h.Version = 1
	}
	if h.BreakerMode == "" {
		h.BreakerMode = AutoBreakerMode
	}
	return writeJSONAtomic(HealthPath(homeDir), h)
}

func isImmediateDrift(code string) bool {
	return code == "HOOK_PAYLOAD_DRIFT" || code == "GIT_CONTRACT_DRIFT"
}

func isBreakerEligible(code string) bool {
	c := aperr.Classify(code)
	if !c.FallbackSafe {
		return false
	}
	return isImmediateDrift(code) || c.Category == "integration_drift" || c.Category == "runtime_unavailable"
}

// RecordFailure appends a redacted failure entry and updates the per-repo/harness auto-breaker.
// Confirmed HOOK_PAYLOAD_DRIFT or GIT_CONTRACT_DRIFT trips on 1 failure; other eligible runtime/drift failures trip on 2 consecutive failures.
// Errors classified as fallback_safe: false never trip the breaker.
func RecordFailure(homeDir, repoRoot, harness, code, msg, arboveilVer, gitVer string, masker *redact.Masker) BreakerState {
	if masker == nil {
		masker = redact.NewMasker()
	}
	repoKey := RepoKey(repoRoot)
	hName := strings.ToLower(strings.TrimSpace(harness))
	if hName == "" {
		hName = "generic"
	}
	cls := aperr.Classify(code)
	cleanMsg := masker.Scrub(msg)
	if len(cleanMsg) > 400 {
		cleanMsg = cleanMsg[:400] + "..."
	}

	h := LoadHealth(homeDir)
	now := time.Now().UTC().Format(time.RFC3339)
	h.Failures = append(h.Failures, FailureRecord{
		Timestamp:       now,
		Repo:            repoKey,
		Harness:         hName,
		Code:            code,
		Category:        cls.Category,
		Message:         cleanMsg,
		ArboveilVersion: arboveilVer,
		GitVersion:      gitVer,
	})
	if len(h.Failures) > maxFailureHistory {
		h.Failures = h.Failures[len(h.Failures)-maxFailureHistory:]
	}

	key := breakerKey(repoKey, hName)
	st := h.Breakers[key]
	st.Repo = repoKey
	st.Harness = hName

	if isBreakerEligible(code) {
		st.ConsecutiveFailures++
		st.Code = code
		st.Reason = cleanMsg
		st.ArboveilVersion = arboveilVer
		st.GitVersion = gitVer
		threshold := 2
		if isImmediateDrift(code) {
			threshold = 1
		}
		if st.ConsecutiveFailures >= threshold {
			if !st.Open {
				st.TrippedAt = now
			}
			st.Open = true
		}
		h.Breakers[key] = st
	}

	_ = SaveHealth(homeDir, h)
	return st
}

// CheckBreaker returns whether the breaker for (repoRoot, harness) is currently open.
// If the stamped Arboveil or Git version changed since the breaker tripped, it resets automatically.
func CheckBreaker(homeDir, repoRoot, harness, arboveilVer, gitVer string) (open bool, st BreakerState, autoReset bool) {
	if homeDir == "" {
		return false, BreakerState{}, false
	}
	h := LoadHealth(homeDir)
	repoKey := RepoKey(repoRoot)
	key := breakerKey(repoKey, harness)
	cur, ok := h.Breakers[key]
	if !ok || !cur.Open {
		return false, cur, false
	}
	if versionChanged(cur.ArboveilVersion, arboveilVer) || versionChanged(cur.GitVersion, gitVer) {
		delete(h.Breakers, key)
		h.LastResetAt = time.Now().UTC().Format(time.RFC3339)
		h.LastResetWhy = "version change detected"
		_ = SaveHealth(homeDir, h)
		return false, BreakerState{Repo: repoKey, Harness: harness}, true
	}
	return true, cur, false
}

func versionChanged(stamped, current string) bool {
	if stamped == "" || current == "" {
		return false
	}
	return stamped != current
}

// RecordSuccess resets consecutive failure count (and closes any open breaker) for (repoRoot, harness).
func RecordSuccess(homeDir, repoRoot, harness string) {
	if homeDir == "" {
		return
	}
	h := LoadHealth(homeDir)
	key := breakerKey(RepoKey(repoRoot), harness)
	if _, ok := h.Breakers[key]; !ok {
		return
	}
	delete(h.Breakers, key)
	_ = SaveHealth(homeDir, h)
}

// ResetBreaker closes a single (repoRoot, harness) breaker entry with a reason.
func ResetBreaker(homeDir, repoRoot, harness, why string) bool {
	if homeDir == "" {
		return false
	}
	h := LoadHealth(homeDir)
	key := breakerKey(RepoKey(repoRoot), harness)
	if _, ok := h.Breakers[key]; !ok {
		return false
	}
	delete(h.Breakers, key)
	h.LastResetAt = time.Now().UTC().Format(time.RFC3339)
	h.LastResetWhy = why
	_ = SaveHealth(homeDir, h)
	return true
}

// ResetRepoBreakers clears open breakers for a single repo (used by passing doctor and project bypass off).
func ResetRepoBreakers(homeDir, repoRoot, why string) int {
	if homeDir == "" {
		return 0
	}
	h := LoadHealth(homeDir)
	repoKey := RepoKey(repoRoot)
	prefix := repoKey + "::"
	removed := 0
	for k := range h.Breakers {
		if strings.HasPrefix(k, prefix) {
			delete(h.Breakers, k)
			removed++
		}
	}
	if removed > 0 {
		h.LastResetAt = time.Now().UTC().Format(time.RFC3339)
		h.LastResetWhy = why
		_ = SaveHealth(homeDir, h)
	}
	return removed
}

// ResetAllBreakers clears all open breakers (used by global bypass off).
func ResetAllBreakers(homeDir, why string) int {
	if homeDir == "" {
		return 0
	}
	h := LoadHealth(homeDir)
	removed := len(h.Breakers)
	if removed > 0 {
		h.Breakers = map[string]BreakerState{}
		h.LastResetAt = time.Now().UTC().Format(time.RFC3339)
		h.LastResetWhy = why
		_ = SaveHealth(homeDir, h)
	}
	return removed
}

func writeJSONAtomic(path string, v any) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	b = append(b, '\n')
	tmp, err := os.CreateTemp(filepath.Dir(path), ".tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(b); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	return nil
}
