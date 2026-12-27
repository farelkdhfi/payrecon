package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/farelkdhfi/payrecon/internal/auth"
	"github.com/farelkdhfi/payrecon/internal/payment"
	"github.com/farelkdhfi/payrecon/internal/store"
)

const (
	callbackTimeout = 10 * time.Second

	// With these values an event is retried for about a day.
	maxOutboxAttempts = 32
	outboxRetryBase   = 10 * time.Second
	outboxRetryLimit  = time.Hour
)

// eventData is the part of an event that describes the payment. It leaves out
// customer data, because the client already has it.
type eventData struct {
	PaymentID     uuid.UUID  `json:"payment_id"`
	Reference     string     `json:"reference"`
	Status        string     `json:"status"`
	StatusReason  *string    `json:"status_reason"`
	AmountIDR     int64      `json:"amount_idr"`
	PaidAmountIDR *int64     `json:"paid_amount_idr"`
	PaidAt        *time.Time `json:"paid_at"`
	PaymentURL    *string    `json:"payment_url"`
}

type event struct {
	ID        uuid.UUID       `json:"id"`
	Type      string          `json:"type"`
	CreatedAt time.Time       `json:"created_at"`
	Data      json.RawMessage `json:"data"`
}

// queueEvent stores an event for the client. It must run in the transaction
// that changes the status, so the change and its event are saved together or
// not at all.
func queueEvent(ctx context.Context, q *store.Queries, from payment.Status, p store.Payment) error {
	// The client learns the outcome of a create request from its response.
	if from == payment.StatusCreating || p.Status == string(payment.StatusInvoiceUnknown) {
		return nil
	}
	data, err := json.Marshal(eventData{
		PaymentID:     p.ID,
		Reference:     p.ClientReference,
		Status:        p.Status,
		StatusReason:  p.StatusReason,
		AmountIDR:     p.AmountIdr,
		PaidAmountIDR: p.PaidAmountIdr,
		PaidAt:        p.PaidAt,
		PaymentURL:    p.PaymentUrl,
	})
	if err != nil {
		return fmt.Errorf("encode event: %w", err)
	}
	return q.InsertOutboxEvent(ctx, store.InsertOutboxEventParams{
		PaymentID: p.ID, EventType: "payment." + p.Status, Payload: data,
	})
}

// DeliverNextEvent sends one due event to its client. It returns false when no
// event is due. An event can arrive more than once, for example when the
// client's answer is lost, so clients deduplicate by event ID.
func (s *Service) DeliverNextEvent(ctx context.Context) (bool, error) {
	claimed, err := s.queries.ClaimOutboxEvent(ctx)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("claim event: %w", err)
	}

	sendErr := s.sendEvent(ctx, claimed)
	if sendErr == nil {
		if err := s.queries.MarkOutboxEventDelivered(ctx, claimed.ID); err != nil {
			return true, fmt.Errorf("mark event %s as delivered: %w", claimed.ID, err)
		}
		return true, nil
	}

	status := "pending"
	if claimed.Attempts >= maxOutboxAttempts {
		status = "dead"
	}
	s.log.WarnContext(ctx, "event was not delivered",
		"event_id", claimed.ID, "attempts", claimed.Attempts, "status", status, "error", sendErr)
	err = s.queries.MarkOutboxEventFailed(ctx, store.MarkOutboxEventFailedParams{
		ID:            claimed.ID,
		Status:        status,
		LastError:     new(sendErr.Error()),
		NextAttemptAt: *in(backoff(claimed.Attempts, outboxRetryBase, outboxRetryLimit)),
	})
	if err != nil {
		return true, fmt.Errorf("reschedule event %s: %w", claimed.ID, err)
	}
	return true, nil
}

func (s *Service) sendEvent(ctx context.Context, e store.ClaimOutboxEventRow) error {
	body, err := json.Marshal(event{ID: e.ID, Type: e.EventType, CreatedAt: e.CreatedAt.UTC(), Data: e.Payload})
	if err != nil {
		return fmt.Errorf("encode event: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, e.CallbackUrl, bytes.NewReader(body))
	if err != nil {
		return errors.New("callback URL is not valid")
	}
	now := time.Now()
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-PayRecon-Event-ID", e.ID.String())
	req.Header.Set("X-PayRecon-Timestamp", strconv.FormatInt(now.Unix(), 10))
	req.Header.Set("X-PayRecon-Signature", auth.Sign(auth.SigningSecret(s.signingKey, e.ClientID), now, body))

	res, err := s.callbacks.Do(req)
	if err != nil {
		// url.Error prints the callback URL, which may hold a secret.
		if urlErr, ok := errors.AsType[*url.Error](err); ok {
			err = urlErr.Err
		}
		return fmt.Errorf("call client: %w", err)
	}
	defer func() { _ = res.Body.Close() }()
	// Reading the rest lets the connection be reused.
	_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 64<<10))
	if res.StatusCode < 200 || res.StatusCode > 299 {
		return fmt.Errorf("client answered with status %d", res.StatusCode)
	}
	return nil
}

// RetryDeadEvents queues every event again that ran out of attempts.
func (s *Service) RetryDeadEvents(ctx context.Context) (int64, error) {
	n, err := s.queries.RetryDeadOutboxEvents(ctx)
	if err != nil {
		return 0, fmt.Errorf("retry dead events: %w", err)
	}
	return n, nil
}
