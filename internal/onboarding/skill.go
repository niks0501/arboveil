package onboarding

import (
	"bytes"
	"crypto/sha256"
	_ "embed"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/niks0501/arboveil/internal/aperr"
)

//go:embed SKILL.md
var guide string

// Keep checkout line endings out of ownership hashes and release artifacts.
var content = []byte(strings.ReplaceAll(guide, "\r\n", "\n"))

const (
	guideVersion = "4"
	sharedSkill  = ".agents/skills/arboveil/SKILL.md"
	claudeSkill  = ".claude/skills/arboveil/SKILL.md"
	nativeSkill  = ".gemini/config/skills/arboveil/SKILL.md"
	// The original project generator wrote this exact unversioned document.
	legacyHash = "fa9672cb7371427bc62350cbc46338cd95a1f43168b4d4fc72d813937e7588a6"
	// Shipped v1 guide (fail-closed wording), upgradable by skill update.
	v1Hash = "0c714c4b2ab0bb1b02cdb3ca8c8d09c914e06310a3029ef5385d93d821c40182"
	v2Hash = "84d591297da8b8ef9205fdd6b45a6eccb0b4e7e6e4aa9975110e097c536f5c41"
	v3Hash = "9cf43203d3f9c8542bf7954ba375516d728b313be323f17903188ad09f5afa03"
)

func digest(data []byte) string { return fmt.Sprintf("%x", sha256.Sum256(data)) }

// Never trust a marker or hash supplied by a destination file. Only shipped
// bytes (or a known previous digest) qualify for replacement or removal.
func classify(data []byte) (state, version string) {
	switch {
	case data == nil:
		return "missing", ""
	case bytes.Equal(data, content):
		return "current", guideVersion
	case digest(data) == v3Hash:
		return "stale", "3"
	case digest(data) == v2Hash:
		return "stale", "2"
	case digest(data) == v1Hash:
		return "stale", "1"
	case digest(data) == legacyHash:
		return "stale", "legacy"
	case bytes.Contains(data, []byte("<!-- managed by arboveil skill ")):
		return "edited", ""
	default:
		return "foreign", ""
	}
}

type Copy struct {
	Path    string   `json:"path"`
	Visible []string `json:"visible_to"`
	State   string   `json:"state"`
	Version string   `json:"version,omitempty"`
	Hash    string   `json:"sha256,omitempty"`
	Action  string   `json:"action"`
}
type SkillReport struct {
	OK        bool   `json:"ok"`
	Operation string `json:"operation"`
	DryRun    bool   `json:"dry_run"`
	Version   string `json:"bundled_version"`
	Hash      string `json:"bundled_sha256"`
	Copies    []Copy `json:"copies"`
	Shadow    bool   `json:"antigravity_native_shadows_shared"`
}

func ManageSkill(home, op, targets string, dry bool) (*SkillReport, error) {
	selected := map[string]bool{}
	for _, name := range strings.Split(targets, ",") {
		switch strings.TrimSpace(strings.ToLower(name)) {
		case "all":
			selected[sharedSkill] = true
			selected[claudeSkill] = true
			selected[nativeSkill] = true
		case "codex", "gemini", "gemini-cli", "cursor", "opencode":
			selected[sharedSkill] = true
		case "claude", "claude-code":
			selected[claudeSkill] = true
		case "antigravity":
			selected[nativeSkill] = true
		default:
			return nil, aperr.New("UNKNOWN_HARNESS", fmt.Sprintf("unsupported skill target %q", name), "use --targets codex,gemini,cursor,opencode,claude,antigravity")
		}
	}
	root, err := openScope(home)
	if err != nil {
		return nil, aperr.New("INVALID_HOME", err.Error(), "use --user-home with an existing absolute directory")
	}
	defer root.Close()
	report := &SkillReport{OK: true, Operation: op, DryRun: dry, Version: guideVersion, Hash: digest(content)}
	var changes []change
	present := map[string]bool{}
	for _, dest := range []struct {
		path  string
		hosts []string
	}{
		{sharedSkill, []string{"codex", "gemini-cli", "antigravity-app", "antigravity-cli", "cursor", "opencode"}},
		{claudeSkill, []string{"claude-code"}},
		{nativeSkill, []string{"antigravity-app", "antigravity-cli", "antigravity-ide"}},
	} {
		if !selected[dest.path] && dest.path == claudeSkill {
			continue
		}
		c, err := readChange(root, dest.path)
		state, version := classify(c.before)
		if err != nil {
			state = "unsafe"
		}
		present[dest.path] = c.before != nil
		if !selected[dest.path] {
			continue
		}
		item := Copy{Path: filepath.Join(home, c.name), Visible: dest.hosts, State: state, Version: version, Action: "none"}
		if c.before != nil {
			item.Hash = digest(c.before)
		}
		if op != "status" {
			switch {
			case state == "unsafe" || state == "edited" || state == "foreign" || state == "stale" && op == "install":
				return nil, aperr.New("SKILL_CONFLICT", state+" skill destination: "+item.Path, "review skill status --global; use update for a known stale copy")
			case op == "install" && state == "missing" || op == "update" && state == "stale":
				item.Action = op
				c.after = content
				changes = append(changes, c)
				present[c.name] = true
			case op == "uninstall" && state != "missing":
				item.Action = op
				changes = append(changes, c)
				present[c.name] = false
			}
		}
		report.Copies = append(report.Copies, item)
	}
	report.Shadow = present[sharedSkill] && present[nativeSkill]
	if !dry {
		for _, c := range changes {
			if err := c.apply(root); err != nil {
				return nil, aperr.New("SKILL_WRITE_FAILED", err.Error(), "check permissions and run arboveil skill status --global")
			}
		}
	}
	return report, nil
}
