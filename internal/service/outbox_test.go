package service_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/farelkdhfi/payrecon/internal/auth"
	"github.com/farelkdhfi/payrecon/internal/fakemayar"
	"github.com/farelkdhfi/payrecon/internal/store"
)

type delivery struct {
	header http.Header
	body   []byte
}

// receiver plays the client that gets events.
type receiver struct {
	mu         sync.Mutex
	status     int
	deliveries []delivery
}

func (e *env) newReceiver() *receiver {
	e.Helper()
	r := &receiver{status: http.StatusOK}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		body, _ := io.ReadAll(req.Body)
		r.mu.Lock()
		defer r.mu.Unlock()
		r.deliveries = append(r.deliveries, delivery{req.Header, body})
		w.Header().Set("Location", "/elsewhere")
		w.WriteHeader(r.status)
	}))
	e.Cleanup(srv.Close)
	e.exec("UPDATE api_clients SET callback_url = $1", srv.URL)
	return r
}

func (r *receiver) answer(status int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.status = status
}

func (r *receiver) all() []delivery {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]delivery(nil), r.deliveries...)
}

func (e *env) deliverEvents() {
	e.Helper()
	e.exec("UPDATE outbox_events SET next_attempt_at = now()")
	e.drain(e.svc.DeliverNextEvent)
}

func (e *env) pay(p store.Payment) {
	e.Helper()
	e.sendWebhook(fakemayar.WebhookPayload(e.invoice(p, "paid")))
	e.processWebhooks()
}

func TestPaidEventIsSignedAndDelivered(t *testing.T) {
	e := newEnv(t)
	r := e.newReceiver()
	p := e.create("order-1")
	e.pay(p)
	e.deliverEvents()
	e.deliverEvents() // A delivered event is not sent again.

	got := r.all()
	if len(got) != 1 {
		t.Fatalf("got %d deliveries, want 1", len(got))
	}
	d := got[0]
	unix, err := strconv.ParseInt(d.header.Get("X-PayRecon-Timestamp"), 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	if want := auth.Sign(e.secret, time.Unix(unix, 0), d.body); d.header.Get("X-PayRecon-Signature") != want {
		t.Error("the signature does not match the client's secret")
	}

	var event struct {
		ID, Type string
		Data     map[string]any
	}
	if err := json.Unmarshal(d.body, &event); err != nil {
		t.Fatal(err)
	}
	if event.Type != "payment.paid" || event.ID == "" || event.ID != d.header.Get("X-PayRecon-Event-ID") {
		t.Errorf("unexpected event: %s", d.body)
	}
	if event.Data["reference"] != "order-1" || event.Data["paid_amount_idr"] != float64(17999) {
		t.Errorf("unexpected data: %v", event.Data)
	}
	if strings.Contains(string(d.body), "example.com") {
		t.Error("the event contains customer data")
	}
}

func TestFailedDeliveryIsRetriedWithTheSameID(t *testing.T) {
	e := newEnv(t)
	r := e.newReceiver()
	e.pay(e.create("order-1"))

	for _, status := range []int{http.StatusInternalServerError, http.StatusFound} {
		r.answer(status)
		e.deliverEvents()
	}
	if wait := query[float64](e, "SELECT extract(epoch FROM next_attempt_at - now()) FROM outbox_events"); wait < 15 {
		t.Errorf("second retry in %.0fs, want at least 15s", wait)
	}
	r.answer(http.StatusNoContent)
	e.deliverEvents()

	got := r.all()
	if len(got) != 3 {
		t.Fatalf("got %d deliveries, want 3", len(got))
	}
	for _, d := range got[1:] {
		if d.header.Get("X-PayRecon-Event-ID") != got[0].header.Get("X-PayRecon-Event-ID") {
			t.Error("the event ID changed between attempts")
		}
	}
	if status := query[string](e, "SELECT status FROM outbox_events"); status != "delivered" {
		t.Errorf("event is %s, want delivered", status)
	}
}

func TestDeadEventCanBeRetried(t *testing.T) {
	e := newEnv(t)
	r := e.newReceiver()
	r.answer(http.StatusInternalServerError)
	e.pay(e.create("order-1"))
	e.exec("UPDATE outbox_events SET attempts = 31")
	e.deliverEvents()
	e.deliverEvents() // A dead event is left alone.
	if status := query[string](e, "SELECT status FROM outbox_events"); status != "dead" || len(r.all()) != 1 {
		t.Fatalf("event is %s after %d deliveries, want dead after 1", status, len(r.all()))
	}

	r.answer(http.StatusOK)
	if n, err := e.svc.RetryDeadEvents(t.Context()); err != nil || n != 1 {
		t.Fatalf("queued %d events, error %v", n, err)
	}
	e.deliverEvents()
	if status := query[string](e, "SELECT status FROM outbox_events"); status != "delivered" {
		t.Errorf("event is %s, want delivered", status)
	}
}

func TestStatusAndEventAreSavedTogether(t *testing.T) {
	e := newEnv(t)
	p := e.create("order-1")
	e.invoice(p, "paid")
	e.exec("ALTER TABLE outbox_events ADD CONSTRAINT broken CHECK (event_type <> 'payment.paid')")

	e.checkPayments()
	if got := e.get(p); got.Status != "pending" {
		t.Errorf("payment is %s although its event was not saved", got.Status)
	}

	e.exec("ALTER TABLE outbox_events DROP CONSTRAINT broken")
	e.checkPayments()
	if got := e.get(p); got.Status != "paid" {
		t.Errorf("payment is %s, want paid", got.Status)
	}
	if n := query[int](e, "SELECT count(*) FROM outbox_events WHERE event_type = 'payment.paid'"); n != 1 {
		t.Errorf("queued %d paid events, want 1", n)
	}
}

func TestWhichChangesQueueEvents(t *testing.T) {
	e := newEnv(t)
	e.create("order-1")
	if n := query[int](e, "SELECT count(*) FROM outbox_events"); n != 0 {
		t.Errorf("a normal create queued %d events, want 0", n)
	}

	e.fake.SetCreateMode(fakemayar.CreateThenHang)
	lost := e.create("order-2")
	e.checkPayments()
	if got := query[string](e, "SELECT event_type FROM outbox_events WHERE payment_id = $1", lost.ID); got != "payment.pending" {
		t.Errorf("a recovered invoice queued %s, want payment.pending", got)
	}
}
