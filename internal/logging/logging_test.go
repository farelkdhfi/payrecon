package logging

import (
	"bytes"
	"fmt"
	"log/slog"
	"net/url"
	"strings"
	"testing"
)

func TestLoggerRedactsSensitiveAttributes(t *testing.T) {
	var buf bytes.Buffer
	log := New(&buf, slog.LevelInfo)

	log.With("token", "leak-1").Info("request",
		"Authorization", "leak-2",
		"X-API-Key", "leak-3",
		slog.Group("customer", "email", "leak-4", "mobile", "leak-5"),
		"config", struct{ DSN Secret }{"leak-6"},
		"payment_id", "pay-1",
	)

	out := buf.String()
	if strings.Contains(out, "leak-") {
		t.Errorf("log contains a sensitive value: %s", out)
	}
	if !strings.Contains(out, "pay-1") {
		t.Errorf("log lost a normal value: %s", out)
	}
}

func TestSafeURL(t *testing.T) {
	tests := map[string]string{
		"/healthz":                        "/healthz",
		"/webhooks/mayar?token=leak":      "/webhooks/mayar?token=REDACTED",
		"/webhooks/mayar?token=a&token=b": "/webhooks/mayar?token=REDACTED",
		"/webhooks/mayar?token=%zz":       "/webhooks/mayar?[REDACTED]",
	}
	for raw, want := range tests {
		u, err := url.Parse(raw)
		if err != nil {
			t.Fatalf("parse %q: %v", raw, err)
		}
		if got := SafeURL(u); got != want {
			t.Errorf("SafeURL(%q) = %q, want %q", raw, got, want)
		}
	}
}

func TestSecretHidesItself(t *testing.T) {
	s := Secret("leak")
	for _, verb := range []string{"%s", "%v", "%+v", "%#v", "%q"} {
		if out := fmt.Sprintf(verb, s); strings.Contains(out, "leak") {
			t.Errorf("%s printed the secret: %s", verb, out)
		}
	}
	if s.Reveal() != "leak" {
		t.Error("Reveal did not return the original value")
	}
}
