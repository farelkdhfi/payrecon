package httpapi

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/farelkdhfi/payrecon/internal/service"
	"github.com/farelkdhfi/payrecon/internal/testdb"
)

const validBody = `{
	"reference": "order-1",
	"amount_idr": 17999,
	"description": "Plus plan, 30 days",
	"customer": {"name": "Test", "email": "test@example.com", "mobile": "081234567890"}
}`

type testAPI struct {
	http.Handler
	pool *pgxpool.Pool
	svc  *service.Service
	key  string
}

func newTestAPI(t *testing.T) *testAPI {
	t.Helper()
	log := slog.New(slog.DiscardHandler)
	pool := testdb.NewMigrated(t)
	svc := service.New(pool, log)
	api := &testAPI{Handler: NewRouter(log, pool, svc), pool: pool, svc: svc}
	api.key = api.newClient(t, "duonear")
	return api
}

func (a *testAPI) newClient(t *testing.T, name string) string {
	t.Helper()
	_, key, err := a.svc.CreateClient(t.Context(), name, "https://client.example/hook")
	if err != nil {
		t.Fatal(err)
	}
	return key
}

func (a *testAPI) do(t *testing.T, method, path, apiKey, idempotencyKey, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), method, path, strings.NewReader(body))
	if apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+apiKey)
	}
	if idempotencyKey != "" {
		req.Header.Set("Idempotency-Key", idempotencyKey)
	}
	rec := httptest.NewRecorder()
	a.ServeHTTP(rec, req)
	return rec
}

func (a *testAPI) create(t *testing.T, idempotencyKey, body string) *httptest.ResponseRecorder {
	t.Helper()
	return a.do(t, http.MethodPost, "/v1/payments", a.key, idempotencyKey, body)
}

func (a *testAPI) count(t *testing.T, table string) int {
	t.Helper()
	var n int
	if err := a.pool.QueryRow(t.Context(), "SELECT count(*) FROM "+table).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func decode[T any](t *testing.T, rec *httptest.ResponseRecorder) T {
	t.Helper()
	var v T
	if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil {
		t.Fatalf("decode %q: %v", rec.Body, err)
	}
	return v
}

func assertError(t *testing.T, rec *httptest.ResponseRecorder, status int, code string) {
	t.Helper()
	if got := decode[errorResponse](t, rec).Error.Code; rec.Code != status || got != code {
		t.Errorf("got %d %s, want %d %s", rec.Code, got, status, code)
	}
}

func TestCreateAndGetPayment(t *testing.T) {
	api := newTestAPI(t)

	rec := api.create(t, "key-1", validBody)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create = %d %s", rec.Code, rec.Body)
	}
	created := decode[paymentResponse](t, rec)
	if created.Reference != "order-1" || created.AmountIDR != 17999 {
		t.Errorf("unexpected payment: %+v", created)
	}

	rec = api.do(t, http.MethodGet, "/v1/payments/"+created.ID.String(), api.key, "", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("get = %d %s", rec.Code, rec.Body)
	}
	if got := decode[paymentResponse](t, rec); got.ID != created.ID {
		t.Errorf("got payment %s, want %s", got.ID, created.ID)
	}
}

func TestPaymentsRequireAPIKey(t *testing.T) {
	api := newTestAPI(t)
	for _, key := range []string{"", "prk_wrong"} {
		assertError(t, api.do(t, http.MethodPost, "/v1/payments", key, "key-1", validBody), http.StatusUnauthorized, "unauthorized")
		assertError(t, api.do(t, http.MethodGet, "/v1/payments/"+uuid.NewString(), key, "", ""), http.StatusUnauthorized, "unauthorized")
	}
	if n := api.count(t, "payments"); n != 0 {
		t.Errorf("stored %d payments without authentication", n)
	}
}

func TestClientsCannotSeeEachOther(t *testing.T) {
	api := newTestAPI(t)
	other := api.newClient(t, "other")
	created := decode[paymentResponse](t, api.create(t, "key-1", validBody))

	rec := api.do(t, http.MethodGet, "/v1/payments/"+created.ID.String(), other, "", "")
	assertError(t, rec, http.StatusNotFound, "not_found")

	// Keys and references are separate for every client.
	if rec := api.do(t, http.MethodPost, "/v1/payments", other, "key-1", validBody); rec.Code != http.StatusCreated {
		t.Errorf("other client's create = %d %s", rec.Code, rec.Body)
	}
}

