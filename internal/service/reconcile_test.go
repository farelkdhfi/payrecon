package service_test

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/farelkdhfi/payrecon/internal/fakemayar"
	"github.com/farelkdhfi/payrecon/internal/logging"
	"github.com/farelkdhfi/payrecon/internal/mayar"
	"github.com/farelkdhfi/payrecon/internal/payment"
	"github.com/farelkdhfi/payrecon/internal/service"
	"github.com/farelkdhfi/payrecon/internal/store"
	"github.com/farelkdhfi/payrecon/internal/testdb"
)

type env struct {
	*testing.T
	svc    *service.Service
	pool   *pgxpool.Pool
	fake   *fakemayar.Server
	client store.APIClient
	secret logging.Secret
}

func newEnv(t *testing.T) *env {
	t.Helper()
	fake := fakemayar.New("key")
	srv := httptest.NewServer(fake)
	t.Cleanup(srv.Close)
	pool := testdb.NewMigrated(t)
	svc := service.New(pool, mayar.NewClient(srv.URL, "key", 300*time.Millisecond), "signing-key", slog.New(slog.DiscardHandler))
	client, credentials, err := svc.CreateClient(t.Context(), "duonear", "https://client.example/hook")
	if err != nil {
		t.Fatal(err)
	}
	return &env{T: t, svc: svc, pool: pool, fake: fake, client: client, secret: credentials.SigningSecret}
}

func (e *env) create(reference string) store.Payment {
	e.Helper()
	p, _, err := e.svc.CreatePayment(e.Context(), e.client.ID, reference, payment.Request{
		Reference: reference, AmountIDR: 17999, Description: "Plus plan",
		Customer: payment.Customer{Name: "Test", Email: "test@example.com", Mobile: "081234567890"},
	})
	if err != nil {
		e.Fatal(err)
	}
	return p
}

func (e *env) exec(sql string, args ...any) {
	e.Helper()
	if _, err := e.pool.Exec(e.Context(), sql, args...); err != nil {
		e.Fatalf("%s: %v", sql, err)
	}
}

func query[T any](e *env, sql string, args ...any) T {
	e.Helper()
	var v T
	if err := e.pool.QueryRow(e.Context(), sql, args...).Scan(&v); err != nil {
		e.Fatalf("%s: %v", sql, err)
	}
	return v
}

func (e *env) invoice(p store.Payment, status string) fakemayar.Invoice {
	e.Helper()
	inv, ok := e.fake.Update(p.ID.String(), func(inv *fakemayar.Invoice) { inv.Status = status })
	if !ok {
		e.Fatalf("payment %s has no invoice", p.ID)
	}
	return inv
}

func (e *env) sendWebhook(payload []byte) {
	e.Helper()
	if _, err := e.svc.SaveWebhook(e.Context(), payload); err != nil {
		e.Fatal(err)
	}
}

// processWebhooks handles every stored webhook that can still be retried,
// without waiting for its backoff.
func (e *env) processWebhooks() {
	e.Helper()
	e.exec("UPDATE webhook_events SET next_attempt_at = now() WHERE next_attempt_at IS NOT NULL")
	e.drain(e.svc.ProcessNextWebhook)
}

// checkPayments does the same for payments.
func (e *env) checkPayments() {
	e.Helper()
	e.exec("UPDATE payments SET next_check_at = now() WHERE next_check_at IS NOT NULL")
	e.drain(e.svc.CheckNextPayment)
}

func (e *env) drain(next func(context.Context) (bool, error)) {
	e.Helper()
	for {
		worked, err := next(e.Context())
		if err != nil {
			e.Fatal(err)
		}
		if !worked {
			return
		}
	}
}

func (e *env) assertStatus(p store.Payment, status payment.Status, reason string) {
	e.Helper()
	got := e.get(p)
	if got.Status != string(status) || got.StatusReason == nil || *got.StatusReason != reason {
		e.Errorf("payment is %s (%v), want %s (%s)", got.Status, deref(got.StatusReason), status, reason)
	}
}

func (e *env) get(p store.Payment) store.Payment {
	e.Helper()
	got, err := e.svc.GetPayment(e.Context(), e.client.ID, p.ID)
	if err != nil {
		e.Fatal(err)
	}
	return got
}

func (e *env) assertWebhook(status string, retried bool) {
	e.Helper()
	got := query[string](e, "SELECT status FROM webhook_events")
	queued := query[bool](e, "SELECT next_attempt_at IS NOT NULL FROM webhook_events")
	if got != status || queued != retried {
		e.Errorf("webhook is %s (queued: %v), want %s (queued: %v)", got, queued, status, retried)
	}
}

func deref(s *string) string {
	if s == nil {
		return "<nil>"
	}
	return *s
}

