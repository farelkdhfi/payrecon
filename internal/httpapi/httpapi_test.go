package httpapi

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/farelkdhfi/payrecon/internal/logging"
	"github.com/farelkdhfi/payrecon/internal/testdb"
)

type pingFunc func(context.Context) error

func (f pingFunc) Ping(ctx context.Context) error { return f(ctx) }

func get(t *testing.T, h http.Handler, target string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, target, nil))
	return rec
}

func TestHealthEndpointsWithBrokenDatabase(t *testing.T) {
	broken := pingFunc(func(context.Context) error { return errors.New("db down") })
	h := NewRouter(slog.New(slog.DiscardHandler), broken, nil, "")

	if got := get(t, h, "/healthz").Code; got != http.StatusOK {
		t.Errorf("/healthz = %d, want 200", got)
	}
	rec := get(t, h, "/readyz")
	if rec.Code != http.StatusServiceUnavailable {
		t.Errorf("/readyz = %d, want 503", rec.Code)
	}
	if strings.Contains(rec.Body.String(), "db down") {
		t.Error("/readyz exposes the internal error")
	}
}

func TestReadyzWithPostgres(t *testing.T) {
	pool := testdb.New(t)
	h := NewRouter(slog.New(slog.DiscardHandler), pool, nil, "")

	if got := get(t, h, "/readyz").Code; got != http.StatusOK {
		t.Errorf("/readyz = %d, want 200", got)
	}
	pool.Close()
	if got := get(t, h, "/readyz").Code; got != http.StatusServiceUnavailable {
		t.Errorf("/readyz after closing the pool = %d, want 503", got)
	}
}

func TestRequestLogHidesQueryValues(t *testing.T) {
	var buf bytes.Buffer
	h := NewRouter(logging.New(&buf, slog.LevelInfo), pingFunc(func(context.Context) error { return nil }), nil, "")

	get(t, h, "/healthz?token=leak")

	if out := buf.String(); strings.Contains(out, "leak") || !strings.Contains(out, "/healthz") {
		t.Errorf("unexpected log: %s", out)
	}
}

func TestPanicBecomesInternalError(t *testing.T) {
	r := gin.New()
	r.Use(recoverPanics(slog.New(slog.DiscardHandler)))
	r.GET("/", func(*gin.Context) { panic("boom") })

	rec := get(t, r, "/")
	if rec.Code != http.StatusInternalServerError || strings.Contains(rec.Body.String(), "boom") {
		t.Errorf("got %d %s", rec.Code, rec.Body)
	}
}

// startServer runs Serve with a handler that blocks until release is closed.
func startServer(t *testing.T, timeout time.Duration) (url string, started, release chan struct{}, stop func(), done chan error) {
	t.Helper()
	ln, err := new(net.ListenConfig).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	started, release, done = make(chan struct{}), make(chan struct{}), make(chan error, 1)
	h := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		close(started)
		<-release
		_, _ = io.WriteString(w, "finished")
	})
	ctx, cancel := context.WithCancel(t.Context())
	go func() { done <- Serve(ctx, slog.New(slog.DiscardHandler), ln, h, timeout) }()
	return "http://" + ln.Addr().String(), started, release, cancel, done
}

func fetch(ctx context.Context, url string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return "", err
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", err
	}
	defer func() { _ = res.Body.Close() }()
	body, err := io.ReadAll(res.Body)
	return string(body), err
}

func TestServeFinishesRunningRequests(t *testing.T) {
	url, started, release, stop, done := startServer(t, 5*time.Second)

	body := make(chan string, 1)
	go func() {
		got, err := fetch(t.Context(), url)
		if err != nil {
			got = err.Error()
		}
		body <- got
	}()
	<-started
	stop()

	select {
	case err := <-done:
		t.Fatalf("server stopped while a request was running: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	close(release)

	if got := <-body; got != "finished" {
		t.Errorf("response = %q, want %q", got, "finished")
	}
	if err := <-done; err != nil {
		t.Errorf("Serve returned %v", err)
	}
}

func TestServeGivesUpAfterTimeout(t *testing.T) {
	url, started, release, stop, done := startServer(t, 50*time.Millisecond)
	defer close(release)

	go func() { _, _ = fetch(t.Context(), url) }()
	<-started
	stop()

	select {
	case err := <-done:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("got %v, want a deadline error", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Serve did not stop")
	}
}
