package cli

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/niks0501/arboveil/internal/aperr"
	"github.com/niks0501/arboveil/internal/daemon"
	"github.com/niks0501/arboveil/internal/gitwt"
	"github.com/niks0501/arboveil/internal/supervisor"
)

// takeFilters pulls the filter flags out of args, refusing those the command
// cannot apply, and returns what is left.
func takeFilters(cmd string, args []string, allowed ...string) (daemon.Filter, []string, error) {
	var f daemon.Filter
	var rest []string
	for i := 0; i < len(args); i++ {
		name, value, inline := strings.Cut(args[i], "=")
		if !slices.Contains([]string{"--since", "--grep", "--service", "--path", "--status", "--wait"}, name) {
			rest = append(rest, args[i])
			continue
		}
		invalid := func(format string, a ...any) (daemon.Filter, []string, error) {
			return f, nil, aperr.New("INVALID_FLAG", fmt.Sprintf(format, a...), "arboveil --help")
		}
		if !slices.Contains(allowed, name) {
			return invalid("%s does not apply to %s", name, cmd)
		}
		if !inline && i+1 < len(args) {
			i++
			value = args[i]
		}
		if value == "" {
			return invalid("%s requires a value", name)
		}
		switch name {
		case "--since":
			if d, err := time.ParseDuration(value); err == nil && d > 0 {
				f.Since = time.Now().Add(-d)
			} else if f.Since, err = time.Parse(time.RFC3339, value); err != nil {
				return invalid("--since takes a duration such as 5m or a time such as 2026-01-02T15:04:05Z, not %q", value)
			}
		case "--grep":
			f.Grep = value
		case "--service":
			f.Service = value
		case "--path":
			f.Path = value
		case "--status":
			f.Status = value
		case "--wait":
			d, err := time.ParseDuration(value)
			if err != nil || d <= 0 {
				return invalid("--wait takes a positive duration such as 30s, not %q", value)
			}
			f.Wait = min(d, daemon.MaxWait)
		}
	}
	return f, rest, nil
}

// logSummary is one service's line counts and latest lines.
type logSummary struct {
	Service     string `json:"service"`
	Lines       int    `json:"lines"`
	StderrLines int    `json:"stderr_lines"`
	ErrorLines  int    `json:"error_lines"`
	LastLine    string `json:"last_line"`
	LastError   string `json:"last_error,omitempty"`
	Exited      bool   `json:"exited_session,omitempty"`
}

func summarizeLogs(lines []supervisor.LogLine) []logSummary {
	clip := func(s string) string {
		if len(s) <= 200 {
			return s
		}
		return strings.ToValidUTF8(s[:200], "") + "..."
	}
	by := map[string]*logSummary{}
	for _, l := range lines {
		s := by[l.Service]
		if s == nil {
			s = &logSummary{Service: l.Service}
			by[l.Service] = s
		}
		s.Lines++
		s.LastLine, s.Exited = clip(l.Line), l.Exited
		if l.Stream == "stderr" {
			s.StderrLines++
		}
		if supervisor.LooksLikeError(l.Line) {
			s.ErrorLines++
			s.LastError = clip(l.Line)
		}
	}
	out := make([]logSummary, 0, len(by))
	for _, name := range slices.Sorted(maps.Keys(by)) {
		out = append(out, *by[name])
	}
	return out
}

func (r *Runner) noteTimeout(timedOut bool, wait time.Duration) {
	if timedOut {
		fmt.Fprintf(r.Stderr, "arboveil: no match within %s\n", wait)
	}
}

func (r *Runner) cmdLogs(ctx context.Context, args []string) error {
	filter, args, err := takeFilters("logs", args, "--since", "--grep", "--service", "--wait")
	if err != nil {
		return err
	}
	// logs also takes its service as a bare word; both name the one service.
	service := filter.Service
	filter.Service = ""
	tail := 0
	stderrOnly, summary := false, false
	for i := 0; i < len(args); i++ {
		switch {
		case args[i] == "--stderr":
			stderrOnly = true
		case args[i] == "--summary":
			summary = true
		case args[i] == "--tail" && i+1 < len(args):
			i++
			if n, err := strconv.Atoi(args[i]); err == nil && n > 0 {
				tail = n
			}
		case strings.HasPrefix(args[i], "--tail="):
			if n, err := strconv.Atoi(strings.TrimPrefix(args[i], "--tail=")); err == nil && n > 0 {
				tail = n
			}
		case !strings.HasPrefix(args[i], "-") && service == "":
			service = args[i]
		}
	}
	if tail == 0 {
		tail = 100
		if summary {
			// Counts cover every line held unless --tail narrows them.
			tail = math.MaxInt32
		}
	}

	wt, err := gitwt.Detect(r.Cwd)
	if err != nil {
		return err
	}
	client, _, err := daemon.Connect(r.HomeDir)
	if err != nil {
		return aperr.Wrap(err, "DAEMON_NOT_RUNNING", "arboveil daemon is not running", "arboveil up --json")
	}
	lines, timedOut, err := client.Logs(ctx, wt.WorktreePath, service, tail, stderrOnly, filter)
	if err != nil {
		return err
	}
	if r.JSONOut {
		out := map[string]any{"ok": true, "worktree": wt.Slug, "service": service}
		if summary {
			out["summary"], out["services"] = true, summarizeLogs(lines)
		} else {
			out["lines"] = lines
		}
		if filter.Wait > 0 {
			out["timed_out"] = timedOut
		}
		r.emitJSON(out)
		return nil
	}
	r.noteTimeout(timedOut, filter.Wait)
	if summary {
		for _, s := range summarizeLogs(lines) {
			fmt.Fprintf(r.Stdout, "%s: %d lines, %d stderr, %d errors; last: %s\n", s.Service, s.Lines, s.StderrLines, s.ErrorLines, r.Masker.Scrub(cmp.Or(s.LastError, s.LastLine)))
		}
		return nil
	}
	for _, l := range lines {
		fmt.Fprintf(r.Stdout, "%s [%s:%s] %s\n", l.Timestamp.Format(time.RFC3339), l.Service, l.Stream, l.Line)
	}
	return nil
}

