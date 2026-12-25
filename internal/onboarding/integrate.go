package onboarding

import (
	"bytes"
	"encoding/json"
	"fmt"
	"path/filepath"
	"reflect"
	"strings"

	"github.com/niks0501/arboveil/internal/aperr"
	"github.com/niks0501/arboveil/internal/gitwt"
)

const (
	settings   = ".claude/settings.json"
	extension  = ".pi/extensions/arboveil.ts"
	oldGitBody = `if command -v arboveil >/dev/null 2>&1; then
  arboveil hook post-checkout "$@"
fi`
	gitBody = `if [ "${ARBOVEIL_DISABLE:-0}" != "1" ] && command -v arboveil >/dev/null 2>&1; then
  arboveil hook post-checkout "$@" || echo "arboveil: post-checkout hook failed open; continuing git checkout" >&2
fi`
)

func gitPath(repo string) (string, error) {
	// Compare the same physical checkout spelling as GitCommonDir, including
	// when a temporary directory has a symlinked ancestor or short name.
	repo = gitwt.NormalizePath(repo)
	path, err := filepath.Rel(repo, filepath.Join(resolveGitHooksDir(repo), "post-checkout"))
	if err != nil || !filepath.IsLocal(path) {
		return "", fmt.Errorf("Git hook destination outside checkout")
	}
	return filepath.ToSlash(path), nil
}

func Integrate(repo string, harnesses []string) (*IntegrateResult, error) {
	if len(harnesses) == 0 {
		harnesses = []string{"universal"}
	}
	res := &IntegrateResult{}
	seen := map[string]bool{}
	var paths []string
	for _, raw := range harnesses {
		names := []string{strings.ToLower(strings.TrimSpace(raw))}
		if names[0] == "all" {
			names = []string{"universal", "claude", "pi", "git"}
		}
		for _, name := range names {
			switch name {
			case "agents", "infinitary", "codex", "gemini", "gemini-cli", "antigravity", "cursor", "opencode":
				name = "universal"
			case "claude-code":
				name = "claude-skill"
			}
			if seen[name] {
				continue
			}
			seen[name] = true
			res.Harnesses = append(res.Harnesses, name)
			switch name {
			case "universal":
				paths = append(paths, sharedSkill, "AGENTS.md")
			case "claude-skill":
				paths = append(paths, claudeSkill)
			case "claude":
				paths = append(paths, claudeSkill, settings)
			case "pi":
				paths = append(paths, extension)
			case "git":
				p, err := gitPath(repo)
				if err != nil {
					return nil, err
				}
				paths = append(paths, p)
			default:
				return nil, aperr.New("UNKNOWN_HARNESS", fmt.Sprintf("unsupported harness %q", name), "arboveil help")
			}
		}
	}
	root, err := openScope(repo)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	var changes []change
	planned := map[string]bool{}
	for _, path := range paths {
		if planned[path] {
			continue
		}
		planned[path] = true
		c, err := readChange(root, path)
		if err != nil {
			return nil, aperr.New("INTEGRATION_CONFLICT", err.Error(), "check integration paths")
		}
		switch path {
		case sharedSkill, claudeSkill:
			state, _ := projectState(c.before)
			if state == "edited" || state == "foreign" {
				return nil, aperr.New("SKILL_CONFLICT", state+" skill: "+path, "review the existing guide before integrating")
			}
			c.after = content
			if state == "current" {
				c.after = c.before
			}
		case "AGENTS.md":
			c.after, err = markedUpgrade(c.before, agentsStartMarker, agentsEndMarker, agentsWorkingAgreement, oldAgentsAgreement)
		case settings:
			c.after, err = mergeClaude(c.before)
		case extension:
			if c.before != nil && strings.ReplaceAll(string(c.before), "\r\n", "\n") != piExtensionContent {
				return nil, aperr.New("INTEGRATION_CONFLICT", "custom Pi extension", "review "+path)
			}
			c.after = c.before
			if c.before == nil {
				c.after = []byte(piExtensionContent)
			}
		default:
			base := c.before
			if base == nil {
				base = []byte("#!/bin/sh\n")
			}
			c.after, err = markedUpgrade(base, gitStartMarker, gitEndMarker, gitBody, oldGitBody)
			c.mode |= 0111
		}
		if err != nil {
			return nil, err
		}
		changes = append(changes, c)
	}
	for _, c := range changes {
		if err := c.apply(root); err != nil {
			return nil, err
		}
		res.FilesWritten = append(res.FilesWritten, c.name)
	}
	return res, nil
}

func markedUpgrade(before []byte, start, end, body string, staleBodies ...string) ([]byte, error) {
	block := start + "\n" + strings.TrimSpace(body) + "\n" + end
	text := string(before)
	normalized := strings.ReplaceAll(text, "\r\n", "\n")
	if strings.Contains(text, start) || strings.Contains(text, end) {
		if strings.Count(text, start) != 1 || strings.Count(text, end) != 1 {
			return nil, aperr.New("INTEGRATION_CONFLICT", "modified or incomplete block: "+start, "review existing instructions before integrating")
		}
		if strings.Contains(normalized, block) {
			return before, nil
		}
		for _, old := range staleBodies {
			oldBlock := start + "\n" + strings.TrimSpace(old) + "\n" + end
			if strings.Contains(normalized, oldBlock) {
				return []byte(strings.Replace(normalized, oldBlock, block, 1)), nil
			}
		}
		return nil, aperr.New("INTEGRATION_CONFLICT", "modified or incomplete block: "+start, "review existing instructions before integrating")
	}
	return marked(before, start, end, body)
}

