package httpapi

import (
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"io"
	"log/slog"
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/farelkdhfi/payrecon/internal/logging"
	"github.com/farelkdhfi/payrecon/internal/service"
)

const maxWebhookBody = 256 << 10

// mayarWebhook stores a webhook and answers right away. Mayar documents no
// signature, so the token in the URL is the only proof of origin. That is
// another reason why the payload is never trusted.
func mayarWebhook(log *slog.Logger, svc *service.Service, token logging.Secret) gin.HandlerFunc {
	// Hashing first gives both sides the same length, as the constant-time
	// comparison needs.
	want := sha256.Sum256([]byte(token.Reveal()))
	return func(c *gin.Context) {
		got := sha256.Sum256([]byte(c.Query("token")))
		if token == "" || subtle.ConstantTimeCompare(got[:], want[:]) != 1 {
			abort(c, http.StatusUnauthorized, "unauthorized", "The token is not valid.")
			return
		}

		payload, err := io.ReadAll(http.MaxBytesReader(c.Writer, c.Request.Body, maxWebhookBody))
		if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
			abort(c, http.StatusRequestEntityTooLarge, "body_too_large", "The request body is too large.")
			return
		}
		if err != nil || len(payload) == 0 {
			abort(c, http.StatusBadRequest, "invalid_body", "The body is empty or could not be read.")
			return
		}

		id, err := svc.SaveWebhook(c.Request.Context(), payload)
		if err != nil {
			log.ErrorContext(c.Request.Context(), "webhook was not stored", "error", err)
			abort(c, http.StatusInternalServerError, "internal_error", "The webhook was not stored.")
			return
		}
		log.InfoContext(c.Request.Context(), "webhook stored", "webhook_event_id", id)
		c.JSON(http.StatusOK, gin.H{"status": "accepted"})
	}
}
