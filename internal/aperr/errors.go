package aperr

import (
	"errors"
	"fmt"
)

// Error is a self-healing structured error returned in JSON and text CLI outputs.
type Error struct {
	Code       string         `json:"code"`
	Reason     string         `json:"reason"`
	FixCommand string         `json:"fix_command,omitempty"`
	Details    map[string]any `json:"details,omitempty"`
	Err        error          `json:"-"`
}

func (e *Error) Error() string {
	if e.FixCommand != "" {
		return fmt.Sprintf("%s: %s (fix: %s)", e.Code, e.Reason, e.FixCommand)
	}
	return fmt.Sprintf("%s: %s", e.Code, e.Reason)
}

func (e *Error) Unwrap() error {
	return e.Err
}

// New constructs a structured self-healing error.
func New(code, reason, fixCommand string) *Error {
	return &Error{
		Code:       code,
		Reason:     reason,
		FixCommand: fixCommand,
	}
}

// Wrap constructs a structured self-healing error wrapping an underlying error.
func Wrap(err error, code, reason, fixCommand string) *Error {
	return &Error{
		Code:       code,
		Reason:     reason,
		FixCommand: fixCommand,
		Err:        err,
	}
}

// WithDetails attaches structured non-secret context to the error.
func (e *Error) WithDetails(details map[string]any) *Error {
	e.Details = details
	return e
}

// Classification describes whether an error can safely fall back to the harness default workflow.
type Classification struct {
	Category        string `json:"category"`
	FallbackSafe    bool   `json:"fallback_safe"`
	RecommendedMode string `json:"recommended_mode"`
	FallbackHint    string `json:"fallback_hint"`
}

