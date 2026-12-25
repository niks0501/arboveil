package cli

import (
	"fmt"
	"maps"
	"net"
	"net/url"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/niks0501/arboveil/internal/config"
	"github.com/niks0501/arboveil/internal/onboarding"
)

func parallelChecks(cfg *config.Config, root string) []checkItem {
	if cfg == nil || root == "" {
		return append([]checkItem{{Name: "parallel_config", Status: "warn", Message: "Parallel settings unknown: resolve worktree and configuration errors first."}}, composeChecks(root)...)
	}
	checks := []checkItem{{Name: "parallel_config", Status: "ok", Message: "Checked literal settings only. Script behavior, dynamic values and isolation remain unknown."}}
	// Service keys are arbitrary TOML strings. Identify them by sorted position rather than printing untrusted text.
	for i, name := range slices.Sorted(maps.Keys(cfg.Services)) {
		svc := cfg.Services[name]
		warn := func(key, message string) {
			checks = append(checks, checkItem{Name: key, Status: "warn", Message: fmt.Sprintf("Service %d in name order: %s", i+1, message)})
		}
		if fixedCommandPort(svc.Cmd) {
			warn("parallel_command_port", "fixed port argument; use the assigned PORT.")
		}
		if literalPort(svc.Env["PORT"]) {
			warn("parallel_env_port", "fixed PORT override; keep the assigned value.")
		}
		if fixedLoopbackPort(svc.Ready) {
			warn("parallel_ready_port", "fixed loopback readiness port; probe the assigned PORT unless sharing intentionally.")
		}
		if outsideWorktree(root, svc.Cwd) {
			warn("parallel_cwd", "working directory outside this checkout; use a checkout-relative directory unless sharing intentionally.")
		}
	}
	return append(checks, composeChecks(root)...)
}

// composeChecks names Compose services and volumes by position too.
func composeChecks(root string) []checkItem {
	if root == "" {
		return nil
	}
	report, err := onboarding.LintCompose(root)
	if err != nil {
		return []checkItem{{Name: "parallel_compose", Status: "warn", Message: "The Compose file could not be read, so it was not checked."}}
	}
	if report == nil {
		return nil
	}
	var checks []checkItem
	for _, w := range report.Warnings {
		section := "service"
		if w.Rule == "volume_name" {
			section = "volume"
		}
		checks = append(checks, checkItem{Name: "parallel_compose_" + w.Rule, Status: "warn", Message: fmt.Sprintf("Compose %s %d in name order: %s", section, w.Index, w.Message)})
	}
	return checks
}

func literalPort(value string) bool {
	n, err := strconv.ParseUint(value, 10, 16)
	return err == nil && n != 0
}

// Inspect whole arguments only. A quoted script or a message containing flag text
// is one argument, not a second command to interpret.
func fixedCommandPort(cmd string) bool {
	if strings.Contains(cmd, `\"`) || strings.Contains(cmd, `\'`) {
		return false
	}
	var arg strings.Builder
	var quote rune
	var executable, pending, found, started bool
	for _, r := range cmd + " " {
		switch {
		case quote != 0:
			if r == quote {
				quote = 0
			} else {
				arg.WriteRune(r)
			}
		case r == '\'' || r == '"':
			quote = r
			started = true
		case r == ' ' || r == '\t':
			if !started {
				continue
			}
			started = false
			word := arg.String()
			arg.Reset()
			if !executable {
				executable = true
				continue
			}
			value, inline := strings.CutPrefix(word, "--port=")
			if (inline || pending) && literalPort(value) {
				found = true
			}
			pending = word == "--port"
		case strings.ContainsRune(";&|<>`#()\r\n", r):
			return false
		default:
			started = true
			arg.WriteRune(r)
		}
	}
	return quote == 0 && found
}

func fixedLoopbackPort(probe string) bool {
	scheme, addr, ok := strings.Cut(probe, "://")
	if !ok {
		return false
	}
	var host, port string
	switch scheme {
	case "tcp":
		var err error
		host, port, err = net.SplitHostPort(addr)
		if err != nil {
			return false
		}
	case "http", "https":
		u, err := url.Parse(probe)
		if err != nil {
			return false
		}
		host, port = u.Hostname(), u.Port()
	default:
		return false
	}
	return literalPort(port) && (strings.EqualFold(strings.TrimSuffix(host, "."), "localhost") || net.ParseIP(host).IsLoopback())
}

// Mirror supervisor directory selection lexically; never follow links or probe a share.
func outsideWorktree(root, dir string) bool {
	if dir == "" {
		return false
	}
	if !filepath.IsAbs(dir) {
		if filepath.VolumeName(dir) != "" {
			return false
		}
		dir = filepath.Join(root, filepath.FromSlash(dir))
	}
	if !strings.EqualFold(filepath.VolumeName(root), filepath.VolumeName(dir)) {
		return true
	}
	rel, err := filepath.Rel(root, dir)
	return err == nil && (rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}
