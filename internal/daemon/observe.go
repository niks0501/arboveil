package daemon

import (
	"context"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/niks0501/arboveil/internal/gitwt"
	"github.com/niks0501/arboveil/internal/proxy"
	"github.com/niks0501/arboveil/internal/sink"
	"github.com/niks0501/arboveil/internal/supervisor"
)

// MaxWait bounds how long one request waits for a match.
const MaxWait = time.Minute

// settle lets a burst, such as the stderr behind a failed request, arrive
// before a woken request reads again.
const settle = 50 * time.Millisecond

// Filter narrows what logs, trace and inbox answer. The daemon applies it to
// the redacted text, so a pattern cannot be used to guess a secret.
type Filter struct {
	Since   time.Time
	Grep    string
	Service string        // trace only; logs names its service directly
	Path    string        // trace and inbox
	Status  string        // trace: codes and classes such as "404,5xx"
	Wait    time.Duration // how long to wait for a first match
}

// narrows reports whether the filter can leave anything out.
func (f Filter) narrows() bool {
	return !f.Since.IsZero() || f.Grep != "" || f.Service != "" || f.Path != "" || f.Status != ""
}

func (f Filter) encode(q url.Values) {
	set := func(k, v string) {
		if v != "" {
			q.Set(k, v)
		}
	}
	if !f.Since.IsZero() {
		set("since", f.Since.UTC().Format(time.RFC3339Nano))
	}
	set("grep", f.Grep)
	set("path", f.Path)
	set("status", f.Status)
	if f.Wait > 0 {
		set("wait", f.Wait.String())
	}
}

type matcher struct {
	Filter
	grep     *regexp.Regexp
	statuses []string
}

var statusFilter = regexp.MustCompile(`^[1-5]([0-9][0-9]|xx)$`)

// parseFilter reads a request's filter, answering 400 itself when it is wrong.
func (d *Daemon) parseFilter(w http.ResponseWriter, q url.Values) (matcher, bool) {
	m := matcher{Filter: Filter{Grep: q.Get("grep"), Path: q.Get("path"), Status: q.Get("status")}}
	invalid := func(reason string) (matcher, bool) {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "code": "INVALID_FLAG", "reason": d.masker.Scrub(reason), "fix_command": "arboveil --help"})
		return matcher{}, false
	}
	var err error
	if v := q.Get("since"); v != "" {
		if m.Since, err = time.Parse(time.RFC3339Nano, v); err != nil {
			return invalid("--since is not a time: " + err.Error())
		}
	}
	if m.Grep != "" {
		if m.grep, err = regexp.Compile(m.Grep); err != nil {
			return invalid("--grep is not a regular expression: " + err.Error())
		}
	}
	if m.Status != "" {
		for _, s := range strings.Split(strings.ToLower(m.Status), ",") {
			if !statusFilter.MatchString(s) {
				return invalid("--status takes codes or classes such as 404 or 5xx, not " + strconv.Quote(s))
			}
			m.statuses = append(m.statuses, s)
		}
	}
	if v := q.Get("wait"); v != "" {
		if m.Wait, err = time.ParseDuration(v); err != nil || m.Wait < 0 {
			return invalid("--wait is not a duration: " + strconv.Quote(v))
		}
		m.Wait = min(m.Wait, MaxWait)
	}
	return m, true
}

func (m matcher) after(t time.Time) bool { return m.Since.IsZero() || !t.Before(m.Since) }

func (m matcher) matches(texts ...string) bool {
	return m.grep == nil || slices.ContainsFunc(texts, m.grep.MatchString)
}

func (m matcher) status(code int) bool {
	if len(m.statuses) == 0 {
		return true
	}
	got := strconv.Itoa(code)
	return slices.ContainsFunc(m.statuses, func(want string) bool {
		return got == want || strings.HasSuffix(want, "xx") && got[0] == want[0]
	})
}

