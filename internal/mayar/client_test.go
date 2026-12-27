package mayar_test

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/farelkdhfi/payrecon/internal/fakemayar"
	"github.com/farelkdhfi/payrecon/internal/mayar"
)

const email = "test@example.com"

func newClient(t *testing.T, h http.Handler) *mayar.Client {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return mayar.NewClient(srv.URL, "key", 200*time.Millisecond)
}

func newInvoice(paymentID string) mayar.NewInvoice {
	return mayar.NewInvoice{
		PaymentID: paymentID, Reference: "order", AmountIDR: 17999, Description: "Plus plan",
		Name: "Test", Email: email, Mobile: "081234567890", ExpiresAt: time.Now().Add(time.Hour),
	}
}

func search(paymentID string) mayar.Search {
	return mayar.Search{PaymentID: paymentID, Email: email, AmountIDR: 17999, CreatedAfter: time.Now().Add(-time.Minute)}
}

func TestCreateAndGetInvoice(t *testing.T) {
	fake := fakemayar.New("key")
	c := newClient(t, fake)

	created, err := c.CreateInvoice(t.Context(), newInvoice("pay-1"))
	if err != nil {
		t.Fatal(err)
	}
	got, err := c.GetInvoice(t.Context(), created.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got != created {
		t.Errorf("detail = %+v, want %+v", got, created)
	}

	fake.Update("pay-1", func(inv *fakemayar.Invoice) { inv.Status = "paid" })
	if got, err = c.GetInvoice(t.Context(), created.ID); err != nil || got.Status != mayar.InvoicePaid {
		t.Errorf("got status %q, error %v, want paid", got.Status, err)
	}
}

func TestCreateErrorsTellWhetherAnInvoiceMayExist(t *testing.T) {
	tests := []struct {
		name       string
		mode       fakemayar.CreateMode
		notCreated bool
	}{
		{"rate limited", fakemayar.CreateRateLimited, true},
		{"rejected", fakemayar.CreateRejected, true},
		{"timeout after creating", fakemayar.CreateThenHang, false},
		{"timeout without creating", fakemayar.HangWithoutCreating, false},
		{"server error", fakemayar.CreateThenError, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fake := fakemayar.New("key")
			fake.SetCreateMode(tt.mode)
			_, err := newClient(t, fake).CreateInvoice(t.Context(), newInvoice("pay-1"))
			if err == nil {
				t.Fatal("expected an error")
			}
			limited, isLimited := errors.AsType[*mayar.RateLimitError](err)
			if got := isLimited || errors.Is(err, mayar.ErrRejected); got != tt.notCreated {
				t.Errorf("error %v says not created = %v, want %v", err, got, tt.notCreated)
			}
			if isLimited && limited.RetryAfter != 30*time.Second {
				t.Errorf("RetryAfter = %s, want 30s", limited.RetryAfter)
			}
		})
	}
}

func TestStatusInsideBodyWins(t *testing.T) {
	c := newClient(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"statusCode":429,"messages":"Duplicate request detected"}`))
	}))
	_, err := c.CreateInvoice(t.Context(), newInvoice("pay-1"))
	if _, ok := errors.AsType[*mayar.RateLimitError](err); !ok {
		t.Errorf("got %v, want a rate limit error", err)
	}
}

func TestFindInvoice(t *testing.T) {
	for _, hidden := range []bool{false, true} {
		fake := fakemayar.New("key")
		fake.HideExtraData(hidden)
		c := newClient(t, fake)

		if _, err := c.FindInvoice(t.Context(), search("pay-1")); !errors.Is(err, mayar.ErrNotFound) {
			t.Errorf("hidden=%v: unknown customer: got %v, want ErrNotFound", hidden, err)
		}
		for _, id := range []string{"pay-1", "pay-2"} {
			if _, err := c.CreateInvoice(t.Context(), newInvoice(id)); err != nil {
				t.Fatal(err)
			}
		}
		got, err := c.FindInvoice(t.Context(), search("pay-1"))
		if err != nil {
			t.Fatal(err)
		}
		if want := fake.Invoices()[0]; got.ID != want.ID || got.PaymentURL == "" {
			t.Errorf("hidden=%v: got %+v, want invoice %s", hidden, got, want.ID)
		}
		if _, err := c.FindInvoice(t.Context(), search("pay-3")); !errors.Is(err, mayar.ErrNotFound) {
			t.Errorf("hidden=%v: got %v, want ErrNotFound", hidden, err)
		}
	}
}

func TestFindInvoiceReadsEveryPage(t *testing.T) {
	fake := fakemayar.New("key")
	c := newClient(t, fake)
	for i := range 60 {
		in := newInvoice("other")
		if i == 0 {
			in.PaymentID = "pay-1" // The oldest one, so it is on the last page.
		}
		if _, err := c.CreateInvoice(t.Context(), in); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := c.FindInvoice(t.Context(), search("pay-1")); err != nil {
		t.Error(err)
	}
}

func TestFindInvoiceDoesNotGuess(t *testing.T) {
	fake := fakemayar.New("key")
	c := newClient(t, fake)
	if _, err := c.CreateInvoice(t.Context(), newInvoice("pay-1")); err != nil {
		t.Fatal(err)
	}
	fake.Update("pay-1", func(inv *fakemayar.Invoice) { inv.ExtraData = nil })

	if _, err := c.FindInvoice(t.Context(), search("pay-1")); !errors.Is(err, mayar.ErrInconclusive) {
		t.Errorf("got %v, want ErrInconclusive", err)
	}
}

func TestErrorsHideCustomerData(t *testing.T) {
	c := mayar.NewClient("http://127.0.0.1:1", "key", time.Second)
	_, err := c.FindInvoice(t.Context(), search("pay-1"))
	if err == nil {
		t.Fatal("expected an error")
	}
	if strings.Contains(err.Error(), "example.com") {
		t.Errorf("error contains the email address: %v", err)
	}
}
