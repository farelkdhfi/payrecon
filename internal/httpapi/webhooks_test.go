package httpapi

import (
	"bytes"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/farelkdhfi/payrecon/internal/logging"
)

const webhookToken = "test-token/with+special=characters"

func (a *testAPI) webhook(t *testing.T, token, body string) int {
	t.Helper()
	return a.do(t, http.MethodPost, "/webhooks/mayar?token="+url.QueryEscape(token), "", "", body).Code
}

func TestWebhookRequiresToken(t *testing.T) {
	api := newTestAPI(t)
	for _, token := range []string{"", "wrong", webhookToken + "x"} {
		if got := api.webhook(t, token, `{}`); got != http.StatusUnauthorized {
			t.Errorf("token %q = %d, want 401", token, got)
		}
	}
	// A server without a configured token must refuse everything.
	open := &testAPI{Handler: NewRouter(slog.New(slog.DiscardHandler), api.pool, api.svc, "")}
	if got := open.webhook(t, "", `{}`); got != http.StatusUnauthorized {
		t.Errorf("unconfigured token = %d, want 401", got)
	}
	if n := api.count(t, "webhook_events"); n != 0 {
		t.Errorf("stored %d webhooks without a valid token", n)
	}
}

func TestWebhookStoresExactPayload(t *testing.T) {
	api := newTestAPI(t)
	for _, body := range []string{`{"event": "payment.received",  "data": {}}`, "not json \x00\xff"} {
		if got := api.webhook(t, webhookToken, body); got != http.StatusOK {
			t.Fatalf("webhook = %d, want 200", got)
		}
		var stored []byte
		err := api.pool.QueryRow(t.Context(), "SELECT payload FROM webhook_events ORDER BY received_at DESC LIMIT 1").Scan(&stored)
		if err != nil {
			t.Fatal(err)
		}
		if string(stored) != body {
			t.Errorf("stored %q, want %q", stored, body)
		}
	}
	if got := api.webhook(t, webhookToken, ""); got != http.StatusBadRequest {
		t.Errorf("empty body = %d, want 400", got)
	}
	if got := api.webhook(t, webhookToken, strings.Repeat("x", maxWebhookBody+1)); got != http.StatusRequestEntityTooLarge {
		t.Errorf("huge body = %d, want 413", got)
	}
}

func TestWebhookLogHasNoTokenOrPayload(t *testing.T) {
	api := newTestAPI(t)
	var buf bytes.Buffer
	api.Handler = NewRouter(logging.New(&buf, slog.LevelDebug), api.pool, api.svc, webhookToken)

	api.webhook(t, webhookToken, `{"data": {"customerEmail": "leak@example.com"}}`)

	out := buf.String()
	if strings.Contains(out, "test-token") || strings.Contains(out, "leak@example.com") {
		t.Errorf("log leaks data: %s", out)
	}
	if !strings.Contains(out, "webhook_event_id") {
		t.Errorf("log does not name the stored event: %s", out)
	}
}