// await reads once, then again after each announced addition until something
// matches or the wait ends. It sleeps on the channels and never polls.
func (d *Daemon) await(ctx context.Context, wait time.Duration, changed func() (a, b <-chan struct{}), read func() int) (timedOut bool) {
	if wait <= 0 {
		read()
		return false
	}
	deadline := time.NewTimer(wait)
	defer deadline.Stop()
	for {
		// Taken before reading, so nothing added in between is missed.
		a, b := changed()
		if read() > 0 {
			return false
		}
		select {
		case <-a:
		case <-b:
		case <-deadline.C:
			return true
		case <-ctx.Done():
			return true
		case <-d.stopping:
			return true
		}
		select {
		case <-time.After(settle):
		case <-ctx.Done():
			return true
		}
	}
}

func (d *Daemon) handleLogs(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	m, ok := d.parseFilter(w, q)
	if !ok {
		return
	}
	wtKey := gitwt.NormalizePath(q.Get("worktree"))
	tail, _ := strconv.Atoi(q.Get("tail"))
	if tail <= 0 {
		tail = 100
	}
	var lines []supervisor.LogLine
	timedOut := d.await(r.Context(), m.Wait, func() (<-chan struct{}, <-chan struct{}) {
		return d.supMgr.Changed(wtKey), nil
	}, func() int {
		lines = []supervisor.LogLine{}
		for _, l := range d.supMgr.Logs(wtKey, q.Get("service"), 0, q.Get("stderr") == "true") {
			l.Line = d.masker.Scrub(l.Line)
			if m.after(l.Timestamp) && m.matches(l.Line) {
				lines = append(lines, l)
			}
		}
		lines = lines[max(0, len(lines)-tail):]
		return len(lines)
	})
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "lines": lines, "timed_out": timedOut})
}

func (d *Daemon) handleTrace(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	m, ok := d.parseFilter(w, q)
	if !ok {
		return
	}
	m.Service = q.Get("service")
	wtKey := gitwt.NormalizePath(q.Get("worktree"))
	limit, _ := strconv.Atoi(q.Get("limit"))
	if limit <= 0 {
		limit = 50
	}
	var entries []proxy.TraceEntry
	timedOut := d.await(r.Context(), m.Wait, func() (<-chan struct{}, <-chan struct{}) {
		// A pattern may match stderr that arrives after its request is recorded.
		return d.proxySrv.Changed(wtKey), d.supMgr.Changed(wtKey)
	}, func() int {
		entries = []proxy.TraceEntry{}
		for _, e := range d.proxySrv.Traces(wtKey, q.Get("errors") == "true", 0) {
			at, _ := time.Parse(time.RFC3339Nano, e.Timestamp)
			if len(entries) < limit && m.after(at) && m.status(e.Status) &&
				(m.Service == "" || e.Service == m.Service) && strings.Contains(e.Path, m.Path) &&
				m.matches(append([]string{e.Path, e.ResponseSnippet}, e.StderrLines...)...) {
				entries = append(entries, e)
			}
		}
		return len(entries)
	})
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "traces": entries, "timed_out": timedOut})
}

func (d *Daemon) handleInbox(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	m, ok := d.parseFilter(w, q)
	if !ok {
		return
	}
	wtKey := gitwt.NormalizePath(q.Get("worktree"))
	var msgs []sink.Message
	var through int64
	var all int
	timedOut := d.await(r.Context(), m.Wait, func() (<-chan struct{}, <-chan struct{}) {
		return d.sinkMgr.Changed(wtKey), nil
	}, func() int {
		var held []sink.Message
		held, through = d.sinkMgr.Messages(wtKey)
		all, msgs = len(held), []sink.Message{}
		for _, msg := range held {
			at, _ := time.Parse(time.RFC3339Nano, msg.Timestamp)
			if m.after(at) && strings.Contains(msg.Path, m.Path) &&
				m.matches(append([]string{msg.Subject, msg.From, msg.Body, msg.Path}, msg.To...)...) {
				msgs = append(msgs, msg)
			}
		}
		return len(msgs)
	})
	// A filtered answer that left messages out must not mark those read.
	if !m.narrows() || len(msgs) == all {
		d.sinkMgr.MarkRead(wtKey, through)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":        true,
		"smtp_port": d.sinkMgr.SMTPPort(wtKey),
		"messages":  msgs,
		"timed_out": timedOut,
	})
}
