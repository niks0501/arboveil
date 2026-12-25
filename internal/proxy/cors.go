package proxy

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"
)

// corsHint explains a cross-origin request that was answered 403 or 405, or a
// preflight whose Access-Control-Allow-Origin does not allow the origin. It only
// reads: CORS policy stays the application's.
func (s *Server) corsHint(r *http.Request, status int, resp http.Header) (origin, hint string) {
	raw := r.Header.Get("Origin")
	// The proxy serves plain HTTP, so this is the request's own origin.
	if raw == "" || strings.EqualFold(raw, "http://"+r.Host) {
		return "", ""
	}
	preflight := r.Method == http.MethodOptions && r.Header.Get("Access-Control-Request-Method") != ""
	// Joined as a browser reads it, so a repeated header matches nothing.
	allowed := strings.Join(resp.Values("Access-Control-Allow-Origin"), ", ")
	// A preflight does not say whether the request will carry credentials, which
	// "*" would not allow, so "*" passes.
	switch {
	case preflight && allowed != "*" && allowed != raw:
		problem := "without Access-Control-Allow-Origin"
		if allowed != "" {
			problem = "with an Access-Control-Allow-Origin that does not allow this origin"
		}
		hint = fmt.Sprintf("preflight answered %d %s, so a browser blocks the request; allow this origin in the service (this worktree's are in ARBOVEIL_ALLOWED_ORIGINS)", status, problem)
	case status == http.StatusForbidden || status == http.StatusMethodNotAllowed:
		hint = fmt.Sprintf("cross-origin request answered %d; check the service's CORS and trusted-origin settings (this worktree's origins are in ARBOVEIL_ALLOWED_ORIGINS)", status)
	default:
		return "", ""
	}
	return s.masker.Scrub(bareOrigin(raw)), hint
}

// bareOrigin keeps only scheme://host of a client-sent Origin, which may carry
// credentials, a path or a query that a real origin never has.
func bareOrigin(raw string) string {
	if raw == "null" {
		return raw
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return "[REDACTED]"
	}
	return u.Scheme + "://" + u.Host
}
