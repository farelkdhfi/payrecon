package payment

import "testing"

func TestResolve(t *testing.T) {
	const price = 17999
	paid := Observation{Paid: true, AmountIDR: price, ExpectedIDR: price}
	low := Observation{Paid: true, AmountIDR: price - 1, ExpectedIDR: price}
	open := Observation{AmountIDR: price, ExpectedIDR: price}
	closed := Observation{Closed: true, AmountIDR: price, ExpectedIDR: price}
	late := Observation{PastDeadline: true, AmountIDR: price, ExpectedIDR: price}
	paidLate := Observation{Paid: true, PastDeadline: true, AmountIDR: price + 1, ExpectedIDR: price}

	tests := []struct {
		name    string
		current Status
		seen    Observation
		want    Status
	}{
		{"paid in full", StatusPending, paid, StatusPaid},
		{"paid after the deadline", StatusPending, paidLate, StatusPaid},
		{"money arrives after expiry", StatusExpired, paid, StatusPaid},
		{"money arrives after failure", StatusFailed, paid, StatusPaid},
		{"review ends when the full amount arrives", StatusNeedsReview, paid, StatusPaid},
		{"paid too little", StatusPending, low, StatusNeedsReview},
		{"still too little", StatusNeedsReview, low, StatusNeedsReview},
		{"still open", StatusPending, open, StatusPending},
		{"lost invoice found", StatusInvoiceUnknown, open, StatusPending},
		{"closed", StatusPending, closed, StatusExpired},
		{"deadline passed", StatusPending, late, StatusExpired},
		{"expired does not reopen", StatusExpired, open, StatusExpired},
		{"review does not expire by itself", StatusNeedsReview, late, StatusNeedsReview},
		{"paid stays paid when closed", StatusPaid, closed, StatusPaid},
		{"paid stays paid when the amount looks low", StatusPaid, low, StatusPaid},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, reason := Resolve(tt.current, tt.seen)
			if got != tt.want {
				t.Errorf("got %s, want %s", got, tt.want)
			}
			if (reason != "") != (got != tt.current) {
				t.Errorf("status %s -> %s has reason %q", tt.current, got, reason)
			}
		})
	}
}