// Classify returns the redacted fallback classification for an Arboveil error code.
// Data, credential, lease ownership, and unverified destructive cleanup errors stay strictly fallback_safe: false.
func Classify(code string) Classification {
	switch code {
	case "LIVE_KEY_BLOCKED":
		return Classification{
			Category:        "safety_guard",
			FallbackSafe:    false,
			RecommendedMode: "stop",
			FallbackHint:    "live production credential detected; replace with test keys or keep [guard] block_live_keys = true before running",
		}
	case "LEASE_CHANGED", "LEASE_REPLACE_FAILED":
		return Classification{
			Category:        "safety_guard",
			FallbackSafe:    false,
			RecommendedMode: "stop",
			FallbackHint:    "worktree lease changed or could not be safely replaced; stop and inspect active lease ownership before cleaning or replacing",
		}
	case "WORKTREE_DIRTY", "WORKTREE_UNPUSHED_COMMITS", "WORKTREE_REMOVE_FAILED", "WORKTREE_GIT_CHECK_FAILED", "DEP_UNLINK_FAILED", "DEP_UNSAFE_TARGET":
		return Classification{
			Category:        "safety_guard",
			FallbackSafe:    false,
			RecommendedMode: "stop",
			FallbackHint:    "unverified or unsafe removal refused; inspect local changes and managed junctions before removing",
		}
	case "HOOK_PAYLOAD_DRIFT":
		return Classification{
			Category:        "integration_drift",
			FallbackSafe:    true,
			RecommendedMode: "harness_default",
			FallbackHint:    "hook stdin JSON shape did not match expected contract; continue with harness default workflow and run arboveil doctor --json",
		}
	case "HOOK_PAYLOAD_INVALID", "HOOK_PANIC", "HOOK_TIMEOUT", "HOOK_STDIN_TIMEOUT":
		return Classification{
			Category:        "runtime_unavailable",
			FallbackSafe:    true,
			RecommendedMode: "harness_default",
			FallbackHint:    "hook failed or exceeded bounded timeout; continue with harness default workflow and check arboveil doctor --json",
		}
	case "GIT_CONTRACT_DRIFT", "GIT_REVPARSE_FAILED", "INVALID_GIT_POINTER", "GIT_WORKTREE_LIST_FAILED":
		return Classification{
			Category:        "integration_drift",
			FallbackSafe:    true,
			RecommendedMode: "harness_default",
			FallbackHint:    "git metadata differed from fast-path expectations; using git CLI fallback or harness default workflow",
		}
	case "DEP_TIER1_DRIFT", "DEP_INSTALL_FAILED", "DEP_POOL_POPULATE_FAILED", "DEP_JUNCTION_FAILED":
		return Classification{
			Category:        "integration_drift",
			FallbackSafe:    true,
			RecommendedMode: "harness_default",
			FallbackHint:    "dependency engine failed or package-manager flags drifted; run the project's native install command in the worktree",
		}
	case "STARTUP_FAILED", "DAEMON_START_TIMEOUT", "DAEMON_LOCK_TIMEOUT", "DAEMON_SPAWN_FAILED", "DAEMON_RPC_FAILED", "DAEMON_ERROR", "PROXY_BIND_FAILED", "SERVICE_NOT_READY", "SHARED_SERVICE_NOT_READY":
		return Classification{
			Category:        "runtime_unavailable",
			FallbackSafe:    true,
			RecommendedMode: "harness_default",
			FallbackHint:    "Arboveil runtime unavailable; continue with harness default workflow (ask before unisolated previews if DB/mail guards are configured)",
		}
	case "NOT_LINKED_WORKTREE", "EXPECT_ENV_MISMATCH":
		return Classification{
			Category:        "safety_guard",
			FallbackSafe:    false,
			RecommendedMode: "stop",
			FallbackHint:    "the command was aimed at a checkout the caller did not expect; do not rerun it without the guard",
		}
	case "NOT_HYDRATED":
		return Classification{
			Category:        "safety_guard",
			FallbackSafe:    false,
			RecommendedMode: "stop",
			FallbackHint:    "run arboveil hydrate first, or drop --no-hydrate; running the command without isolation could use the main checkout's data",
		}
	case "DB_NOT_OWNED", "SHADOW_DB_NOT_OWNED", "SHADOW_DB_UNVERIFIED", "DB_RESET_NEEDS_HYDRATE", "SQLITE_PATH_REDIRECTED":
		return Classification{
			Category:        "safety_guard",
			FallbackSafe:    false,
			RecommendedMode: "stop",
			FallbackHint:    "a database could not be shown to be this worktree's own; fix what the error names, since running without isolation could use or overwrite other data",
		}
	case "SERVICE_STOP_FAILED":
		return Classification{
			Category:        "safety_guard",
			FallbackSafe:    false,
			RecommendedMode: "stop",
			FallbackHint:    "a service could not be shown stopped; stop and inspect its processes before reusing the worktree's database or ports",
		}
	case "MIGRATION_STILL_RUNNING":
		return Classification{
			Category:        "safety_guard",
			FallbackSafe:    false,
			RecommendedMode: "stop",
			FallbackHint:    "a background migration may still use this worktree; do not remove or replace its files or database, and retry once it has ended",
		}
	case "DAEMON_OUTDATED":
		return Classification{
			Category:        "safety_guard",
			FallbackSafe:    false,
			RecommendedMode: "stop",
			FallbackHint:    "run arboveil daemon stop, then retry; running the command without isolation could use the main checkout's data",
		}
	case "EXEC_FAILED":
		return Classification{
			Category:        "safety_guard",
			FallbackSafe:    false,
			RecommendedMode: "stop",
			FallbackHint:    "check the program name and permissions; running it without isolation would not start it either and could touch shared data",
		}
	case "BYPASSED", "BREAKER_OPEN":
		return Classification{
			Category:        "bypassed",
			FallbackSafe:    true,
			RecommendedMode: "harness_default",
			FallbackHint:    "Arboveil is bypassed; use harness default workflow until bypass is turned off or versions update",
		}
	case "CONFIG_NOT_FOUND", "CONFIG_PARSE_ERROR", "NOT_A_GIT_REPO":
		return Classification{
			Category:        "config",
			FallbackSafe:    true,
			RecommendedMode: "fix_config",
			FallbackHint:    "run arboveil doctor --json or initialize arboveil.toml, or continue with harness default workflow",
		}
	default:
		return Classification{
			Category:        "unknown",
			FallbackSafe:    true,
			RecommendedMode: "harness_default",
			FallbackHint:    "run arboveil doctor --json or continue with harness default workflow",
		}
	}
}

// From extracts an *Error from err or wraps an unknown error with a generic code.
func From(err error) *Error {
	if err == nil {
		return nil
	}
	var ae *Error
	if errors.As(err, &ae) {
		return ae
	}
	return &Error{
		Code:       "INTERNAL_ERROR",
		Reason:     err.Error(),
		FixCommand: "arboveil doctor --json",
		Err:        err,
	}
}
