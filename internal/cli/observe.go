package cli

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/niks0501/arboveil/internal/aperr"
	"github.com/niks0501/arboveil/internal/daemon"
	"github.com/niks0501/arboveil/internal/gitwt"
)

func (r *Runner) cmdLogs(ctx context.Context, args []string) error {
	var service string
	tail := 100
	stderrOnly := false
	for i := 0; i < len(args); i++ {
		switch {
		case args[i] == "--stderr":
			stderrOnly = true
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

	wt, err := gitwt.Detect(r.Cwd)
	if err != nil {
		return err
	}
	client, _, err := daemon.Connect(r.HomeDir)
	if err != nil {
		return aperr.Wrap(err, "DAEMON_NOT_RUNNING", "arboveil daemon is not running", "arboveil up --json")
	}
	lines, err := client.Logs(ctx, wt.WorktreePath, service, tail, stderrOnly)
	if err != nil {
		return err
	}
	if r.JSONOut {
		r.emitJSON(map[string]any{
			"ok":       true,
			"worktree": wt.Slug,
			"service":  service,
			"lines":    lines,
		})
		return nil
	}
	for _, l := range lines {
		fmt.Fprintf(r.Stdout, "%s [%s:%s] %s\n", l.Timestamp.Format(time.RFC3339), l.Service, l.Stream, l.Line)
	}
	return nil
}

func (r *Runner) cmdTrace(ctx context.Context, args []string) error {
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
	entries, err := client.Trace(ctx, wt.WorktreePath, errorsOnly, limit)
	if err != nil {
		return err
	}
	if r.JSONOut {
		r.emitJSON(map[string]any{
			"ok":          true,
			"worktree":    wt.Slug,
			"errors_only": errorsOnly,
			"count":       len(entries),
			"traces":      entries,
		})
		return nil
	}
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
	smtpPort, msgs, err := client.Inbox(ctx, wt.WorktreePath)
	if err != nil {
		return err
	}
	if r.JSONOut {
		r.emitJSON(map[string]any{
			"ok":        true,
			"worktree":  wt.Slug,
			"smtp_port": smtpPort,
			"count":     len(msgs),
			"messages":  msgs,
		})
		return nil
	}
	fmt.Fprintf(r.Stdout, "Inbox for %s (SMTP 127.0.0.1:%d): %d captured messages\n", wt.Slug, smtpPort, len(msgs))
	for _, m := range msgs {
		if m.Kind == "email" {
			fmt.Fprintf(r.Stdout, "  [email] %s -> %s: %s\n", m.From, strings.Join(m.To, ","), m.Subject)
		} else {
			fmt.Fprintf(r.Stdout, "  [webhook] %s %s (%d bytes)\n", m.Method, r.Masker.ScrubRequestURIString(m.Path), m.SizeBytes)
		}
	}
	return nil
}
