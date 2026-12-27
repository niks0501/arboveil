package proxy

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/niks0501/arboveil/internal/redact"
)

// ARBO-161 part 6: the hot-reload paths of Next.js, webpack and Phoenix reach
// the HMR service, and hmr_paths overrides every other rule.
func TestSelectTargetFrameworkAndConfiguredHMRPaths(t *testing.T) {
	wr := &WorktreeRoutes{Services: map[string]ServiceTarget{
		"api":   {Name: "api", Route: "/"},
		"next":  {Name: "next", HMR: true},
		"vite":  {Name: "vite", HMR: true},
		"web":   {Name: "web", HMRPaths: []string{"/docs/_next/", "/live", "/shared"}},
		"admin": {Name: "admin", HMRPaths: []string{"/shared"}},
		"ws":    {Name: "ws", HMRPaths: []string{"/live/websocket"}},
	}}
	for path, want := range map[string]string{
		"/@vite/client":                         "next",
		"/__vite_ping":                          "next",
		"/@react-refresh":                       "next",
		"/_next/webpack-hmr":                    "next",
		"/_next/hmr":                            "next",
		"/sockjs-node/info":                     "next",
		"/phoenix/live_reload/socket/websocket": "next",
		"/sockjs-nodes":                         "api",
		"/_next/static/app.js":                  "api",
		"/docs/_next/webpack-hmr":               "web",
		"/live/longpoll":                        "web",
		"/live/websocket":                       "ws", // the longer prefix
		"/shared/socket":                        "admin",
		"/liveness":                             "api",
	} {
		// Repeated because map order differs between calls.
		for range 20 {
			got, ok := selectTarget(wr, "", httptest.NewRequest("GET", path, nil))
			if !ok || got.Name != want {
				t.Fatalf("%s went to %q, want %q", path, got.Name, want)
			}
		}
	}
	for range 20 {
		ws := httptest.NewRequest("GET", "/socket", nil)
		ws.Header.Set("Upgrade", "websocket")
		if got, ok := selectTarget(wr, "", ws); !ok || got.Name != "next" {
			t.Fatalf("websocket upgrade went to %q ok=%v, want \"next\"", got.Name, ok)
		}
	}
	// Phoenix's LiveView socket, with nothing claiming it.
	phoenix := &WorktreeRoutes{Services: map[string]ServiceTarget{
		"api":    {Name: "api", Route: "/"},
		"assets": {Name: "assets", HMR: true},
	}}
	if got, _ := selectTarget(phoenix, "", httptest.NewRequest("GET", "/live/websocket", nil)); got.Name != "assets" {
		t.Fatalf("/live/websocket went to %q, want the HMR service", got.Name)
	}
	if got, _ := selectTarget(wr, "api", httptest.NewRequest("GET", "/live/websocket", nil)); got.Name != "api" {
		t.Fatalf("a service subdomain went to %q", got.Name)
	}
	if got, ok := selectTarget(wr, "vite", httptest.NewRequest("GET", "/@vite/client", nil)); !ok || got.Name != "vite" {
		t.Fatalf("explicit vite subdomain went to %q ok=%v, want \"vite\"", got.Name, ok)
	}
}

// preview serves one app behind the proxy under feature.shop.localhost.
func preview(t *testing.T, masker *redact.Masker, app http.HandlerFunc) (*Server, func(method, path string, headers map[string]string) *http.Response) {
	t.Helper()
	backend := httptest.NewServer(app)
	t.Cleanup(backend.Close)
	srv := New(0, nil, nil, masker)
	port, err := srv.Start()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = srv.Shutdown(context.Background()) })
	srv.SetServiceRoute("wt", "shop", "feature", "api", mustPort(t, backend.URL), "/", false)
	return srv, func(method, path string, headers map[string]string) *http.Response {
		t.Helper()
		req, err := http.NewRequest(method, "http://127.0.0.1:"+strconv.Itoa(port)+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Host = "feature.shop.localhost:1355"
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		return resp
	}
}

// ARBO-161 part 6: upstreams learn the client and the port it used, and a
// client cannot supply its own values.
func TestUpstreamForwardingHeaders(t *testing.T) {
	var seen http.Header
	_, send := preview(t, nil, func(_ http.ResponseWriter, r *http.Request) { seen = r.Header })
	send("GET", "/", map[string]string{"X-Forwarded-For": "203.0.113.9", "X-Forwarded-Port": "443", "X-Forwarded-Proto": "https"})
	for name, want := range map[string]string{
		"X-Forwarded-For":   "127.0.0.1",
		"X-Forwarded-Port":  "1355",
		"X-Forwarded-Host":  "feature.shop.localhost:1355",
		"X-Forwarded-Proto": "http",
	} {
		if got := strings.Join(seen.Values(name), ","); got != want {
			t.Errorf("%s = %q, want %q", name, got, want)
		}
	}
}

