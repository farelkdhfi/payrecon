// Command payrecon runs the payment service and its database migrations.
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/sync/errgroup"

	"github.com/farelkdhfi/payrecon/internal/config"
	"github.com/farelkdhfi/payrecon/internal/database"
	"github.com/farelkdhfi/payrecon/internal/httpapi"
	"github.com/farelkdhfi/payrecon/internal/logging"
	"github.com/farelkdhfi/payrecon/internal/mayar"
	"github.com/farelkdhfi/payrecon/internal/service"
	"github.com/farelkdhfi/payrecon/internal/worker"
)

const usage = `usage:
  payrecon serve                               run the HTTP API and the worker
  payrecon migrate                             apply pending database migrations
  payrecon create-client <name> <callback-url> register a client and print its credentials
  payrecon retry-events                        queue undelivered events again`

// mayarTimeout limits one request to Mayar.
const mayarTimeout = 10 * time.Second

// commands maps each command to its number of arguments.
var commands = map[string]int{"serve": 0, "migrate": 0, "create-client": 2, "retry-events": 0}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	// After the first signal, a second one kills the process right away.
	context.AfterFunc(ctx, stop)

	err := run(ctx, os.Args[1:], os.Getenv, os.Stdout)
	stop()
	if err != nil {
		fmt.Fprintln(os.Stderr, "payrecon:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, getenv func(string) string, stdout io.Writer) error {
	if len(args) == 0 {
		return errors.New(usage)
	}
	command, args := args[0], args[1:]
	if n, ok := commands[command]; !ok || n != len(args) {
		return errors.New(usage)
	}

	cfg, err := config.Load(getenv)
	if err != nil {
		return fmt.Errorf("load configuration: %w", err)
	}
	switch command {
	case "serve":
		err = cfg.ValidateServe()
	case "create-client":
		err = cfg.ValidateSigningKey()
	}
	if err != nil {
		return fmt.Errorf("load configuration: %w", err)
	}
	log := logging.New(stdout, cfg.LogLevel)

	pool, err := database.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer pool.Close()

	svc := service.New(pool, mayar.NewClient(cfg.MayarBaseURL, cfg.MayarAPIKey, mayarTimeout), cfg.SigningKey, log)
	switch command {
	case "migrate":
		applied, err := database.Migrate(ctx, pool)
		if err != nil {
			return err
		}
		log.Info("migrations are up to date", "applied", applied)
		return nil
	case "create-client":
		client, credentials, err := svc.CreateClient(ctx, args[0], args[1]) //nolint:gosec // The number of arguments was checked above.
		if err != nil {
			return err
		}
		_, err = fmt.Fprintf(stdout, "client_id: %s\napi_key: %s\nsigning_secret: %s\nStore both secrets now. The API key cannot be shown again.\n",
			client.ID, credentials.APIKey, credentials.SigningSecret.Reveal())
		return err
	case "retry-events":
		n, err := svc.RetryDeadEvents(ctx)
		if err != nil {
			return err
		}
		log.Info("events are queued again", "count", n)
		return nil
	default:
		return serve(ctx, cfg, log, pool, svc)
	}
}

func serve(ctx context.Context, cfg config.Config, log *slog.Logger, pool *pgxpool.Pool, svc *service.Service) error {
	ln, err := new(net.ListenConfig).Listen(ctx, "tcp", cfg.HTTPAddr)
	if err != nil {
		return fmt.Errorf("listen on %s: %w", cfg.HTTPAddr, err)
	}
	log.Info("HTTP server is listening", "addr", ln.Addr().String())

	// If the server fails, the group's context stops the worker too.
	g, ctx := errgroup.WithContext(ctx)
	g.Go(func() error {
		return httpapi.Serve(ctx, log, ln, httpapi.NewRouter(log, pool, svc, cfg.WebhookToken), cfg.ShutdownTimeout)
	})
	g.Go(func() error {
		worker.Run(ctx, log, cfg.ShutdownTimeout,
			worker.Job{Name: "webhooks", Interval: 2 * time.Second, Run: svc.ProcessNextWebhook},
			worker.Job{Name: "payments", Interval: 5 * time.Second, Run: svc.CheckNextPayment},
			worker.Job{Name: "events", Interval: 2 * time.Second, Run: svc.DeliverNextEvent},
		)
		return nil
	})
	return g.Wait()
}