func TestIdempotency(t *testing.T) {
	api := newTestAPI(t)
	first := decode[paymentResponse](t, api.create(t, "key-1", validBody))

	var fields map[string]any
	if err := json.Unmarshal([]byte(validBody), &fields); err != nil {
		t.Fatal(err)
	}
	reordered, err := json.Marshal(fields) // Sorted keys and no whitespace.
	if err != nil {
		t.Fatal(err)
	}
	rec := api.create(t, "key-1", string(reordered))
	if rec.Code != http.StatusCreated || rec.Header().Get("Idempotency-Replayed") != "true" {
		t.Errorf("retry = %d, replayed = %q", rec.Code, rec.Header().Get("Idempotency-Replayed"))
	}
	if got := decode[paymentResponse](t, rec); got.ID != first.ID {
		t.Errorf("retry returned payment %s, want %s", got.ID, first.ID)
	}

	changed := strings.Replace(validBody, "17999", "18000", 1)
	assertError(t, api.create(t, "key-1", changed), http.StatusConflict, "idempotency_key_reused")
	assertError(t, api.create(t, "key-2", validBody), http.StatusConflict, "reference_exists")
	if n := api.count(t, "payments"); n != 1 {
		t.Errorf("stored %d payments, want 1", n)
	}
}

func TestConcurrentCreatesMakeOnePayment(t *testing.T) {
	api := newTestAPI(t)

	const workers = 20
	recs := make([]*httptest.ResponseRecorder, workers)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range workers {
		wg.Go(func() {
			<-start
			recs[i] = api.create(t, "same-key", validBody)
		})
	}
	close(start)
	wg.Wait()

	ids := map[uuid.UUID]bool{}
	fresh := 0
	for _, rec := range recs {
		if rec.Code != http.StatusCreated {
			t.Fatalf("create = %d %s", rec.Code, rec.Body)
		}
		ids[decode[paymentResponse](t, rec).ID] = true
		if rec.Header().Get("Idempotency-Replayed") == "" {
			fresh++
		}
	}
	if len(ids) != 1 || fresh != 1 {
		t.Errorf("got %d payment IDs and %d fresh responses, want 1 of each", len(ids), fresh)
	}
	if p, h := api.count(t, "payments"), api.count(t, "payment_status_history"); p != 1 || h != 1 {
		t.Errorf("stored %d payments and %d history rows, want 1 of each", p, h)
	}
}

func TestCreateRejectsBadRequests(t *testing.T) {
	api := newTestAPI(t)
	tests := []struct {
		name, key, body string
		status          int
		code            string
	}{
		{"no idempotency key", "", validBody, http.StatusBadRequest, "invalid_idempotency_key"},
		{"long idempotency key", strings.Repeat("k", 256), validBody, http.StatusBadRequest, "invalid_idempotency_key"},
		{"not JSON", "k", "nope", http.StatusBadRequest, "invalid_json"},
		{"unknown field", "k", `{"amount": 1}`, http.StatusBadRequest, "invalid_json"},
		{"fractional amount", "k", strings.Replace(validBody, "17999", "17999.5", 1), http.StatusBadRequest, "invalid_json"},
		{"two JSON values", "k", validBody + `{}`, http.StatusBadRequest, "invalid_json"},
		{"too large", "k", `{"reference":"` + strings.Repeat("x", maxPaymentBody) + `"}`, http.StatusRequestEntityTooLarge, "body_too_large"},
		{"invalid field", "k", strings.Replace(validBody, "17999", "0", 1), http.StatusUnprocessableEntity, "invalid_request"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assertError(t, api.create(t, tt.key, tt.body), tt.status, tt.code)
		})
	}
	if n := api.count(t, "payments"); n != 0 {
		t.Errorf("stored %d payments from bad requests", n)
	}
}

func TestAPIKeyIsNotStored(t *testing.T) {
	api := newTestAPI(t)
	var row string
	if err := api.pool.QueryRow(t.Context(), "SELECT row_to_json(c)::text FROM api_clients c").Scan(&row); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(row, api.key) {
		t.Error("the API key is stored in plain text")
	}
}
