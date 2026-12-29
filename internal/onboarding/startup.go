package onboarding

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/niks0501/arboveil/internal/aperr"
	"github.com/niks0501/arboveil/internal/config"
	"github.com/niks0501/arboveil/internal/gitwt"
)

type Startup struct {
	Host     string `json:"host"`
	Scope    string `json:"scope"`
	Path     string `json:"path"`
	State    string `json:"state"`
	Approved bool   `json:"local_approval"`
	Trust    string `json:"host_requirement"`
}

func hosts() []Startup {
	return []Startup{
		{Host: "codex", Scope: "main", Path: ".codex/hooks.json", Trust: "Trust the project and review the exact hook in /hooks; Codex reads the main checkout's .codex/hooks.json for linked worktrees, and inline TOML or policy may override it."},
		{Host: "gemini", Scope: "worktree", Path: ".gemini/settings.json", Trust: "Trust the folder and review project hooks in Gemini CLI; hooks may be disabled."},
		{Host: "antigravity", Scope: "worktree", Path: ".agents/hooks.json", Trust: "Trust the workspace and enable hooks in App, CLI or IDE; only one workspace is supported."},
		{Host: "claude", Scope: "worktree", Path: settings, Trust: "Review project settings before running Claude Code, including noninteractive -p which can skip workspace trust."},
	}
}

// DecodeObject rejects duplicate keys and trailing input before interpreting paths or rewriting settings.
func DecodeObject(data []byte) (map[string]any, bool) {
	var obj map[string]any
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	ok := utf8.Valid(data) && json.Valid(data) && uniqueKeys(json.NewDecoder(bytes.NewReader(data))) && dec.Decode(&obj) == nil && obj != nil
	return obj, ok
}

const startupKey = "arboveil-startup"

func (h Startup) handler() map[string]any {
	return map[string]any{"type": "command", "command": "arboveil hook session-start " + h.Host}
}
func (h Startup) group() map[string]any {
	matcher := "^startup$"
	if h.Host == "gemini" {
		matcher = "startup"
	}
	return map[string]any{"matcher": matcher, "hooks": []any{h.handler()}}
}

func validHandler(item any, defaultCommand bool) bool {
	m, ok := item.(map[string]any)
	if !ok {
		return false
	}
	kind, _ := m["type"].(string)
	if kind == "command" || defaultCommand && kind == "" {
		cmd, _ := m["command"].(string)
		return strings.TrimSpace(cmd) != ""
	}
	return kind != "" && !defaultCommand
}

func startupCommand(v any) bool {
	m, _ := v.(map[string]any)
	s, _ := m["command"].(string)
	if args, ok := m["args"].([]any); ok {
		for _, arg := range args {
			if a, ok := arg.(string); ok {
				s += " " + a
			}
		}
	}
	s = strings.Join(strings.Fields(strings.ToLower(s)), " ")
	return strings.Contains(s, "arboveil") && (strings.Contains(s, "session-start") || strings.Contains(s, "hydrate"))
}

