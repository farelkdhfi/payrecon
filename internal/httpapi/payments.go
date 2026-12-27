package httpapi

import (
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/farelkdhfi/payrecon/internal/payment"
	"github.com/farelkdhfi/payrecon/internal/service"
	"github.com/farelkdhfi/payrecon/internal/store"
)

const (
	maxPaymentBody        = 64 << 10
	maxIdempotencyKeySize = 255
	clientIDKey           = "client_id"
)

type paymentHandler struct {
	log *slog.Logger
	svc *service.Service
}

type paymentResponse struct {
	ID            uuid.UUID  `json:"id"`
	Reference     string     `json:"reference"`
	Status        string     `json:"status"`
	StatusReason  *string    `json:"status_reason"`
	AmountIDR     int64      `json:"amount_idr"`
	PaymentURL    *string    `json:"payment_url"`
	ExpiresAt     time.Time  `json:"expires_at"`
	PaidAt        *time.Time `json:"paid_at"`
	PaidAmountIDR *int64     `json:"paid_amount_idr"`
	CreatedAt     time.Time  `json:"created_at"`
}

func newPaymentResponse(p store.Payment) paymentResponse {
	return paymentResponse{
		ID:            p.ID,
		Reference:     p.ClientReference,
		Status:        p.Status,
		StatusReason:  p.StatusReason,
		AmountIDR:     p.AmountIdr,
		PaymentURL:    p.PaymentUrl,
		ExpiresAt:     p.ExpiresAt.UTC(),
		PaidAt:        utc(p.PaidAt),
		PaidAmountIDR: p.PaidAmountIdr,
		CreatedAt:     p.CreatedAt.UTC(),
	}
}

func utc(t *time.Time) *time.Time {
	if t == nil {
		return nil
	}
	v := t.UTC()
	return &v
}

// authenticate requires "Authorization: Bearer <API key>".
func (h *paymentHandler) authenticate(c *gin.Context) {
	key, ok := strings.CutPrefix(c.GetHeader("Authorization"), "Bearer ")
	if !ok || key == "" {
		abort(c, http.StatusUnauthorized, "unauthorized", "Send your API key as a bearer token.")
		return
	}
	client, err := h.svc.Authenticate(c.Request.Context(), key)
	if errors.Is(err, service.ErrUnauthorized) {
		abort(c, http.StatusUnauthorized, "unauthorized", "The API key is not valid.")
		return
	}
	if err != nil {
		h.internalError(c, err)
		return
	}
	c.Set(clientIDKey, client.ID)
}

func (h *paymentHandler) create(c *gin.Context) {
	key := c.GetHeader("Idempotency-Key")
	if key == "" || len(key) > maxIdempotencyKeySize {
		abort(c, http.StatusBadRequest, "invalid_idempotency_key", "Send an Idempotency-Key header with 1 to 255 characters.")
		return
	}

	var req payment.Request
	if err := decodeJSON(c, &req); err != nil {
		if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
			abort(c, http.StatusRequestEntityTooLarge, "body_too_large", "The request body is too large.")
			return
		}
		abort(c, http.StatusBadRequest, "invalid_json", "The body must be one JSON object with only documented fields and types.")
		return
	}

	clientID := c.MustGet(clientIDKey).(uuid.UUID)
	p, created, err := h.svc.CreatePayment(c.Request.Context(), clientID, key, req)
	fields, invalid := errors.AsType[payment.ValidationError](err)
	switch {
	case invalid:
		c.AbortWithStatusJSON(http.StatusUnprocessableEntity, errorResponse{errorBody{
			Code: "invalid_request", Message: "Some fields are not valid.", Fields: fields,
		}})
	case errors.Is(err, service.ErrIdempotencyMismatch):
		abort(c, http.StatusConflict, "idempotency_key_reused", "This Idempotency-Key was used with a different body.")
	case errors.Is(err, service.ErrReferenceExists):
		abort(c, http.StatusConflict, "reference_exists", "This reference already has a payment.")
	case err != nil:
		h.internalError(c, err)
	case created:
		c.JSON(http.StatusCreated, newPaymentResponse(p))
	default:
		c.Header("Idempotency-Replayed", "true")
		c.JSON(http.StatusCreated, newPaymentResponse(p))
	}
}

func (h *paymentHandler) get(c *gin.Context) {
	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		abort(c, http.StatusNotFound, "not_found", "The payment does not exist.")
		return
	}
	p, err := h.svc.GetPayment(c.Request.Context(), c.MustGet(clientIDKey).(uuid.UUID), id)
	switch {
	case errors.Is(err, service.ErrNotFound):
		abort(c, http.StatusNotFound, "not_found", "The payment does not exist.")
	case err != nil:
		h.internalError(c, err)
	default:
		c.JSON(http.StatusOK, newPaymentResponse(p))
	}
}

func (h *paymentHandler) internalError(c *gin.Context, err error) {
	h.log.ErrorContext(c.Request.Context(), "request failed", "error", err)
	abort(c, http.StatusInternalServerError, "internal_error", "Something went wrong. It is safe to retry with the same Idempotency-Key.")
}

type errorResponse struct {
	Error errorBody `json:"error"`
}

type errorBody struct {
	Code    string            `json:"code"`
	Message string            `json:"message"`
	Fields  map[string]string `json:"fields,omitempty"`
}

func abort(c *gin.Context, status int, code, message string) {
	c.AbortWithStatusJSON(status, errorResponse{errorBody{Code: code, Message: message}})
}

// decodeJSON reads exactly one JSON value and rejects unknown fields, so a
// misspelled field is an error and not silently ignored.
func decodeJSON(c *gin.Context, dst any) error {
	dec := json.NewDecoder(http.MaxBytesReader(c.Writer, c.Request.Body, maxPaymentBody))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return errors.New("unexpected data after the JSON body")
	}
	return nil
}