func TestWebhookSettlesPayment(t *testing.T) {
	e := newEnv(t)
	p := e.create("order-1")
	e.sendWebhook(fakemayar.WebhookPayload(e.invoice(p, "paid")))
	e.processWebhooks()

	e.assertStatus(p, payment.StatusPaid, payment.ReasonVerified)
	e.assertWebhook("processed", false)
	if got := e.get(p); got.PaidAmountIdr == nil || *got.PaidAmountIdr != 17999 || got.PaidAt == nil {
		t.Errorf("incomplete paid payment: %+v", got)
	}
	if !query[bool](e, "SELECT webhook_event_id IS NOT NULL FROM payment_status_history WHERE to_status = 'paid'") {
		t.Error("history does not name the webhook")
	}
}

func TestWebhookIsNotTrusted(t *testing.T) {
	e := newEnv(t)
	p := e.create("order-1")
	// The webhook says paid, but Mayar's API does not confirm it yet.
	e.sendWebhook(fakemayar.WebhookPayload(e.invoice(p, "unpaid")))
	e.processWebhooks()
	e.assertStatus(p, payment.StatusPending, "invoice_created")
	e.assertWebhook("received", true)

	e.invoice(p, "paid")
	e.processWebhooks()
	e.assertStatus(p, payment.StatusPaid, payment.ReasonVerified)
	e.assertWebhook("processed", false)
}

func TestUnconfirmedWebhookGivesUp(t *testing.T) {
	e := newEnv(t)
	p := e.create("order-1")
	e.sendWebhook(fakemayar.WebhookPayload(e.invoice(p, "unpaid")))
	for range 10 {
		e.assertWebhook("received", true)
		e.processWebhooks()
	}
	e.assertWebhook("failed", false)

	// The regular check still finds the payment later.
	e.invoice(p, "paid")
	e.checkPayments()
	e.assertStatus(p, payment.StatusPaid, payment.ReasonVerified)
}

func TestConcurrentDuplicateWebhooksSettleOnce(t *testing.T) {
	e := newEnv(t)
	p := e.create("order-1")
	payload := fakemayar.WebhookPayload(e.invoice(p, "paid"))
	reformatted := append([]byte("\n"), payload...) // Another hash for the same payment.
	e.exec("UPDATE payments SET next_check_at = now()")

	const copies = 20
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range copies {
		wg.Go(func() {
			<-start
			body := payload
			if i%2 == 1 {
				body = reformatted
			}
			if _, err := e.svc.SaveWebhook(t.Context(), body); err != nil {
				t.Error(err)
			}
			if _, err := e.svc.ProcessNextWebhook(t.Context()); err != nil {
				t.Error(err)
			}
			if _, err := e.svc.CheckNextPayment(t.Context()); err != nil {
				t.Error(err)
			}
		})
	}
	close(start)
	wg.Wait()
	e.processWebhooks()

	e.assertStatus(p, payment.StatusPaid, payment.ReasonVerified)
	if n := query[int](e, "SELECT count(*) FROM payment_status_history WHERE to_status = 'paid'"); n != 1 {
		t.Errorf("settled %d times, want 1", n)
	}
	if n := query[int](e, "SELECT count(*) FROM webhook_events"); n != 2 {
		t.Errorf("stored %d webhooks, want 2", n)
	}
	if n := query[int](e, "SELECT sum(delivery_count) FROM webhook_events"); n != copies {
		t.Errorf("counted %d deliveries, want %d", n, copies)
	}
}

func TestUnmatchedWebhookIsKept(t *testing.T) {
	e := newEnv(t)
	e.sendWebhook(fakemayar.WebhookPayload(fakemayar.Invoice{ID: "unknown", TransactionID: "unknown"}))
	for range 10 {
		e.processWebhooks()
	}
	e.assertWebhook("unmatched", false)
	if got := query[string](e, "SELECT last_error FROM webhook_events"); got != "no_matching_payment" {
		t.Errorf("last_error = %s", got)
	}
}

func TestOtherWebhooks(t *testing.T) {
	for payload, status := range map[string]string{
		`{"event": "payment.reminder", "data": {}}`: "ignored",
		`not json`: "failed",
	} {
		e := newEnv(t)
		e.sendWebhook([]byte(payload))
		e.processWebhooks()
		e.assertWebhook(status, false)
	}
}

func TestWorkerFindsLatePayment(t *testing.T) {
	e := newEnv(t)
	p := e.create("order-1")
	e.checkPayments()
	e.assertStatus(p, payment.StatusPending, "invoice_created")

	e.invoice(p, "paid") // No webhook arrives.
	e.checkPayments()
	e.assertStatus(p, payment.StatusPaid, payment.ReasonVerified)
}

func TestLostInvoiceIsRecovered(t *testing.T) {
	for name, mode := range map[string]fakemayar.CreateMode{
		"timeout": fakemayar.CreateThenHang, "server error": fakemayar.CreateThenError,
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			e.fake.SetCreateMode(mode)
			p := e.create("order-1")
			e.assertStatus(p, payment.StatusInvoiceUnknown, "no_clear_answer_from_mayar")

			e.checkPayments()
			e.assertStatus(p, payment.StatusPending, payment.ReasonInvoiceFound)
			got := e.get(p)
			if got.PaymentUrl == nil || deref(got.MayarInvoiceID) != e.fake.Invoices()[0].ID {
				t.Errorf("recovered payment is incomplete: %+v", got)
			}
			if calls, _ := e.fake.Calls(); calls != 1 {
				t.Errorf("sent %d create requests, want 1", calls)
			}
		})
	}
}

