// Package httpapi exposes PayRecon over HTTP.
package httpapi

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"runtime/debug"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/farelkdhfi/payrecon/internal/logging"
	"github.com/farelkdhfi/payrecon/internal/service"
)

const readinessTimeout = 2 * time.Second

// Pinger reports whether a dependency answers. *pgxpool.Pool implements it.
type Pinger interface {
	Ping(ctx context.Context) error
}

// NewRouter registers every route.
func NewRouter(log *slog.Logger, db Pinger, svc *service.Service, webhookToken logging.Secret) http.Handler {
	gin.SetMode(gin.ReleaseMode)
	r := gin.New()
	// Gin's own logger and recovery are not used, because they can print raw
	// URLs and headers, which hold tokens.
	r.Use(logRequests(log), recoverPanics(log))

	r.GET("/healthz", func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"status": "ok"})
	})
	r.GET("/readyz", readyz(log, db))

	payments := &paymentHandler{log: log, svc: svc}
	v1 := r.Group("/v1", payments.authenticate)
	v1.POST("/payments", payments.create)
	v1.GET("/payments/:id", payments.get)

	r.POST("/webhooks/mayar", mayarWebhook(log, svc, webhookToken))
	return r
}

// readyz tells a load balancer whether this instance can serve requests, while
// healthz only says that the process is alive.
func readyz(log *slog.Logger, db Pinger) gin.HandlerFunc {
	return func(c *gin.Context) {
		ctx, cancel := context.WithTimeout(c.Request.Context(), readinessTimeout)
		defer cancel()
		if err := db.Ping(ctx); err != nil {
			log.WarnContext(ctx, "database is not ready", "error", err)
			c.JSON(http.StatusServiceUnavailable, gin.H{"status": "unavailable"})
			return
		}
		c.JSON(http.StatusOK, gin.H{"status": "ok"})
	}
}

func logRequests(log *slog.Logger) gin.HandlerFunc {
	return func(c *gin.Context) {
		start := time.Now()
		c.Next()
		log.InfoContext(c.Request.Context(), "request",
			"method", c.Request.Method,
			"url", logging.SafeURL(c.Request.URL),
			"status", c.Writer.Status(),
			"duration_ms", time.Since(start).Milliseconds(),
		)
	}
}

func recoverPanics(log *slog.Logger) gin.HandlerFunc {
	return func(c *gin.Context) {
		defer func() {
			p := recover()
			if p == nil {
				return
			}
			if err, ok := p.(error); ok && errors.Is(err, http.ErrAbortHandler) {
				panic(p)
			}
			log.ErrorContext(c.Request.Context(), "panic", "panic", p, "stack", string(debug.Stack()))
			c.AbortWithStatusJSON(http.StatusInternalServerError, errorResponse{errorBody{Code: "internal_error", Message: "Something went wrong."}})
		}()
		c.Next()
	}
}