func (r *Runner) cmdTrace(ctx context.Context, args []string) error {
	filter, args, err := takeFilters("trace", args, "--since", "--grep", "--service", "--path", "--status", "--wait")
	if err != nil {
		return err
	}
	errorsOnly := false
	limit := 50
	for i := 0; i < len(args); i++ {
		switch {
		case args[i] == "--errors":
			errorsOnly = true
		case args[i] == "--limit" && i+1 < len(args):
			i++
			if n, err := strconv.Atoi(args[i]); err == nil && n > 0 {
				limit = n
			}
		case strings.HasPrefix(args[i], "--limit="):
			if n, err := strconv.Atoi(strings.TrimPrefix(args[i], "--limit=")); err == nil && n > 0 {
				limit = n
			}
		}
	}

	wt, err := gitwt.Detect(r.Cwd)
	if err != nil {
		return err
	}
	client, _, err := daemon.Connect(r.HomeDir)
	if err != nil {
		return aperr.Wrap(err, "DAEMON_NOT_RUNNING", "arboveil daemon is not running", "arboveil up --json")
	}
	entries, timedOut, err := client.Trace(ctx, wt.WorktreePath, errorsOnly, limit, filter)
	if err != nil {
		return err
	}
	if r.JSONOut {
		out := map[string]any{
			"ok":          true,
			"worktree":    wt.Slug,
			"errors_only": errorsOnly,
			"count":       len(entries),
			"traces":      entries,
		}
		if filter.Wait > 0 {
			out["timed_out"] = timedOut
		}
		r.emitJSON(out)
		return nil
	}
	r.noteTimeout(timedOut, filter.Wait)
	for _, tr := range entries {
		fmt.Fprintf(r.Stdout, "%d %s %s (%dms, svc=%s)\n", tr.Status, tr.Method, r.Masker.Scrub(tr.Path), tr.LatencyMS, tr.Service)
		if tr.ResponseSnippet != "" {
			fmt.Fprintf(r.Stdout, "  body: %s\n", r.Masker.Scrub(tr.ResponseSnippet))
		}
		for _, sl := range tr.StderrLines {
			fmt.Fprintf(r.Stdout, "  stderr: %s\n", r.Masker.Scrub(sl))
		}
	}
	return nil
}

func (r *Runner) cmdInbox(ctx context.Context, args []string) error {
	filter, args, err := takeFilters("inbox", args, "--since", "--grep", "--path", "--wait")
	if err != nil {
		return err
	}
	clear := false
	for _, a := range args {
		if a == "--clear" {
			clear = true
		}
	}
	wt, err := gitwt.Detect(r.Cwd)
	if err != nil {
		return err
	}
	client, _, err := daemon.Connect(r.HomeDir)
	if err != nil {
		return aperr.Wrap(err, "DAEMON_NOT_RUNNING", "arboveil daemon is not running", "arboveil hydrate --json")
	}
	if clear {
		if err := client.ClearInbox(ctx, wt.WorktreePath); err != nil {
			return err
		}
		if r.JSONOut {
			r.emitJSON(map[string]any{"ok": true, "worktree": wt.Slug, "cleared": true})
		} else {
			fmt.Fprintf(r.Stdout, "Cleared inbox for %s\n", wt.Slug)
		}
		return nil
	}
	smtpPort, msgs, timedOut, err := client.Inbox(ctx, wt.WorktreePath, filter)
	if err != nil {
		return err
	}
	if r.JSONOut {
		out := map[string]any{
			"ok":        true,
			"worktree":  wt.Slug,
			"smtp_port": smtpPort,
			"count":     len(msgs),
			"messages":  msgs,
		}
		if filter.Wait > 0 {
			out["timed_out"] = timedOut
		}
		r.emitJSON(out)
		return nil
	}
	r.noteTimeout(timedOut, filter.Wait)
	fmt.Fprintf(r.Stdout, "Inbox for %s%s: %d captured messages\n", wt.Slug, smtpNote(smtpPort), len(msgs))
	for _, m := range msgs {
		if m.Kind == "email" {
			fmt.Fprintf(r.Stdout, "  [email] %s -> %s: %s\n", m.From, strings.Join(m.To, ","), m.Subject)
		} else {
			fmt.Fprintf(r.Stdout, "  [webhook] %s %s (%d bytes)\n", m.Method, r.Masker.ScrubRequestURIString(m.Path), m.SizeBytes)
		}
	}
	return nil
}