// Only exact generated handlers belong to us. A user may have added other
// handlers to the same group; removing the whole group would lose those.
func (h Startup) edit(before []byte, action string) ([]byte, string) {
	cfg := map[string]any{}
	if before != nil {
		var ok bool
		cfg, ok = DecodeObject(before)
		if !ok {
			return before, "invalid"
		}
	}
	count, legacy := 0, 0
	disabled := false
	if h.Host == "antigravity" {
		for name, v := range cfg {
			def, ok := v.(map[string]any)
			if !ok {
				if name == "$schema" {
					continue
				}
				return before, "invalid"
			}
			if name == "hooks" {
				if _, portable := def["SessionStart"]; portable {
					return before, "conflict"
				}
			}
			if _, exists := def["SessionStart"]; !exists {
				if name == startupKey && action != "remove" {
					return before, "conflict"
				}
				continue
			}
			handlers, ok := def["SessionStart"].([]any)
			if !ok {
				return before, "invalid"
			}
			var keep []any
			for _, item := range handlers {
				if !validHandler(item, true) {
					return before, "invalid"
				}
				if name == startupKey && reflect.DeepEqual(item, h.handler()) {
					count++
					continue
				}
				if startupCommand(item) {
					return before, "conflict"
				}
				keep = append(keep, item)
			}
			if name == startupKey {
				if count == 0 {
					if action == "remove" {
						continue
					}
					return before, "conflict"
				}
				if enabled, set := def["enabled"]; set {
					if _, ok := enabled.(bool); !ok {
						return before, "invalid"
					}
					disabled = enabled == false
				}
				if action == "install" {
					keep = append(keep, h.handler())
				}
				if len(keep) == 0 {
					delete(def, "SessionStart")
					if len(def) == 0 || len(def) == 1 && def["enabled"] != nil {
						delete(cfg, name)
					}
				} else {
					def["SessionStart"] = keep
				}
			}
		}
		if count == 0 && action == "install" {
			cfg[startupKey] = map[string]any{"SessionStart": []any{h.handler()}}
		}
	} else {
		hooks, ok := cfg["hooks"].(map[string]any)
		if _, exists := cfg["hooks"]; exists && !ok {
			return before, "invalid"
		}
		if hooks == nil {
			hooks = map[string]any{}
			cfg["hooks"] = hooks
		}
		groups, ok := hooks["SessionStart"].([]any)
		if _, exists := hooks["SessionStart"]; exists && !ok {
			return before, "invalid"
		}
		var kept []any
		for _, item := range groups {
			group, ok := item.(map[string]any)
			if !ok {
				return before, "invalid"
			}
			if h.Host == "claude" && (reflect.DeepEqual(group, entry(events["SessionStart"])) || reflect.DeepEqual(group, entry("arboveil hydrate --json >&2"))) {
				legacy++
				if action != "install" {
					kept = append(kept, group)
				}
				continue
			}
			if matcher, set := group["matcher"]; set {
				if _, ok := matcher.(string); !ok {
					return before, "invalid"
				}
			}
			handlers, ok := group["hooks"].([]any)
			if !ok || len(handlers) == 0 {
				return before, "invalid"
			}
			var keep []any
			for _, handler := range handlers {
				if !validHandler(handler, false) {
					return before, "invalid"
				}
				if reflect.DeepEqual(handler, h.handler()) && group["matcher"] == h.group()["matcher"] && len(group) == 2 {
					count++
					continue
				}
				if startupCommand(handler) {
					return before, "conflict"
				}
				keep = append(keep, handler)
			}
			if len(keep) > 0 {
				group["hooks"] = keep
				kept = append(kept, group)
			}
		}
		if action == "install" {
			kept = append(kept, h.group())
		}
		if len(kept) == 0 {
			delete(hooks, "SessionStart")
		} else {
			hooks["SessionStart"] = kept
		}
		disabled = h.Host == "claude" && cfg["disableAllHooks"] == true
		if h.Host == "gemini" {
			options, _ := cfg["hooksConfig"].(map[string]any)
			disabled = options["enabled"] == false
			commands, _ := options["disabled"].([]any)
			for _, command := range commands {
				if command == h.handler()["command"] {
					disabled = true
				}
			}
		}
	}
	state := "missing"
	switch {
	case count+legacy > 1:
		state = "duplicate"
	case legacy == 1:
		state = "legacy"
	case count == 1:
		state = "configured"
	}
	if disabled && count == 1 && legacy == 0 {
		state = "disabled"
	}
	if action == "status" || action == "remove" && count == 0 || action == "install" && count == 1 && legacy == 0 {
		return before, state
	}
	b, _ := json.MarshalIndent(cfg, "", "  ")
	return append(b, '\n'), state
}

// Fingerprint the same parsed configuration sent to the daemon. Reloading
// the file after approval would allow a different set of project commands.
func approval(wt *gitwt.Info, host string, cfg *config.Config, path string) (string, []byte) {
	name := fmt.Sprintf("startup/%x-%s", sha256.Sum256([]byte(gitwt.NormalizePath(wt.WorktreePath))), host)
	if cfg == nil {
		return name, nil
	}
	b, err := json.Marshal(cfg)
	if err != nil {
		return name, nil
	}
	return name, []byte(fmt.Sprintf("%x\n", sha256.Sum256([]byte(wt.GitCommonDir+"\x00"+path+"\x00"+string(b)))))
}

func sameCheckoutRoot(wt *gitwt.Info) bool {
	return wt.MainRepoPath == "" || gitwt.PathEqual(wt.WorktreePath, wt.MainRepoPath)
}

// NormalizePath cannot resolve aliases below a missing leaf. Resolve the
// existing ancestor before deciding whether a new home is outside the repo.
func startupHome(home string) string {
	home = gitwt.NormalizePath(home)
	parent := home
	for {
		if _, err := os.Stat(parent); !os.IsNotExist(err) || parent == filepath.Dir(parent) {
			break
		}
		parent = filepath.Dir(parent)
	}
	if parent == home {
		return home
	}
	return filepath.Join(gitwt.NormalizePath(parent), strings.TrimPrefix(home, parent))
}