func TestMissingInvoiceFailsOnlyAfterSearching(t *testing.T) {
	e := newEnv(t)
	e.fake.SetCreateMode(fakemayar.HangWithoutCreating)
	p := e.create("order-1")
	e.checkPayments()
	e.assertStatus(p, payment.StatusInvoiceUnknown, "no_clear_answer_from_mayar")

	// While Mayar is down, time alone must not turn the payment into a failure.
	e.exec("UPDATE payments SET created_at = now() - interval '1 hour'")
	e.fake.SetReadStatus(http.StatusInternalServerError)
	e.checkPayments()
	e.assertStatus(p, payment.StatusInvoiceUnknown, "no_clear_answer_from_mayar")

	e.fake.SetReadStatus(0)
	e.checkPayments()
	e.assertStatus(p, payment.StatusFailed, "invoice_not_found")
}

func TestInconclusiveSearchNeedsReview(t *testing.T) {
	e := newEnv(t)
	e.fake.SetCreateMode(fakemayar.CreateThenHang)
	p := e.create("order-1")
	e.fake.Update(p.ID.String(), func(inv *fakemayar.Invoice) { inv.ExtraData = nil })
	e.exec("UPDATE payments SET created_at = now() - interval '1 hour'")
	e.checkPayments()
	e.assertStatus(p, payment.StatusNeedsReview, "invoice_search_inconclusive")
}

func TestCrashDuringCreateIsRecovered(t *testing.T) {
	e := newEnv(t)
	p := e.create("order-1")
	// The state after a crash between Mayar's answer and saving it.
	e.exec(`UPDATE payments SET status = 'creating', mayar_invoice_id = NULL, mayar_transaction_id = NULL,
		payment_url = NULL, created_at = now() - interval '3 minutes'`)
	e.checkPayments()
	e.assertStatus(p, payment.StatusPending, payment.ReasonInvoiceFound)
}

func TestMoneyAfterExpiryIsNotLost(t *testing.T) {
	for _, viaWebhook := range []bool{true, false} {
		e := newEnv(t)
		p := e.create("order-1")
		e.exec("UPDATE payments SET expires_at = now() - interval '10 minutes'")
		e.checkPayments()
		e.assertStatus(p, payment.StatusExpired, payment.ReasonDeadlinePassed)

		inv := e.invoice(p, "paid")
		if viaWebhook {
			e.sendWebhook(fakemayar.WebhookPayload(inv))
			e.processWebhooks()
		} else {
			e.checkPayments()
		}
		e.assertStatus(p, payment.StatusPaid, payment.ReasonVerified)
	}
}

func TestExpiredPaymentIsNotCheckedForever(t *testing.T) {
	e := newEnv(t)
	e.create("order-1")
	e.exec("UPDATE payments SET expires_at = now() - interval '2 days'")
	e.checkPayments()
	if query[bool](e, "SELECT next_check_at IS NOT NULL FROM payments") {
		t.Error("an old expired payment is still scheduled")
	}
}

func TestLowAmountNeedsReview(t *testing.T) {
	e := newEnv(t)
	p := e.create("order-1")
	e.fake.Update(p.ID.String(), func(inv *fakemayar.Invoice) { inv.Status, inv.Amount = "paid", 1000 })
	e.checkPayments()
	e.assertStatus(p, payment.StatusNeedsReview, payment.ReasonAmountTooLow)
}

func TestRateLimitPausesBackgroundReads(t *testing.T) {
	e := newEnv(t)
	first, second := e.create("order-1"), e.create("order-2")
	e.fake.SetReadStatus(http.StatusTooManyRequests)
	e.checkPayments()

	if _, reads := e.fake.Calls(); reads != 1 {
		t.Errorf("sent %d reads while rate limited, want 1", reads)
	}
	for _, p := range []store.Payment{first, second} {
		got := e.get(p)
		if got.Status != string(payment.StatusPending) {
			t.Errorf("payment is %s, want pending", got.Status)
		}
		// The fake server sends Retry-After: 30.
		if wait := time.Until(*got.NextCheckAt); wait < 20*time.Second || wait > 31*time.Second {
			t.Errorf("next check in %s, want about 30s", wait)
		}
	}
}

func TestWorkersClaimDifferentPayments(t *testing.T) {
	e := newEnv(t)
	const payments = 5
	for range payments {
		e.create(uuid.NewString())
	}
	e.exec("UPDATE payments SET next_check_at = now()")

	var wg sync.WaitGroup
	for range payments {
		wg.Go(func() {
			if worked, err := e.svc.CheckNextPayment(t.Context()); err != nil || !worked {
				t.Errorf("worked = %v, error = %v", worked, err)
			}
		})
	}
	wg.Wait()
	if _, reads := e.fake.Calls(); reads != payments {
		t.Errorf("sent %d reads for %d payments", reads, payments)
	}
}
