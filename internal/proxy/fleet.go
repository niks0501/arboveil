package proxy

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"html/template"
	"net/http"
	"sort"
	"strings"
)

//go:embed fleet.html
var fleetHTML string
var fleetPage = template.Must(template.New("fleet").Funcs(template.FuncMap{"join": strings.Join}).Parse(fleetHTML))

type fleetRoute struct {
	Project  string   `json:"project"`
	Slug     string   `json:"slug"`
	Origin   string   `json:"origin"`
	Inbox    string   `json:"inbox"`
	Webhook  string   `json:"webhook"`
	Services []string `json:"services"`
	State    string   `json:"state"`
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

func (s *Server) fleet(w http.ResponseWriter, routes []fleetRoute) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; frame-ancestors 'none'; base-uri 'none'")
	w.Header().Set("Referrer-Policy", "no-referrer")
	_ = fleetPage.Execute(w, struct {
		Port   int
		Routes []fleetRoute
	}{s.port, routes})
}

func (s *Server) serveIndex(w http.ResponseWriter, r *http.Request) {
	s.mu.RLock()
	routes := make([]fleetRoute, 0, len(s.byWorktree))
	for _, wr := range s.byWorktree {
		svcs := make([]string, 0, len(wr.Services))
		for name := range wr.Services {
			svcs = append(svcs, name)
		}
		sort.Strings(svcs)
		routes = append(routes, fleetRoute{
			Project:  wr.Project,
			Slug:     wr.Slug,
			Origin:   fmt.Sprintf("http://%s.%s.localhost:%d", wr.Slug, wr.Project, s.port),
			Inbox:    fmt.Sprintf("http://inbox.%s.%s.localhost:%d", wr.Slug, wr.Project, s.port),
			Webhook:  LoopbackWebhookURL(s.port, wr.Project, wr.Slug),
			Services: svcs,
			State:    wr.state(),
		})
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
	if r.URL.Path == "/" && !strings.Contains(strings.ToLower(r.Header.Get("Accept")), "application/json") {
		s.fleet(w, routes)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"ok":     true,
		"proxy":  fmt.Sprintf("127.0.0.1:%d", s.port),
		"routes": routes,
	})
}