func privateHome(wt *gitwt.Info, home string) bool {
	for _, repo := range []string{wt.WorktreePath, wt.MainRepoPath} {
		rel, err := filepath.Rel(repo, home)
		if err == nil && filepath.IsLocal(rel) {
			return false
		}
	}
	return true
}

// MissingLinkedCodexDir reports whether a linked worktree lacks a .codex directory.
// Codex 0.177.3 skips the main checkout's .codex/hooks.json for a linked worktree
// unless the linked worktree itself has a .codex directory.
func MissingLinkedCodexDir(wt *gitwt.Info) bool {
	if wt == nil || sameCheckoutRoot(wt) {
		return false
	}
	root, err := openScope(wt.WorktreePath)
	if err != nil {
		return false
	}
	defer root.Close()
	info, err := root.Lstat(".codex")
	return err != nil || !info.IsDir()
}

// IgnoredLinkedCodexHook reports whether a linked worktree has its own .codex/hooks.json
// with Arboveil startup settings or invalid hook JSON that Codex ignores.
func IgnoredLinkedCodexHook(wt *gitwt.Info) bool {
	if wt == nil || sameCheckoutRoot(wt) {
		return false
	}
	root, err := openScope(wt.WorktreePath)
	if err != nil {
		return false
	}
	defer root.Close()
	c, err := readChange(root, ".codex/hooks.json")
	if err != nil || c.before == nil {
		return false
	}
	_, state := (Startup{Host: "codex", Path: ".codex/hooks.json"}).edit(c.before, "status")
	return state != "missing"
}

// Keep the shared main-checkout Codex hook while another registered checkout holds
// a valid Codex approval so removing one worktree does not break siblings.
func otherCodexApprovals(wt *gitwt.Info, user *os.Root) bool {
	if user == nil || wt.MainRepoPath == "" {
		return false
	}
	entries, err := gitwt.ListWorktrees(wt.MainRepoPath)
	if err != nil {
		return false
	}
	for _, e := range entries {
		if e.Prunable || e.Bare || gitwt.PathEqual(e.Path, wt.WorktreePath) {
			continue
		}
		cfg, path, err := config.Load(e.Path, wt.MainRepoPath, "")
		if err != nil {
			continue
		}
		other := &gitwt.Info{WorktreePath: e.Path, MainRepoPath: wt.MainRepoPath, GitCommonDir: wt.GitCommonDir}
		name, want := approval(other, "codex", cfg, path)
		if a, err := readChange(user, name); err == nil && want != nil && bytes.Equal(a.before, want) {
			return true
		}
	}
	return false
}

func StartupStatus(wt *gitwt.Info, home string) []Startup {
	cfg, path, _ := config.Load(wt.WorktreePath, wt.MainRepoPath, "")
	return startupStatus(wt, home, cfg, path)
}

func ApprovedStartup(wt *gitwt.Info, home, host string) (*config.Config, string) {
	cfg, path, err := config.Load(wt.WorktreePath, wt.MainRepoPath, "")
	if err != nil {
		return nil, ""
	}
	for _, h := range startupStatus(wt, home, cfg, path) {
		if h.Host == host && h.Approved {
			return cfg, path
		}
	}
	return nil, ""
}

func startupStatus(wt *gitwt.Info, home string, cfg *config.Config, path string) []Startup {
	list := hosts()
	wtRoot, wtErr := openScope(wt.WorktreePath)
	if wtRoot != nil {
		defer wtRoot.Close()
	}
	mainRoot, mainErr := wtRoot, wtErr
	if !sameCheckoutRoot(wt) {
		mainRoot, mainErr = openScope(wt.MainRepoPath)
		if mainRoot != nil {
			defer mainRoot.Close()
		}
	}
	home = gitwt.NormalizePath(home)
	user, _ := openScope(home)
	if user != nil {
		defer user.Close()
	}
	for i, h := range list {
		root, err := wtRoot, wtErr
		if h.Scope == "main" {
			root, err = mainRoot, mainErr
		}
		if err != nil {
			list[i].State = "unsafe"
			continue
		}
		c, e := readChange(root, h.Path)
		if e != nil {
			list[i].State = "unsafe"
			continue
		}
		_, list[i].State = h.edit(c.before, "status")
		if user != nil && list[i].State == "configured" && privateHome(wt, home) {
			name, want := approval(wt, h.Host, cfg, path)
			a, e := readChange(user, name)
			list[i].Approved = e == nil && want != nil && bytes.Equal(a.before, want)
		}
	}
	return list
}

