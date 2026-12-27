package service

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/farelkdhfi/payrecon/internal/payment"
	"github.com/farelkdhfi/payrecon/internal/store"
)

const (
	paymentReceived = "payment.received"

	webhookReceived  = "received"
	webhookProcessed = "processed"
	webhookIgnored   = "ignored"
	webhookUnmatched = "unmatched"
	webhookFailed    = "failed"

	// Ten attempts take a bit over an hour. After that the regular payment
	// checks still find a payment that Mayar confirms late.
	maxWebhookAttempts = 10
	webhookRetryBase   = 10 * time.Second
	webhookRetryLimit  = 15 * time.Minute
)

// SaveWebhook stores the exact bytes that Mayar sent. The worker reads them
// later, so the webhook can be answered fast.
func (s *Service) SaveWebhook(ctx context.Context, payload []byte) (uuid.UUID, error) {
	hash := sha256.Sum256(payload)
	id, err := s.queries.SaveWebhookEvent(ctx, store.SaveWebhookEventParams{PayloadHash: hash[:], Payload: payload})
	if err != nil {
		return uuid.UUID{}, fmt.Errorf("save webhook: %w", err)
	}
	return id, nil
}

// webhookPayload holds the only fields that are used. They say which payment
// to check, and never whether it is paid.
type webhookPayload struct {
	Event string `json:"event"`
	Data  struct {
		ID            string `json:"id"`
		TransactionID string `json:"transactionId"`
		// ProductID is the invoice ID, judging by Mayar's examples.
		ProductID string `json:"productId"`
		ExtraData struct {
			PaymentID string `json:"noCustomer"`
		} `json:"extraData"`
	} `json:"data"`
}

// ProcessNextWebhook handles one due webhook. It returns false when none is due.
func (s *Service) ProcessNextWebhook(ctx context.Context) (bool, error) {
	event, err := s.queries.ClaimWebhookEvent(ctx)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("claim webhook: %w", err)
	}

	result := s.handleWebhook(ctx, event)
	result.ID = event.ID
	if err := s.queries.UpdateWebhookEvent(ctx, result); err != nil {
		return true, fmt.Errorf("update webhook %s: %w", event.ID, err)
	}
	if result.NextAttemptAt == nil && (result.Status == webhookUnmatched || result.Status == webhookFailed) {
		s.log.WarnContext(ctx, "webhook needs attention",
			"webhook_event_id", event.ID, "status", result.Status, "reason", *result.LastError)
	}
	return true, nil
}

func (s *Service) handleWebhook(ctx context.Context, event store.WebhookEvent) store.UpdateWebhookEventParams {
	var payload webhookPayload
	if err := json.Unmarshal(event.Payload, &payload); err != nil {
		return store.UpdateWebhookEventParams{Status: webhookFailed, LastError: new("invalid_json")}
	}
	result := store.UpdateWebhookEventParams{EventType: notEmpty(payload.Event)}
	if payload.Event != paymentReceived {
		result.Status = webhookIgnored
		return result
	}

	// retry keeps the event queued under status until its attempts run out.
	retry := func(status, reason, finalStatus string) store.UpdateWebhookEventParams {
		result.Status, result.LastError = status, &reason
		if event.Attempts >= maxWebhookAttempts {
			result.Status = finalStatus
			return result
		}
		result.NextAttemptAt = in(backoff(event.Attempts, webhookRetryBase, webhookRetryLimit))
		return result
	}

	p, err := s.findWebhookPayment(ctx, payload)
	if errors.Is(err, pgx.ErrNoRows) {
		// It may arrive before the create request has stored the invoice ID.
		return retry(webhookUnmatched, "no_matching_payment", webhookUnmatched)
	}
	if err != nil {
		s.log.ErrorContext(ctx, "find payment for webhook", "webhook_event_id", event.ID, "error", err)
		return retry(webhookReceived, "database_error", webhookFailed)
	}
	result.PaymentID = &p.ID

	p, err = s.checkPayment(ctx, p, &event.ID)
	if err != nil {
		s.log.WarnContext(ctx, "check payment for webhook failed",
			"webhook_event_id", event.ID, "payment_id", p.ID, "error", err)
		return retry(webhookReceived, "check_failed", webhookFailed)
	}
	if status := payment.Status(p.Status); status != payment.StatusPaid && status != payment.StatusNeedsReview {
		// Mayar's API can lag behind its own webhook.
		return retry(webhookReceived, "not_paid_at_mayar", webhookFailed)
	}
	result.Status = webhookProcessed
	return result
}

func (s *Service) findWebhookPayment(ctx context.Context, payload webhookPayload) (store.Payment, error) {
	params := store.FindPaymentForWebhookParams{MayarIds: []string{}, PaymentIds: []uuid.UUID{}}
	for _, id := range []string{payload.Data.ID, payload.Data.TransactionID, payload.Data.ProductID} {
		if id != "" {
			params.MayarIds = append(params.MayarIds, id)
		}
	}
	if id, err := uuid.Parse(payload.Data.ExtraData.PaymentID); err == nil {
		params.PaymentIds = append(params.PaymentIds, id)
	}
	return s.queries.FindPaymentForWebhook(ctx, params)
}
