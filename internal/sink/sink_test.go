package sink

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/niks0501/arboveil/internal/redact"
)

const (
	querySecret = "opaque_webhook_token_9f3a"
	pathSecret  = "registered-path-secret-77"
)

func postWebhook(t *testing.T, m *Manager, target string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, target, strings.NewReader(`{"ok":1}`))
	rec := httptest.NewRecorder()
	m.ServeHTTP("wt", "wt-slug", "proj", rec, req)
	return rec
}

func TestWebhookRequestURLSecretsNeverLeak(t *testing.T) {
	masker := redact.NewMasker()
	masker.Add(pathSecret)
	m := NewManager(masker)

	rec := postWebhook(t, m, "/webhook/"+pathSecret+"/events?token="+querySecret+"&page=2")
	if rec.Code != http.StatusAccepted {
		t.Fatalf("status = %d, want 202", rec.Code)
	}

	var resp map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	surfaces := map[string]string{"capture response": rec.Body.String()}

	msgs := m.ReadMessages("wt")
	if len(msgs) != 1 {
		t.Fatalf("messages = %d, want 1", len(msgs))
	}
	raw, _ := json.Marshal(msgs)
	surfaces["ReadMessages JSON"] = string(raw)

	for _, p := range []string{"/api/messages", "/"} {
		r := httptest.NewRecorder()
		m.ServeHTTP("wt", "wt-slug", "proj", r, httptest.NewRequest(http.MethodGet, p, nil))
		surfaces["GET "+p] = r.Body.String()
	}

	for name, out := range surfaces {
		for _, secret := range []string{querySecret, pathSecret} {
			if strings.Contains(out, secret) {
				t.Errorf("%s leaked %q: %s", name, secret, out)
			}
		}
	}
	if !strings.Contains(surfaces["capture response"], "[REDACTED]") {
		t.Errorf("capture response lacks redaction marker: %s", rec.Body.String())
	}
	if !strings.HasPrefix(msgs[0].Path, "/webhook/[REDACTED]/events?token=[REDACTED]") {
		t.Errorf("unexpected scrubbed path: %q", msgs[0].Path)
	}
}

func TestReadMessagesScrubsSecretsRegisteredAfterCapture(t *testing.T) {
	masker := redact.NewMasker()
	m := NewManager(masker)
	postWebhook(t, m, "/hook/late-secret-abc/x")
	masker.Add("late-secret-abc")

	for _, msg := range m.ReadMessages("wt") {
		if strings.Contains(msg.Path, "late-secret-abc") {
			t.Fatalf("path leaked late-registered secret: %q", msg.Path)
		}
	}
}

func TestAppendMessageScrubsPath(t *testing.T) {
	m := NewManager(nil)
	m.appendMessage("wt", Message{Kind: "webhook", Path: "/capture?secret=" + querySecret})
	msgs := m.ReadMessages("wt")
	if len(msgs) != 1 || strings.Contains(msgs[0].Path, querySecret) {
		t.Fatalf("path not scrubbed: %+v", msgs)
	}
}