func ManageStartup(wt *gitwt.Info, home, action, selection string) (*IntegrateResult, error) {
	invalid := aperr.New("INVALID_FLAG", "expected --startup or --remove-startup and explicit host names", "arboveil help")
	if action != "install" && action != "remove" {
		return nil, invalid
	}
	home = startupHome(home)
	if !privateHome(wt, home) {
		return nil, aperr.New("INTEGRATION_CONFLICT", "startup approval requires a private runtime home outside the checkout", "set ARBOVEIL_HOME outside the project")
	}
	selected := map[string]bool{}
	for _, name := range strings.Split(selection, ",") {
		selected[strings.TrimSpace(name)] = true
	}
	user, err := openScope(home)
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	if user != nil {
		defer user.Close()
	}
	type plannedFile struct {
		root     *os.Root
		change   change
		reported string
	}
	var wtRoot, mainRoot *os.Root
	defer func() {
		if mainRoot != nil && mainRoot != wtRoot {
			mainRoot.Close()
		}
		if wtRoot != nil {
			wtRoot.Close()
		}
	}()
	scopeFor := func(h Startup) (*os.Root, error) {
		if h.Scope == "main" && !sameCheckoutRoot(wt) {
			if mainRoot == nil {
				r, err := openScope(wt.MainRepoPath)
				if err != nil {
					return nil, err
				}
				mainRoot = r
			}
			return mainRoot, nil
		}
		if wtRoot == nil {
			r, err := openScope(wt.WorktreePath)
			if err != nil {
				return nil, err
			}
			wtRoot = r
		}
		return wtRoot, nil
	}
	res := &IntegrateResult{}
	var files []plannedFile
	var receipts []change
	cfg, path, _ := config.Load(wt.WorktreePath, wt.MainRepoPath, "")
	for _, h := range hosts() {
		if !selected[h.Host] {
			continue
		}
		delete(selected, h.Host)
		root, err := scopeFor(h)
		if err != nil {
			return nil, err
		}
		c, e := readChange(root, h.Path)
		if e != nil {
			return nil, e
		}
		editAction := action
		if action == "remove" && h.Scope == "main" && otherCodexApprovals(wt, user) {
			editAction = "status"
		}
		var state string
		c.after, state = h.edit(c.before, editAction)
		if state == "invalid" || state == "conflict" {
			return nil, aperr.New("INTEGRATION_CONFLICT", state+": "+h.Path, "review existing startup settings")
		}
		reported := c.name
		if h.Scope == "main" && !sameCheckoutRoot(wt) {
			reported = filepath.Join(wt.MainRepoPath, filepath.FromSlash(c.name))
		}
		files = append(files, plannedFile{root: root, change: c, reported: reported})
		res.Harnesses = append(res.Harnesses, h.Host)
		name, want := approval(wt, h.Host, cfg, path)
		a := change{name: name, mode: 0600}
		if user != nil {
			a, e = readChange(user, name)
			if e != nil {
				return nil, e
			}
		}
		if action == "install" {
			a.after = want
		}
		if !bytes.Equal(a.before, a.after) {
			receipts = append(receipts, a)
		}
	}
	if len(selected) > 0 {
		return nil, invalid
	}
	// Codex loads the main hook only when the linked checkout has a real
	// .codex directory. Establish that before writing any hook or approval.
	if action == "install" && slices.Contains(res.Harnesses, "codex") && !sameCheckoutRoot(wt) {
		r, err := scopeFor(Startup{Scope: "worktree"})
		if err != nil {
			return nil, err
		}
		info, err := r.Lstat(".codex")
		if os.IsNotExist(err) {
			if err := r.Mkdir(".codex", 0755); err != nil {
				return nil, err
			}
		} else if err != nil {
			return nil, err
		} else if !info.IsDir() {
			return nil, aperr.New("INTEGRATION_CONFLICT", "unsafe linked checkout .codex directory", "review the linked checkout .codex path")
		}
	}
	if user == nil && len(receipts) > 0 {
		if err = os.MkdirAll(filepath.Clean(home), 0700); err != nil {
			return nil, err
		}
		user, err = openScope(home)
		if err != nil {
			return nil, err
		}
		defer user.Close()
	}
	for _, f := range files {
		if err = f.change.apply(f.root); err != nil {
			return nil, err
		}
		if !bytes.Equal(f.change.before, f.change.after) {
			res.FilesWritten = append(res.FilesWritten, f.reported)
		}
	}
	for _, a := range receipts {
		if err = a.apply(user); err != nil {
			return nil, err
		}
	}
	return res, nil
}
