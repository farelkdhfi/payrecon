// Package service holds the use cases of PayRecon. It connects the payment
// rules to PostgreSQL.
package service

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/farelkdhfi/payrecon/internal/logging"
	"github.com/farelkdhfi/payrecon/internal/mayar"
	"github.com/farelkdhfi/payrecon/internal/payment"
	"github.com/farelkdhfi/payrecon/internal/store"
)

var (
	// ErrNotFound means the payment does not exist or belongs to another client.
	ErrNotFound = errors.New("payment not found")
	// ErrIdempotencyMismatch means the key was used before with another body.
	ErrIdempotencyMismatch = errors.New("idempotency key was already used with a different request")
	// ErrReferenceExists means another payment of this client has the reference.
	ErrReferenceExists = errors.New("reference already has a payment")
)

const (
	uniqueViolation     = "23505"
	referenceConstraint = "payments_client_id_client_reference_key"

	// staleCreatingAfter is when the worker takes over a payment whose create
	// request never finished, for example because the process crashed.
	staleCreatingAfter = 2 * time.Minute
)

// Service runs the use cases.
type Service struct {
	pool       *pgxpool.Pool
	queries    *store.Queries
	mayar      *mayar.Client
	background *throttle
	callbacks  *http.Client
	signingKey logging.Secret
	log        *slog.Logger
}

// New returns a Service. signingKey is the base of every client's signing
// secret, so changing it changes all of them.
func New(pool *pgxpool.Pool, mayarClient *mayar.Client, signingKey logging.Secret, log *slog.Logger) *Service {
	return &Service{
		pool:       pool,
		queries:    store.New(pool),
		mayar:      mayarClient,
		background: newThrottle(),
		callbacks: &http.Client{
			Timeout: callbackTimeout,
			// A redirect is a wrong callback URL, not a delivered event.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
		signingKey: signingKey,
		log:        log,
	}
}

// CreatePayment validates a request, stores it once per idempotency key, and
// asks Mayar for an invoice. created is false when the payment already existed.
// Only the call that stored the payment contacts Mayar, so concurrent retries
// cannot create a second invoice.
func (s *Service) CreatePayment(
	ctx context.Context, clientID uuid.UUID, idempotencyKey string, req payment.Request,
) (p store.Payment, created bool, err error) {
	hash, err := req.Hash()
	if err != nil {
		return store.Payment{}, false, err
	}
	// A retry is looked up before validation, because a deadline that was fine
	// at first can be too close by the time the client retries.
	p, err = s.findRetry(ctx, clientID, idempotencyKey, hash)
	if !errors.Is(err, pgx.ErrNoRows) {
		return p, false, err
	}
	if err := req.Validate(time.Now()); err != nil {
		return store.Payment{}, false, err
	}

	p, insertErr := s.insertPayment(ctx, clientID, idempotencyKey, hash, req)
	if insertErr == nil {
		updated, err := s.requestInvoice(ctx, p)
		if err != nil {
			// The payment is stored, and the worker will find out what happened
			// to its invoice. The client gets it in its current status.
			s.log.ErrorContext(ctx, "store invoice outcome", "payment_id", p.ID, "error", err)
			return p, true, nil
		}
		return updated, true, nil
	}
	if !errors.Is(insertErr, pgx.ErrNoRows) && !errors.Is(insertErr, ErrReferenceExists) {
		return store.Payment{}, false, insertErr
	}

	// A concurrent request may have taken the key first. It repeats the
	// reference too, so the key is checked even if the reference conflicted.
	p, err = s.findRetry(ctx, clientID, idempotencyKey, hash)
	if errors.Is(err, pgx.ErrNoRows) {
		return store.Payment{}, false, insertErr
	}
	return p, false, err
}

// findRetry returns the payment that already uses the idempotency key, or
// pgx.ErrNoRows when the key is new.
func (s *Service) findRetry(ctx context.Context, clientID uuid.UUID, key string, hash []byte) (store.Payment, error) {
	p, err := s.queries.GetPaymentByIdempotencyKey(ctx, store.GetPaymentByIdempotencyKeyParams{
		ClientID: clientID, IdempotencyKey: key,
	})
	if err != nil {
		return store.Payment{}, fmt.Errorf("find payment by idempotency key: %w", err)
	}
	if !bytes.Equal(p.RequestHash, hash) {
		return store.Payment{}, ErrIdempotencyMismatch
	}
	return p, nil
}

// insertPayment returns pgx.ErrNoRows when the idempotency key is taken. The
// unique constraint decides that, so concurrent requests cannot both insert.
func (s *Service) insertPayment(
	ctx context.Context, clientID uuid.UUID, key string, hash []byte, req payment.Request,
) (p store.Payment, err error) {
	now := time.Now()
	expiresAt := now.Add(payment.DefaultLifetime)
	if req.ExpiresAt != nil {
		expiresAt = *req.ExpiresAt
	}
	checkAt := now.Add(staleCreatingAfter)

	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		q := s.queries.WithTx(tx)
		p, err = q.InsertPayment(ctx, store.InsertPaymentParams{
			ClientID:        clientID,
			IdempotencyKey:  key,
			RequestHash:     hash,
			ClientReference: req.Reference,
			AmountIdr:       req.AmountIDR,
			Description:     req.Description,
			CustomerName:    req.Customer.Name,
			CustomerEmail:   req.Customer.Email,
			CustomerMobile:  req.Customer.Mobile,
			ExpiresAt:       expiresAt,
			NextCheckAt:     &checkAt,
		})
		if err != nil {
			return err
		}
		return q.InsertStatusHistory(ctx, store.InsertStatusHistoryParams{
			PaymentID: p.ID, ToStatus: p.Status, Reason: reasonCreated,
		})
	})
	if pgErr, ok := errors.AsType[*pgconn.PgError](err); ok &&
		pgErr.Code == uniqueViolation && pgErr.ConstraintName == referenceConstraint {
		return store.Payment{}, ErrReferenceExists
	}
	if err != nil {
		return store.Payment{}, fmt.Errorf("insert payment: %w", err)
	}
	return p, nil
}

// GetPayment returns a payment of the given client. Another client's payment
// is reported as missing, so its existence is not revealed.
func (s *Service) GetPayment(ctx context.Context, clientID, id uuid.UUID) (store.Payment, error) {
	p, err := s.queries.GetClientPayment(ctx, store.GetClientPaymentParams{ID: id, ClientID: clientID})
	if errors.Is(err, pgx.ErrNoRows) {
		return store.Payment{}, ErrNotFound
	}
	if err != nil {
		return store.Payment{}, fmt.Errorf("get payment: %w", err)
	}
	return p, nil
}