// ARBO-161 part 6: a refused cross-origin request is explained in the trace,
// with the origin scrubbed and the app's CORS headers left as they were.
func TestCORSTraceHints(t *testing.T) {
	const other = "http://cart.shop.localhost:1355"
	masker := redact.NewMasker()
	masker.Add("tenant-secret-42")
	srv, send := preview(t, masker, func(w http.ResponseWriter, r *http.Request) {
		for _, v := range r.URL.Query()["allow"] {
			w.Header().Add("Access-Control-Allow-Origin", v)
		}
		status, _ := strconv.Atoi(r.URL.Query().Get("status"))
		w.WriteHeader(status)
	})
	preflight := func(origin string) map[string]string {
		return map[string]string{"Origin": origin, "Access-Control-Request-Method": "PUT"}
	}
	for _, tc := range []struct {
		name, method, path string
		headers            map[string]string
		origin, hint, acao string
	}{
		{"forbidden", "POST", "/?status=403", map[string]string{"Origin": other}, other, "answered 403", ""},
		{"method not allowed", "DELETE", "/?status=405", map[string]string{"Origin": "null"}, "null", "answered 405", ""},
		{"preflight without the header", "OPTIONS", "/?status=204", preflight(other), other, "preflight answered 204 without", ""},
		{"preflight allows the origin", "OPTIONS", "/?status=204&allow=" + other, preflight(other), "", "", other},
		{"preflight allows any origin", "OPTIONS", "/?status=204&allow=*", preflight(other), "", "", "*"},
		{"preflight allows the null origin", "OPTIONS", "/?status=204&allow=null", preflight("null"), "", "", "null"},
		{"preflight allows another port", "OPTIONS", "/?status=204&allow=http://cart.shop.localhost:3000", preflight(other), other, "does not allow this origin", "http://cart.shop.localhost:3000"},
		{"preflight allows another worktree", "OPTIONS", "/?status=200&allow=http://main.shop.localhost:1355", preflight(other), other, "does not allow this origin", "http://main.shop.localhost:1355"},
		// Browsers compare byte for byte and reject a repeated header.
		{"preflight allows a trailing slash", "OPTIONS", "/?status=204&allow=" + other + "/", preflight(other), other, "does not allow this origin", other + "/"},
		{"preflight repeats the header", "OPTIONS", "/?status=204&allow=" + other + "&allow=" + other, preflight(other), other, "does not allow this origin", other},
		{"plain OPTIONS", "OPTIONS", "/?status=200", map[string]string{"Origin": other}, "", "", ""},
		{"same origin", "POST", "/?status=403", map[string]string{"Origin": "http://feature.shop.localhost:1355"}, "", "", ""},
		{"no origin", "POST", "/?status=403", nil, "", "", ""},
		{"other failure", "POST", "/?status=500", map[string]string{"Origin": other}, "", "", ""},
		{"secret in host", "POST", "/?status=403", map[string]string{"Origin": "http://tenant-secret-42.localhost"}, "http://[REDACTED].localhost", "answered 403", ""},
		{"credentials and path", "POST", "/?status=403", map[string]string{"Origin": "http://bob:hunter2@evil.test/cb?code=abc"}, "http://evil.test", "answered 403", ""},
		{"not an origin", "POST", "/?status=403", map[string]string{"Origin": "hunter2"}, "[REDACTED]", "answered 403", ""},
	} {
		resp := send(tc.method, tc.path, tc.headers)
		if got := resp.Header.Get("Access-Control-Allow-Origin"); got != tc.acao {
			t.Errorf("%s: client got Access-Control-Allow-Origin %q, want %q", tc.name, got, tc.acao)
		}
		got := srv.Traces("wt", false, 1)[0]
		if got.Origin != tc.origin || (tc.hint == "") != (got.CORSErrorHint == "") || !strings.Contains(got.CORSErrorHint, tc.hint) {
			t.Errorf("%s: origin %q hint %q, want %q and %q", tc.name, got.Origin, got.CORSErrorHint, tc.origin, tc.hint)
		}
	}
	// A secret learned after capture is scrubbed when read.
	masker.Add("cart.shop")
	for _, e := range srv.Traces("wt", false, 0) {
		if strings.Contains(e.Origin, "cart.shop") {
			t.Fatalf("origin kept a late secret: %q", e.Origin)
		}
	}
}
