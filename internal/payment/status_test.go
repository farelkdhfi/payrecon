package payment

import "testing"

var allStatuses = []Status{
	StatusCreating, StatusInvoiceUnknown, StatusPending, StatusPaid,
	StatusExpired, StatusFailed, StatusNeedsReview,
}

func TestPaidIsFinal(t *testing.T) {
	for _, to := range allStatuses {
		if CanTransition(StatusPaid, to) {
			t.Errorf("paid must not move to %s", to)
		}
	}
}

func TestEveryOpenPaymentCanBecomePaid(t *testing.T) {
	for _, from := range allStatuses {
		// A creating payment has no invoice to verify yet.
		want := from != StatusPaid && from != StatusCreating
		if got := CanTransition(from, StatusPaid); got != want {
			t.Errorf("CanTransition(%s, paid) = %v, want %v", from, got, want)
		}
	}
}

func TestCanTransition(t *testing.T) {
	tests := []struct {
		name     string
		from, to Status
		want     bool
	}{
		{"timeout is not a failure", StatusCreating, StatusInvoiceUnknown, true},
		{"clear rejection fails", StatusCreating, StatusFailed, true},
		{"lost invoice is found", StatusInvoiceUnknown, StatusPending, true},
		{"unpaid invoice expires", StatusPending, StatusExpired, true},
		{"pending invoice exists, so it cannot fail", StatusPending, StatusFailed, false},
		{"expired does not reopen", StatusExpired, StatusPending, false},
		{"same status is not a change", StatusPending, StatusPending, false},
		{"unknown status goes nowhere", Status("bogus"), StatusPaid, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := CanTransition(tt.from, tt.to); got != tt.want {
				t.Errorf("CanTransition(%s, %s) = %v, want %v", tt.from, tt.to, got, tt.want)
			}
		})
	}
}
