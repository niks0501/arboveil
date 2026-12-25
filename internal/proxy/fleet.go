package proxy

import (
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"html/template"
	"net/http"
	"sort"
	"strings"
	"time"
)

//go:embed fleet.html
var fleetHTML string
var fleetPage = template.Must(template.New("fleet").Funcs(template.FuncMap{"mib": mib}).Parse(fleetHTML))

func mib(b uint64) string { return fmt.Sprintf("%.0f MiB", float64(b)/(1<<20)) }

// viewLines is how much of a log the read-only page shows.
const viewLines = 200

// FleetInfo is what the daemon knows of a worktree beyond its routes.
type FleetInfo struct {
	Branch   string
	GitKnown bool
	Dirty    bool
	HasBase  bool // false for the main checkout, which is not ahead of itself
	Ahead    int
	Behind   int
	Overlaps []string // slugs of checkouts that changed some of the same files
	Unread   int
	Memory   uint64 // resident bytes; zero when nothing runs or it is unknown
}

// ViewLine is one redacted log line of the read-only log page.
type ViewLine struct {
	Time    time.Time
	Service string
	Stream  string
	Line    string
	Exited  bool
}

// FleetSource answers the fleet page's questions when it is opened.
type FleetSource interface {
	// Fleet reads every worktree. after, if not nil, runs once the page is sent.
	Fleet(ctx context.Context) (rows map[string]FleetInfo, after func())
	ViewLogs(worktreeKey string, limit int) []ViewLine
}

// SetFleetSource gives the fleet page what only the daemon knows. Call it
// before serving.
func (s *Server) SetFleetSource(src FleetSource) { s.fleetSource = src }

type fleetService struct{ Name, Origin string }

type fleetRoute struct {
	Project  string   `json:"project"`
	Slug     string   `json:"slug"`
	Origin   string   `json:"origin"`
	Inbox    string   `json:"inbox"`
	Webhook  string   `json:"webhook"`
	Services []string `json:"services"`
	State    string   `json:"state"`

	// Only the page shows the rest.
	Info      *FleetInfo     `json:"-"`
	Links     []fleetService `json:"-"`
	ServerErr int            `json:"-"`
	Logs      string         `json:"-"`
	Trace     string         `json:"-"`
	key       string
}

type fleetView struct {
	Project, Slug, Kind string
	Lines               []ViewLine
	Traces              []TraceEntry
}

func (wr *WorktreeRoutes) state() string {
	if wr == nil || len(wr.Services) == 0 {
		return "stopped"
	}
	if wr.activity != nil {
		return wr.activity.State()
	}
	return "running"
}

func (s *Server) PreviewState(key string) string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.byWorktree[key].state()
}

func (s *Server) render(w http.ResponseWriter, routes []fleetRoute, view *fleetView) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; frame-ancestors 'none'; base-uri 'none'")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "no-store")
	_ = fleetPage.Execute(w, struct {
		Port   int
		Routes []fleetRoute
		View   *fleetView
	}{s.port, routes, view})
}

// serverErrors counts the recorded 5xx answers, without correlating their output.
func (s *Server) serverErrors(key string) int {
	s.mu.RLock()
	ring := s.traces[key]
	s.mu.RUnlock()
	if ring == nil {
		return 0
	}
	n := 0
	for _, e := range ring.list(true, 0) {
		if e.Status >= 500 {
			n++
		}
	}
	return n
}

// serveView is the read-only log or trace page of one worktree. Reading it
// neither wakes the preview nor marks anything read.
func (s *Server) serveView(w http.ResponseWriter, r *http.Request, kind, name string) {
	project, slug, _ := strings.Cut(name, "/")
	s.mu.RLock()
	wr := s.byHostKey[strings.ToLower(slug+"."+project)]
	var key string
	if wr != nil {
		for k, v := range s.byWorktree {
			if v == wr {
				key = k
			}
		}
	}
	s.mu.RUnlock()
	if key == "" || r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.NotFound(w, r)
		return
	}
	view := &fleetView{Project: project, Slug: slug, Kind: kind}
	if kind == "trace" {
		view.Traces = s.Traces(key, false, 0)
	} else if s.fleetSource != nil {
		view.Lines = s.fleetSource.ViewLogs(key, viewLines)
	}
	s.render(w, nil, view)
}

func (s *Server) serveIndex(w http.ResponseWriter, r *http.Request) {
	for _, kind := range []string{"logs", "trace"} {
		if name, ok := strings.CutPrefix(r.URL.Path, "/_arboveil/"+kind+"/"); ok {
			s.serveView(w, r, kind, name)
			return
		}
	}
	page := r.URL.Path == "/" && !strings.Contains(strings.ToLower(r.Header.Get("Accept")), "application/json")

	s.mu.RLock()
	routes := make([]fleetRoute, 0, len(s.byWorktree))
	for key, wr := range s.byWorktree {
		svcs := make([]string, 0, len(wr.Services))
		for name := range wr.Services {
			svcs = append(svcs, name)
		}
		sort.Strings(svcs)
		host := fmt.Sprintf("%s.%s.localhost:%d", wr.Slug, wr.Project, s.port)
		route := fleetRoute{
			Project:  wr.Project,
			Slug:     wr.Slug,
			Origin:   "http://" + host,
			Inbox:    "http://inbox." + host,
			Webhook:  LoopbackWebhookURL(s.port, wr.Project, wr.Slug),
			Services: svcs,
			State:    wr.state(),
			Logs:     strings.ToLower("/_arboveil/logs/" + wr.Project + "/" + wr.Slug),
			Trace:    strings.ToLower("/_arboveil/trace/" + wr.Project + "/" + wr.Slug),
			key:      key,
		}
		for _, name := range svcs {
			route.Links = append(route.Links, fleetService{name, "http://" + name + "." + host})
		}
		routes = append(routes, route)
	}
	s.mu.RUnlock()
	sort.Slice(routes, func(i, j int) bool {
		a, b := routes[i], routes[j]
		if a.Project != b.Project {
			return a.Project < b.Project
		}
		return a.Slug < b.Slug
	})
	w.Header().Set("Vary", "Accept")
	w.Header().Set("Cache-Control", "no-store")
	if page {
		var after func()
		var rows map[string]FleetInfo
		if s.fleetSource != nil {
			rows, after = s.fleetSource.Fleet(r.Context())
		}
		for i := range routes {
			routes[i].ServerErr = s.serverErrors(routes[i].key)
			if info, ok := rows[routes[i].key]; ok {
				routes[i].Info = &info
			}
		}
		s.render(w, routes, nil)
		if after != nil {
			_ = http.NewResponseController(w).Flush()
			go after()
		}
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"ok":     true,
		"proxy":  fmt.Sprintf("127.0.0.1:%d", s.port),
		"routes": routes,
	})
}
