// Package payment holds the payment domain rules. It does not depend on HTTP,
// the database, or Mayar.
package payment

import "slices"

// Status is the lifecycle state of a payment.
type Status string

const (
	// StatusCreating means the payment is stored but Mayar has not answered yet.
	StatusCreating Status = "creating"
	// StatusInvoiceUnknown means the create request ended without a clear
	// answer, so an invoice may or may not exist at Mayar.
	StatusInvoiceUnknown Status = "invoice_unknown"
	// StatusPending means the invoice exists and is waiting for the customer.
	StatusPending Status = "pending"
	// StatusPaid means Mayar confirmed the payment and its amount.
	StatusPaid Status = "paid"
	// StatusExpired means the invoice closed or passed its deadline unpaid.
	StatusExpired Status = "expired"
	// StatusFailed means no usable invoice was created.
	StatusFailed Status = "failed"
	// StatusNeedsReview means a person has to decide, for example because the
	// paid amount is too low.
	StatusNeedsReview Status = "needs_review"
)

// transitions lists every allowed status change. Expired and failed payments
// can still become paid, because a customer's money may arrive late. Paid has
// no entry, so nothing can move a payment out of it.
var transitions = map[Status][]Status{
	StatusCreating:       {StatusPending, StatusInvoiceUnknown, StatusFailed},
	StatusInvoiceUnknown: {StatusPending, StatusPaid, StatusExpired, StatusFailed, StatusNeedsReview},
	StatusPending:        {StatusPaid, StatusExpired, StatusNeedsReview},
	StatusExpired:        {StatusPaid, StatusNeedsReview},
	StatusFailed:         {StatusPaid, StatusNeedsReview},
	StatusNeedsReview:    {StatusPaid, StatusExpired, StatusFailed},
}

// CanTransition reports whether a payment may move from one status to another.
func CanTransition(from, to Status) bool {
	return slices.Contains(transitions[from], to)
}
