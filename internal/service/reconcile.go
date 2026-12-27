package service

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/farelkdhfi/payrecon/internal/mayar"
	"github.com/farelkdhfi/payrecon/internal/payment"
	"github.com/farelkdhfi/payrecon/internal/store"
)

const (
	// giveUpSearchAfter is how long a missing invoice is searched for. It
	// leaves Mayar time to finish a slow create request.
	giveUpSearchAfter = 15 * time.Minute
	// deadlineGrace covers payments made just before the invoice expired.
	deadlineGrace = 5 * time.Minute
	// watchExpiredFor is how long an expired payment is still checked for money
	// that arrives late. Webhooks are handled after that too.
	watchExpiredFor = 24 * time.Hour

	checkRetryBase  = 30 * time.Second
	checkRetryLimit = 15 * time.Minute
)

// CheckNextPayment compares one due payment with Mayar. It returns false when
// no payment is due.
func (s *Service) CheckNextPayment(ctx context.Context) (bool, error) {
	claimed, err := s.queries.ClaimPayment(ctx)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("claim payment: %w", err)
	}

	p, checkErr := s.checkPayment(ctx, claimed, nil)
	if checkErr == nil && p.Status != claimed.Status {
		return true, nil // The transition already set the next check.
	}

	var next *time.Time
	attempts := claimed.CheckAttempts
	if checkErr != nil {
		s.log.WarnContext(ctx, "check payment failed", "payment_id", p.ID, "attempts", attempts, "error", checkErr)
		next = in(retryDelay(checkErr, attempts))
	} else {
		next = nextCheck(p, time.Now())
		attempts = 0
	}
	err = s.queries.ReschedulePayment(ctx, store.ReschedulePaymentParams{
		ID: p.ID, Status: p.Status, NextCheckAt: next, CheckAttempts: attempts,
	})
	if err != nil {
		return true, fmt.Errorf("reschedule payment %s: %w", p.ID, err)
	}
	return true, nil
}

// checkPayment asks Mayar about a payment and applies the answer. The result
// has the old status when nothing changed. It is safe to call concurrently.
func (s *Service) checkPayment(ctx context.Context, p store.Payment, webhookID *uuid.UUID) (store.Payment, error) {
	now := time.Now()
	switch payment.Status(p.Status) {
	case payment.StatusPaid:
		return p, nil
	case payment.StatusCreating:
		if now.Sub(p.CreatedAt) < staleCreatingAfter {
			return p, nil // The create request is probably still running.
		}
		var err error
		p, err = s.transition(ctx, p, change{
			to: payment.StatusInvoiceUnknown, reason: reasonCreateInterrupted, nextCheckAt: in(firstSearchAfter), webhookID: webhookID,
		})
		if err != nil || p.Status != string(payment.StatusInvoiceUnknown) {
			return p, err
		}
	}

	inv, err := s.fetchInvoice(ctx, p)
	if searching := p.MayarInvoiceID == nil; searching && (errors.Is(err, mayar.ErrNotFound) || errors.Is(err, mayar.ErrInconclusive)) {
		if p.Status != string(payment.StatusInvoiceUnknown) || now.Sub(p.CreatedAt) < giveUpSearchAfter {
			return p, nil
		}
		if errors.Is(err, mayar.ErrInconclusive) {
			return s.transition(ctx, p, change{to: payment.StatusNeedsReview, reason: reasonInvoiceUnclear, webhookID: webhookID})
		}
		return s.transition(ctx, p, change{to: payment.StatusFailed, reason: reasonInvoiceNotFound, webhookID: webhookID})
	}
	if err != nil {
		return p, err
	}

	next, reason := payment.Resolve(payment.Status(p.Status), payment.Observation{
		Paid:         inv.Status == mayar.InvoicePaid,
		Closed:       inv.Status == mayar.InvoiceClosed,
		PastDeadline: now.After(p.ExpiresAt.Add(deadlineGrace)),
		AmountIDR:    inv.AmountIDR,
		ExpectedIDR:  p.AmountIdr,
	})
	if next == payment.Status(p.Status) {
		return p, nil
	}
	after := p
	after.Status = string(next)
	return s.transition(ctx, p, change{
		to: next, reason: reason, invoice: &inv, nextCheckAt: nextCheck(after, now), webhookID: webhookID,
	})
}

// fetchInvoice reads the payment's invoice, or searches for it when its ID was
// never received.
func (s *Service) fetchInvoice(ctx context.Context, p store.Payment) (inv mayar.Invoice, err error) {
	if err := s.background.wait(ctx); err != nil {
		return mayar.Invoice{}, err
	}
	if p.MayarInvoiceID != nil {
		inv, err = s.mayar.GetInvoice(ctx, *p.MayarInvoiceID)
	} else {
		inv, err = s.mayar.FindInvoice(ctx, mayar.Search{
			PaymentID:    p.ID.String(),
			Email:        p.CustomerEmail,
			AmountIDR:    p.AmountIdr,
			CreatedAfter: p.CreatedAt.Add(-time.Minute), // Allows for clock differences.
		})
	}
	s.background.observe(err)
	return inv, err
}

// nextCheck returns when to look at a payment again, or nil for never. New
// payments are checked more often, because most customers pay right away.
func nextCheck(p store.Payment, now time.Time) *time.Time {
	age := now.Sub(p.CreatedAt)
	var next time.Time
	switch payment.Status(p.Status) {
	case payment.StatusCreating, payment.StatusInvoiceUnknown:
		next = now.Add(time.Minute)
	case payment.StatusPending:
		next = now.Add(2 * time.Minute)
		if age > time.Hour {
			next = now.Add(15 * time.Minute)
		}
	case payment.StatusExpired:
		if now.After(p.ExpiresAt.Add(watchExpiredFor)) {
			return nil
		}
		next = now.Add(time.Hour)
	default:
		return nil
	}
	return &next
}

// retryDelay follows Mayar's Retry-After when there is one.
func retryDelay(err error, attempts int32) time.Duration {
	if limited, ok := errors.AsType[*mayar.RateLimitError](err); ok {
		return limited.RetryAfter
	}
	return backoff(attempts, checkRetryBase, checkRetryLimit)
}
