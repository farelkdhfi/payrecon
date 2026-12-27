package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/farelkdhfi/payrecon/internal/fakemayar"
	"github.com/farelkdhfi/payrecon/internal/testdb"
)

func TestRunRejectsBadCommands(t *testing.T) {
	for _, args := range [][]string{nil, {"nope"}, {"serve", "extra"}, {"create-client", "name"}} {
		err := run(t.Context(), args, func(string) string { return "" }, io.Discard)
		if err == nil || !strings.HasPrefix(err.Error(), "usage:") {
			t.Errorf("run(%q) = %v, want usage", args, err)
		}
	}
}

// syncBuffer lets the test read logs while the service writes them.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// TestWholeService runs the real commands. A payment is created, paid at the
// fake Mayar server, and reported to the client.
func TestWholeService(t *testing.T) {
	fake := fakemayar.New("mayar-key")
	mayarServer := httptest.NewServer(fake)
	defer mayarServer.Close()

	events := make(chan string, 1)
	client := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		var e struct{ Type string }
		_ = json.NewDecoder(r.Body).Decode(&e)
		events <- e.Type
	}))
	defer client.Close()

	const token = "webhook-token-0123456789-0123456789"
	env := map[string]string{
		"DATABASE_URL":         testdb.New(t).Config().ConnString(),
		"HTTP_ADDR":            "127.0.0.1:0",
		"MAYAR_BASE_URL":       mayarServer.URL,
		"MAYAR_API_KEY":        "mayar-key",
		"MAYAR_WEBHOOK_TOKEN":  token,
		"CALLBACK_SIGNING_KEY": "signing-key-0123456789-0123456789",
	}
	getenv := func(name string) string { return env[name] }

	if err := run(t.Context(), []string{"migrate"}, getenv, io.Discard); err != nil {
		t.Fatal(err)
	}
	var out syncBuffer
	if err := run(t.Context(), []string{"create-client", "test", client.URL}, getenv, &out); err != nil {
		t.Fatal(err)
	}
	apiKey := submatch(t, `api_key: (\S+)`, out.String())

	var logs syncBuffer
	ctx, stop := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- run(ctx, []string{"serve"}, getenv, &logs) }()
	deadline := time.Now().Add(10 * time.Second)
	for !strings.Contains(logs.String(), "listening") {
		if time.Now().After(deadline) {
			t.Fatalf("service did not start: %s", logs.String())
		}
		time.Sleep(10 * time.Millisecond)
	}
	base := "http://" + submatch(t, `"addr":"([^"]+)"`, logs.String())

	err := post(t.Context(), base+"/v1/payments", apiKey, `{
		"reference": "order-1", "amount_idr": 17999, "description": "Plus plan",
		"customer": {"name": "Test", "email": "private@example.com", "mobile": "081234567890"}
	}`)
	if err != nil {
		t.Fatal(err)
	}
	inv, _ := fake.Pay(fake.Invoices()[0].ID)
	if err := post(t.Context(), base+"/webhooks/mayar?token="+token, "", string(fakemayar.WebhookPayload(inv))); err != nil {
		t.Fatal(err)
	}

	select {
	case got := <-events:
		if got != "payment.paid" {
			t.Errorf("client got %s, want payment.paid", got)
		}
	case <-time.After(20 * time.Second):
		t.Fatalf("client got no event: %s", logs.String())
	}

	stop()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("serve returned %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("service did not stop")
	}
	for _, secret := range []string{apiKey, token, "mayar-key", "signing-key", "private@example.com", "081234567890"} {
		if strings.Contains(logs.String(), secret) {
			t.Errorf("logs contain %q", secret)
		}
	}
}

func post(ctx context.Context, url, apiKey, body string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, strings.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Idempotency-Key", "key-1")
	if apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+apiKey)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	data, err := io.ReadAll(res.Body)
	if res.StatusCode >= 300 {
		err = errors.Join(err, fmt.Errorf("status %d: %s", res.StatusCode, data))
	}
	return errors.Join(err, res.Body.Close())
}

func submatch(t *testing.T, pattern, s string) string {
	t.Helper()
	m := regexp.MustCompile(pattern).FindStringSubmatch(s)
	if m == nil {
		t.Fatalf("%q does not match %s", s, pattern)
	}
	return m[1]
}
