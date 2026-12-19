package cli

import (
	"fmt"
	"strings"

	"github.com/niks0501/arboveil/internal/aperr"
	"github.com/niks0501/arboveil/internal/gitwt"
	"github.com/niks0501/arboveil/internal/health"
)

func (r *Runner) cmdBypass(args []string) error {
	if len(args) == 0 {
		return aperr.New("INVALID_FLAG", "expected bypass subcommand: on | off | status", "arboveil bypass status --json")
	}
	action := strings.ToLower(strings.TrimSpace(args[0]))
	var scopeFlag, reason string
	for i := 1; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--project":
			if scopeFlag != "" && scopeFlag != "project" {
				return aperr.New("INVALID_FLAG", "cannot specify both --project and --global", "arboveil bypass status --json")
			}
			scopeFlag = "project"
		case a == "--global":
			if scopeFlag != "" && scopeFlag != "global" {
				return aperr.New("INVALID_FLAG", "cannot specify both --project and --global", "arboveil bypass status --json")
			}
			scopeFlag = "global"
		case a == "--reason":
			if i+1 >= len(args) {
				return aperr.New("INVALID_FLAG", "--reason requires a value", "arboveil bypass on --reason \"...\"")
			}
			i++
			reason = r.Masker.Scrub(strings.TrimSpace(args[i]))
		case strings.HasPrefix(a, "--reason="):
			reason = r.Masker.Scrub(strings.TrimSpace(strings.TrimPrefix(a, "--reason=")))
		default:
			return aperr.New("INVALID_FLAG", fmt.Sprintf("unknown bypass flag %q", a), "arboveil bypass on|off|status [--project|--global] [--reason \"...\"] --json")
		}
	}

	var repoRoot string
	if wt, err := gitwt.Detect(r.Cwd); err == nil {
		repoRoot = wt.MainRepoPath
	}

	switch action {
	case "status":
		eff := health.CheckBypass(r.HomeDir, repoRoot)
		globalRec, _ := health.ReadBypass(health.GlobalBypassPath(r.HomeDir))
		var projRec *health.BypassRecord
		if repoRoot != "" {
			projRec, _ = health.ReadBypass(health.ProjectBypassPath(repoRoot))
		}
		h := health.LoadHealth(r.HomeDir)
		var openBreakers []health.BreakerState
		for _, st := range h.Breakers {
			if st.Open && (repoRoot == "" || st.Repo == health.RepoKey(repoRoot)) {
				openBreakers = append(openBreakers, st)
			}
		}
		if r.JSONOut {
			payload := map[string]any{
				"ok":           true,
				"action":       "status",
				"bypassed":     eff.Bypassed || len(openBreakers) > 0,
				"env_disabled": health.KillSwitchEnabled(),
				"global":       globalRec != nil && globalRec.Enabled,
				"project":      projRec != nil && projRec.Enabled,
				"breaker_mode": h.BreakerMode,
			}
			if eff.Bypassed {
				payload["scope"] = eff.Scope
				payload["reason"] = eff.Reason
			}
			if len(openBreakers) > 0 {
				payload["open_breakers"] = openBreakers
			}
			r.emitJSON(payload)
			return nil
		}
		fmt.Fprintf(r.Stdout, "bypassed=%t env_disabled=%t global=%t project=%t open_breakers=%d\n",
			eff.Bypassed || len(openBreakers) > 0,
			health.KillSwitchEnabled(),
			globalRec != nil && globalRec.Enabled,
			projRec != nil && projRec.Enabled,
			len(openBreakers))
		return nil

	case "on":
		scope := scopeFlag
		if scope == "" {
			if repoRoot != "" {
				scope = "project"
			} else {
				scope = "global"
			}
		}
		var path string
		if scope == "project" {
			if repoRoot == "" {
				return aperr.New("NOT_A_GIT_REPO", "--project requires running inside a git repository", "arboveil bypass on --global --json")
			}
			path = health.ProjectBypassPath(repoRoot)
			health.EnsureLocalIgnore(repoRoot)
		} else {
			path = health.GlobalBypassPath(r.HomeDir)
		}
		if reason == "" {
			reason = "manual bypass"
		}
		if err := health.WriteBypass(path, health.BypassRecord{
			Enabled: true,
			Scope:   scope,
			Source:  "manual",
			Reason:  reason,
		}); err != nil {
			return err
		}
		if r.JSONOut {
			r.emitJSON(map[string]any{
				"ok":       true,
				"action":   "on",
				"bypassed": true,
				"scope":    scope,
				"reason":   reason,
			})
			return nil
		}
		fmt.Fprintf(r.Stdout, "bypass enabled (%s): %s\n", scope, reason)
		return nil

	case "off":
		scope := scopeFlag
		if scope == "" {
			if repoRoot != "" {
				scope = "project"
			} else {
				scope = "global"
			}
		}
		var path string
		resetCount := 0
		if scope == "project" {
			if repoRoot == "" {
				return aperr.New("NOT_A_GIT_REPO", "--project requires running inside a git repository", "arboveil bypass off --global --json")
			}
			path = health.ProjectBypassPath(repoRoot)
			resetCount = health.ResetRepoBreakers(r.HomeDir, repoRoot, "manual bypass off")
		} else {
			path = health.GlobalBypassPath(r.HomeDir)
			resetCount = health.ResetAllBreakers(r.HomeDir, "global bypass off")
		}
		if err := health.ClearBypass(path); err != nil {
			return err
		}
		if r.JSONOut {
			r.emitJSON(map[string]any{
				"ok":               true,
				"action":           "off",
				"bypassed":         false,
				"scope":            scope,
				"breakers_cleared": resetCount,
			})
			return nil
		}
		fmt.Fprintf(r.Stdout, "bypass disabled (%s), cleared %d breaker(s)\n", scope, resetCount)
		return nil

	default:
		return aperr.New("INVALID_FLAG", fmt.Sprintf("unknown bypass subcommand %q", action), "arboveil bypass on|off|status [--project|--global] [--reason \"...\"] --json")
	}
}