func marked(before []byte, start, end, body string) ([]byte, error) {
	block := start + "\n" + strings.TrimSpace(body) + "\n" + end
	text := string(before)
	normalized := strings.ReplaceAll(text, "\r\n", "\n")
	if strings.Contains(text, start) || strings.Contains(text, end) {
		if strings.Count(text, start) != 1 || strings.Count(text, end) != 1 || !strings.Contains(normalized, block) {
			return nil, aperr.New("INTEGRATION_CONFLICT", "modified or incomplete block: "+start, "review existing instructions before integrating")
		}
		return before, nil
	}
	if text != "" {
		if !strings.HasSuffix(text, "\n") {
			text += "\n"
		}
		text += "\n"
	}
	return []byte(text + block + "\n"), nil
}

var events = map[string]string{"SessionStart": "arboveil hook session-start", "WorktreeRemove": "arboveil hook worktree-remove"}

func entry(command string) map[string]any {
	return map[string]any{"matcher": "", "hooks": []any{map[string]any{"type": "command", "command": command}}}
}

// Decoding into a map silently drops earlier duplicate keys. Do not rewrite
// ambiguous settings, including duplicates nested in unrelated permissions.
func uniqueKeys(dec *json.Decoder) bool {
	token, err := dec.Token()
	if err != nil {
		return false
	}
	if token != json.Delim('{') && token != json.Delim('[') {
		return true
	}
	seen := map[string]bool{}
	for dec.More() {
		if token == json.Delim('{') {
			key, err := dec.Token()
			name, ok := key.(string)
			if err != nil || !ok || seen[name] {
				return false
			}
			seen[name] = true
		}
		if !uniqueKeys(dec) {
			return false
		}
	}
	_, err = dec.Token()
	return err == nil
}

func mergeClaude(before []byte) ([]byte, error) {
	invalid := aperr.New("CLAUDE_SETTINGS_INVALID", "invalid Claude settings or hooks shape", "review .claude/settings.json")
	_, startupState := (Startup{Host: "claude"}).edit(before, "status")
	if startupState == "conflict" || startupState == "invalid" {
		return nil, invalid
	}
	cfg := map[string]any{}
	if before != nil {
		dec := json.NewDecoder(bytes.NewReader(before))
		dec.UseNumber()
		if !json.Valid(before) || !uniqueKeys(json.NewDecoder(bytes.NewReader(before))) || dec.Decode(&cfg) != nil || cfg == nil {
			return nil, invalid
		}
	}
	if _, exists := cfg["hooks"]; !exists {
		cfg["hooks"] = map[string]any{}
	}
	hooks, ok := cfg["hooks"].(map[string]any)
	if !ok {
		return nil, invalid
	}
	for event, cmd := range events {
		if event == "SessionStart" && (startupState == "configured" || startupState == "disabled") {
			continue
		}
		raw, exists := hooks[event]
		list, ok := raw.([]any)
		if exists && !ok {
			return nil, invalid
		}
		var keep []any
		for _, item := range list {
			if event == "SessionStart" && startupState == "duplicate" {
				group, _ := item.(map[string]any)
				handlers, _ := group["hooks"].([]any)
				for _, handler := range handlers {
					if reflect.DeepEqual(handler, (Startup{Host: "claude"}).handler()) {
						return nil, invalid
					}
				}
			}
			if reflect.DeepEqual(item, entry(cmd)) || event == "SessionStart" && reflect.DeepEqual(item, entry("arboveil hydrate --json >&2")) {
				continue
			}
			keep = append(keep, item)
		}
		hooks[event] = append(keep, entry(cmd))
	}
	b, err := json.MarshalIndent(cfg, "", "  ")
	return append(b, '\n'), err
}

// A Git checkout can convert the project's files to CRLF. Global files
// are not checked out, so their equality check stays byte-for-byte.
func projectState(data []byte) (string, string) {
	if data == nil {
		return "missing", ""
	}
	return classify(bytes.ReplaceAll(data, []byte("\r\n"), []byte("\n")))
}

func detectIntegrations(repo string) ([]string, map[string]string) {
	found := []string{}
	states := map[string]string{}
	root, err := openScope(repo)
	if err != nil {
		return found, states
	}
	defer root.Close()
	for _, item := range []struct{ path, label string }{{sharedSkill, "arboveil-skill"}, {claudeSkill, "claude-skill"}} {
		c, err := readChange(root, item.path)
		state, _ := projectState(c.before)
		if err != nil {
			state = "unsafe"
		}
		states[item.path] = state
		if state == "current" {
			found = append(found, item.label)
		}
	}
	read := func(path string) []byte { c, _ := readChange(root, path); return c.before }
	if b := read("AGENTS.md"); bytes.Contains(b, []byte(agentsStartMarker)) {
		if _, err := markedUpgrade(b, agentsStartMarker, agentsEndMarker, agentsWorkingAgreement, oldAgentsAgreement); err == nil {
			found = append(found, "agents-md")
		}
	}
	var cfg struct {
		Hooks map[string][]any `json:"hooks"`
	}
	if json.Unmarshal(read(settings), &cfg) == nil {
		count := 0
		for event, cmd := range events {
			for _, item := range cfg.Hooks[event] {
				if reflect.DeepEqual(item, entry(cmd)) {
					count++
					break
				}
			}
		}
		if count == len(events) {
			found = append(found, "claude-code")
		}
	}
	if strings.ReplaceAll(string(read(extension)), "\r\n", "\n") == piExtensionContent {
		found = append(found, "pi")
	}
	if path, err := gitPath(repo); err == nil {
		if b := read(path); bytes.Contains(b, []byte(gitStartMarker)) {
			if _, err := markedUpgrade(b, gitStartMarker, gitEndMarker, gitBody, oldGitBody); err == nil {
				found = append(found, "git")
			}
		}
	}
	return found, states
}
