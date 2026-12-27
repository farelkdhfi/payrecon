package payment

// Reasons for the status that Resolve returns.
const (
	ReasonVerified       = "verified_with_mayar"
	ReasonAmountTooLow   = "amount_too_low"
	ReasonInvoiceClosed  = "invoice_closed"
	ReasonDeadlinePassed = "deadline_passed"
	ReasonInvoiceFound   = "invoice_found"
)

// Observation is what Mayar says about a payment's invoice.
type Observation struct {
	Paid         bool
	Closed       bool
	PastDeadline bool
	AmountIDR    int64
	ExpectedIDR  int64
}

// Resolve decides which status a payment should have. It returns the current
// status and no reason when nothing needs to change.
func Resolve(current Status, o Observation) (next Status, reason string) {
	switch {
	case o.Paid && o.AmountIDR >= o.ExpectedIDR:
		next, reason = StatusPaid, ReasonVerified
	case o.Paid:
		next, reason = StatusNeedsReview, ReasonAmountTooLow
	case current != StatusPending && current != StatusInvoiceUnknown:
		// Without a payment, only an open payment can still change.
		return current, ""
	case o.Closed:
		next, reason = StatusExpired, ReasonInvoiceClosed
	case o.PastDeadline:
		next, reason = StatusExpired, ReasonDeadlinePassed
	default:
		next, reason = StatusPending, ReasonInvoiceFound
	}
	if next == current || !CanTransition(current, next) {
		return current, ""
	}
	return next, reason
}
