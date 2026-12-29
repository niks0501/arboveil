package aperr

import (
	"errors"
	"fmt"
)

// Code marks a local producer. The repository guard checks its constants against
// Classify. Error.Code stays a string: another daemon version can send new codes.
type Code string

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
func New(code Code, reason, fixCommand string) *Error {
	return Wrap(nil, code, reason, fixCommand)
}

// Wrap constructs a structured self-healing error wrapping an underlying error.
func Wrap(err error, code Code, reason, fixCommand string) *Error {
	return &Error{
		Code:       string(code),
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

func stop(hint string) Classification {
	return Classification{Category: "safety_guard", RecommendedMode: "stop", FallbackHint: hint}
}

// Classify returns the redacted fallback classification for an Arboveil error code.
// Data, credential, lease ownership, and unverified destructive cleanup errors stay strictly fallback_safe: false.
func Classify(code string) Classification {
	switch code {
	case "LIVE_KEY_BLOCKED":
		return stop("live production credential detected; replace with test keys or keep [guard] block_live_keys = true before running")
	case "LEASE_CHANGED", "LEASE_REPLACE_FAILED":
		return stop("worktree lease changed or could not be safely replaced; stop and inspect active lease ownership before cleaning or replacing")
	case "WORKTREE_IS_MAIN":
		return stop("leave the main checkout in place; select a linked worktree instead")
	case "SLUG_COLLISION":
		return stop("another worktree owns this host; choose a distinct branch or directory before retrying")
	case "REDIS_SLOTS_EXHAUSTED":
		return stop("no isolated Redis database is available; verify a free database before continuing")
	case "WORKTREE_DIRTY", "WORKTREE_UNPUSHED_COMMITS", "WORKTREE_REMOVE_FAILED", "WORKTREE_GIT_CHECK_FAILED", "DEP_UNLINK_FAILED", "DEP_UNSAFE_TARGET":
		return stop("unverified or unsafe removal refused; inspect local changes and managed junctions before removing")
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
		return stop("the command was aimed at a checkout the caller did not expect; do not rerun it without the guard")
	case "NOT_HYDRATED":
		return stop("run arboveil hydrate first, or drop --no-hydrate; running the command without isolation could use the main checkout's data")
	case "ENV_ISOLATE_FAILED", "COPY_FILES_FAILED", "CONFIG_INVALID_ENV_KEY", "CONFIG_INVALID_COPY_PATTERN", "CONFIG_INVALID_MUTABLE_ENTRY":
		return stop("verify the worktree's private files and environment before running project commands")
	case "MYSQL_MARK_FAILED", "DB_INVALID_IDENTIFIER", "DB_NOT_OWNED", "SHADOW_DB_NOT_OWNED", "SHADOW_DB_UNVERIFIED", "DB_RESET_NEEDS_HYDRATE", "SQLITE_PATH_REDIRECTED":
		return stop("a database could not be shown to be this worktree's own; fix what the error names, since running without isolation could use or overwrite other data")
	case "MYSQL_DROP_FAILED", "PG_BASE_BUSY", "PG_TERMINATE_TIMEOUT", "PG_SCHEMA_CHANGED", "PG_LOCK_FAILED", "SQLITE_SWAP_FAILED", "SQLITE_RENAME_FAILED":
		return stop("database replacement could not be verified; inspect the target and active connections before retrying")
	case "SERVICE_STOP_FAILED", "STATE_DELETE_SERVICES_FAILED":
		return stop("a service could not be shown stopped; stop and inspect its processes before reusing the worktree's database or ports")
	case "MIGRATION_STILL_RUNNING":
		return stop("a background migration may still use this worktree; do not remove or replace its files or database, and retry once it has ended")
	case "DAEMON_OUTDATED":
		return stop("run arboveil daemon stop, then retry; running the command without isolation could use the main checkout's data")
	case "EXEC_TIMEOUT", "EXEC_INTERRUPTED", "EXEC_NONZERO_EXIT":
		return stop("inspect the command's output and any remaining processes before retrying; do not repeat it outside isolation")
	case "EXEC_FAILED":
		return stop("check the program name and permissions; running it without isolation would not start it either and could touch shared data")
	case "BYPASSED", "BREAKER_OPEN":
		return Classification{
			Category:        "bypassed",
			FallbackSafe:    true,
			RecommendedMode: "harness_default",
			FallbackHint:    "Arboveil is bypassed; use harness default workflow until bypass is turned off or versions update",
		}
	case "CONFIG_INVALID_DB_MODE", "CONFIG_INVALID_DEPS_STRATEGY", "CONFIG_INVALID_ENV_POLICY", "CONFIG_INVALID_HMR_PATH",
		"CONFIG_INVALID_MAX_PREVIEWS", "CONFIG_INVALID_PROXY_PORT", "CONFIG_INVALID_REDIS_MODE", "CONFIG_INVALID_SCHEMA_PATH",
		"CONFIG_INVALID_SERVICE", "CONFIG_INVALID_SERVICE_DEPENDENCY", "CONFIG_INVALID_SHARED_SERVICE", "CONFIG_INVALID_TEMPLATE_SOURCE",
		"CONFIG_INVALID_VERSION", "CONFIG_SERVICE_CYCLE", "CONFIG_NOT_FOUND", "CONFIG_PARSE_ERROR", "NOT_A_GIT_REPO":
		return Classification{
			Category:        "config",
			FallbackSafe:    true,
			RecommendedMode: "fix_config",
			FallbackHint:    "run arboveil doctor --json or initialize arboveil.toml, or continue with harness default workflow",
		}
	case "BAD_REQUEST", "BRANCH_ALREADY_EXISTS", "CLAUDE_SETTINGS_INVALID", "CONFIG_WRITE_FAILED", "CWD_ERROR",
		"DAEMON_DIR_FAILED", "DAEMON_NOT_RUNNING", "DB_NOT_CONFIGURED", "DB_UNSUPPORTED_MODE", "DB_USAGE",
		"EPHEMERAL_PORT_FAILED", "EXEC_MISSING_COMMAND", "GC_USAGE", "HOME_DIR_ERROR", "HOOK_MISSING_EVENT", "HOOK_UNKNOWN_EVENT",
		"INIT_JSON_INVALID", "INIT_JSON_READ_FAILED", "INTEGRATION_CONFLICT", "INTERNAL_ERROR", "INVALID_ARGS", "INVALID_FLAG",
		"INVALID_HOME", "INVALID_IDLE_SLEEP", "JSON_ENCODE_ERROR", "NON_INTERACTIVE_INIT", "POST_HYDRATE_HOOK_FAILED",
		"SERVICE_SPAWN_FAILED", "SKILL_CONFLICT", "SKILL_WRITE_FAILED", "STATE_DB_MIGRATE_FAILED", "STATE_DB_OPEN_FAILED",
		"STATE_DB_PRAGMA_FAILED", "STATE_DIR_ERROR", "STATE_LOCK_ERROR", "SUPERVISOR_JOB_FAILED", "UNAUTHORIZED",
		"UNKNOWN_COMMAND", "UNKNOWN_HARNESS", "UNKNOWN_SERVICE", "WORKTREE_ALREADY_EXISTS", "WORKTREE_CREATE_FAILED",
		"WORKTREE_NOT_FOUND", "WT_MISSING_BRANCH", "WT_MISSING_SUBCOMMAND", "WT_MISSING_TARGET", "WT_UNKNOWN_SUBCOMMAND",
		"INBOX_DISABLED", "INVALID_INBOX_ROUTE", "INVALID_ROUTE_HOST", "SERVICE_NOT_RUNNING", "UNKNOWN_HOST", "UPSTREAM_UNREACHABLE",
		"WAKE_FAILED", "WORKTREE_NOT_REGISTERED":
		return Classification{Category: "tooling", FallbackSafe: true, RecommendedMode: "harness_default", FallbackHint: "run arboveil doctor --json or continue with harness default workflow"}
	case "MYSQL_BASE_MISSING", "MYSQL_CLONE_FAILED", "MYSQL_CONNECT_FAILED", "MYSQL_CREATE_FAILED", "MYSQL_INVALID_DSN",
		"MYSQL_MIGRATE_FAILED", "MYSQL_UNREACHABLE", "PG_BASE_MISSING", "PG_CLONE_FAILED", "PG_CONNECT_FAILED", "PG_INVALID_DSN",
		"PG_SCHEMA_UNREADABLE", "PG_SHADOW_CREATE_FAILED", "PG_TEMPLATE_CREATE_FAILED", "PG_TEMPLATE_MIGRATE_FAILED",
		"PG_TEMPLATE_RENAME_FAILED", "PG_UNREACHABLE", "SQLITE_BACKUP_FAILED", "SQLITE_GOLDEN_MISSING", "SQLITE_MIGRATE_FAILED":
		return Classification{Category: "tooling", FallbackSafe: true, RecommendedMode: "harness_default", FallbackHint: "check database setup; ask before running previews or migrations without isolation"}
	default:
		return Classification{
			Category:        "unknown",
			FallbackSafe:    true,
			RecommendedMode: "harness_default",
			FallbackHint:    "run arboveil doctor --json or continue with harness default workflow",
		}
	}
}

// A tooling wrapper or an earlier joined failure must not hide a refusal.
// Keep the outermost refusal, including any rollback details it added.
func refusal(err error) *Error {
	for err != nil {
		if e, ok := err.(*Error); ok && !Classify(e.Code).FallbackSafe {
			return e
		}
		if group, ok := err.(interface{ Unwrap() []error }); ok {
			for _, cause := range group.Unwrap() {
				if e := refusal(cause); e != nil {
					return e
				}
			}
			return nil
		}
		err = errors.Unwrap(err)
	}
	return nil
}

func From(err error) *Error {
	if err == nil {
		return nil
	}
	if e := refusal(err); e != nil {
		return e
	}
	if ae, ok := errors.AsType[*Error](err); ok {
		return ae
	}
	return Wrap(err, "INTERNAL_ERROR", err.Error(), "arboveil doctor --json")
}
