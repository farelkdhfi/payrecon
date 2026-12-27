package payment

import (
	"bytes"
	"errors"
	"strings"
	"testing"
	"time"
)

var now = time.Date(2026, 1, 2, 3, 0, 0, 0, time.UTC)

func validRequest() Request {
	return Request{
		Reference:   "order-1",
		AmountIDR:   17999,
		Description: "Plus plan, 30 days",
		Customer:    Customer{Name: "Test", Email: "test@example.com", Mobile: "081234567890"},
	}
}

func TestValidate(t *testing.T) {
	at := func(d time.Duration) *time.Time { v := now.Add(d); return &v }
	tests := []struct {
		name   string
		change func(*Request)
		field  string // empty when the request is valid
	}{
		{"valid", func(*Request) {}, ""},
		{"valid deadline", func(r *Request) { r.ExpiresAt = at(time.Hour) }, ""},
		{"blank reference", func(r *Request) { r.Reference = "  " }, "reference"},
		{"long description", func(r *Request) { r.Description = strings.Repeat("é", 256) }, "description"},
		{"zero amount", func(r *Request) { r.AmountIDR = 0 }, "amount_idr"},
		{"negative amount", func(r *Request) { r.AmountIDR = -1 }, "amount_idr"},
		{"email with display name", func(r *Request) { r.Customer.Email = "A <a@example.com>" }, "customer.email"},
		{"mobile with letters", func(r *Request) { r.Customer.Mobile = "0812abc4567" }, "customer.mobile"},
		{"deadline too soon", func(r *Request) { r.ExpiresAt = at(time.Minute) }, "expires_at"},
		{"deadline too far", func(r *Request) { r.ExpiresAt = at(31 * 24 * time.Hour) }, "expires_at"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := validRequest()
			tt.change(&r)
			err := r.Validate(now)
			if tt.field == "" {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				return
			}
			fields, ok := errors.AsType[ValidationError](err)
			if !ok || len(fields) != 1 || fields[tt.field] == "" {
				t.Errorf("got %#v, want one error on %s", err, tt.field)
			}
		})
	}
}

func TestHash(t *testing.T) {
	hash := func(r Request) []byte {
		h, err := r.Hash()
		if err != nil {
			t.Fatal(err)
		}
		return h
	}
	utc := now.Add(time.Hour)
	jakarta := utc.In(time.FixedZone("WIB", 7*60*60))

	a, b := validRequest(), validRequest()
	a.ExpiresAt, b.ExpiresAt = &utc, &jakarta
	if !bytes.Equal(hash(a), hash(b)) {
		t.Error("the same instant in two time zones must hash equally")
	}
	b.AmountIDR++
	if bytes.Equal(hash(a), hash(b)) {
		t.Error("different amounts must hash differently")
	}
}
