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

// Reasons are stored with a status and shown to clients.
const (
	reasonCreated           = "created"
	reasonInvoiceCreated    = "invoice_created"
	reasonNoClearAnswer     = "no_clear_answer_from_mayar"
	reasonRejected          = "rejected_by_mayar"
	reasonRateLimited       = "rate_limited_by_mayar"
	reasonCreateInterrupted = "create_interrupted"
	reasonInvoiceNotFound   = "invoice_not_found"
	reasonInvoiceUnclear    = "invoice_search_inconclusive"

	firstCheckAfter       = time.Minute
	firstSearchAfter      = time.Minute
	invoiceRequestTimeout = 20 * time.Second
)

// change describes a move to a new status.
type change struct {
	to          payment.Status
	reason      string
	invoice     *mayar.Invoice // Set when the invoice is known.
	nextCheckAt *time.Time     // Nil stops automatic checks.
	webhookID   *uuid.UUID     // Set when a webhook led to the change.
}

// transition moves p to a new status, records it in the history, and queues an
// event for the client, all in one transaction. If another process moved the payment first, nothing is written
// and the payment is returned as that process left it.
func (s *Service) transition(ctx context.Context, p store.Payment, c change) (store.Payment, error) {
	from := payment.Status(p.Status)
	if !payment.CanTransition(from, c.to) {
		return p, fmt.Errorf("payment %s cannot move from %s to %s", p.ID, from, c.to)
	}

	params := store.TransitionPaymentParams{
		ID:          p.ID,
		FromStatus:  p.Status,
		ToStatus:    string(c.to),
		Reason:      &c.reason,
		NextCheckAt: c.nextCheckAt,
	}
	if c.invoice != nil {
		params.MayarInvoiceID = notEmpty(c.invoice.ID)
		params.MayarTransactionID = notEmpty(c.invoice.TransactionID)
		params.PaymentUrl = notEmpty(c.invoice.PaymentURL)
	}
	if c.to == payment.StatusPaid {
		now := time.Now()
		params.PaidAt = &now
		params.PaidAmountIdr = &c.invoice.AmountIDR
	}

	var updated store.Payment
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) (err error) {
		q := s.queries.WithTx(tx)
		updated, err = q.TransitionPayment(ctx, params)
		if err != nil {
			return err
		}
		err = q.InsertStatusHistory(ctx, store.InsertStatusHistoryParams{
			PaymentID:      p.ID,
			FromStatus:     &p.Status,
			ToStatus:       string(c.to),
			Reason:         c.reason,
			WebhookEventID: c.webhookID,
		})
		if err != nil {
			return err
		}
		return queueEvent(ctx, q, from, updated)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return s.queries.GetPayment(ctx, p.ID)
	}
	if err != nil {
		return p, fmt.Errorf("move payment %s from %s to %s: %w", p.ID, from, c.to, err)
	}
	s.log.InfoContext(ctx, "payment status changed",
		"payment_id", p.ID, "from", from, "to", c.to, "reason", c.reason)
	return updated, nil
}

// requestInvoice asks Mayar for an invoice and stores the outcome.
func (s *Service) requestInvoice(ctx context.Context, p store.Payment) (store.Payment, error) {
	// Finish even if the client disconnects, so the outcome is not lost.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), invoiceRequestTimeout)
	defer cancel()

	inv, err := s.mayar.CreateInvoice(ctx, mayar.NewInvoice{
		PaymentID:   p.ID.String(),
		Reference:   p.ClientReference,
		AmountIDR:   p.AmountIdr,
		Description: p.Description,
		Name:        p.CustomerName,
		Email:       p.CustomerEmail,
		Mobile:      p.CustomerMobile,
		ExpiresAt:   p.ExpiresAt,
	})
	if err == nil {
		return s.transition(ctx, p, change{
			to: payment.StatusPending, reason: reasonInvoiceCreated, invoice: &inv, nextCheckAt: in(firstCheckAfter),
		})
	}

	s.log.WarnContext(ctx, "create invoice failed", "payment_id", p.ID, "error", err)
	if _, limited := errors.AsType[*mayar.RateLimitError](err); limited {
		return s.transition(ctx, p, change{to: payment.StatusFailed, reason: reasonRateLimited})
	}
	if errors.Is(err, mayar.ErrRejected) {
		return s.transition(ctx, p, change{to: payment.StatusFailed, reason: reasonRejected})
	}
	return s.transition(ctx, p, change{
		to: payment.StatusInvoiceUnknown, reason: reasonNoClearAnswer, nextCheckAt: in(firstSearchAfter),
	})
}

func in(d time.Duration) *time.Time {
	t := time.Now().Add(d)
	return &t
}

func notEmpty(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}
