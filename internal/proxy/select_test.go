package proxy

import (
	"net/http/httptest"
	"testing"
)

func TestSelectTargetMultipleHMRServicesIsDeterministic(t *testing.T) {
	wr := &WorktreeRoutes{Services: map[string]ServiceTarget{
		"web":  {Port: 1, HMR: true},
		"app":  {Port: 2, HMR: true},
		"zeta": {Port: 3, HMR: true},
		"api":  {Port: 4, Route: "/api"},
	}}
	reqs := []string{"/@vite/client", "/__vite_ping", "/@react-refresh"}
	for i := 0; i < 50; i++ {
		for _, p := range reqs {
			got, ok := selectTarget(wr, "", httptest.NewRequest("GET", p, nil))
			if !ok || got.Port != 2 {
				t.Fatalf("%s: got port %d ok=%v, want app (2)", p, got.Port, ok)
			}
		}
		ws := httptest.NewRequest("GET", "/socket", nil)
		ws.Header.Set("Upgrade", "websocket")
		if got, _ := selectTarget(wr, "", ws); got.Port != 2 {
			t.Fatalf("websocket: got port %d, want 2", got.Port)
		}
	}
	// Explicit service routing is unaffected.
	if got, ok := selectTarget(wr, "web", httptest.NewRequest("GET", "/@vite/client", nil)); !ok || got.Port != 1 {
		t.Fatalf("explicit web: got %d ok=%v", got.Port, ok)
	}
}
