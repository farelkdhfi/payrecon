// Command payrecon runs the payment service and its database migrations.
package main

import (
	"context"
	"fmt"
	"io"
	"net"
	"os"
	"os/signal"
	"syscall"

	"github.com/farelkdhfi/payrecon/internal/config"
	"github.com/farelkdhfi/payrecon/internal/database"
	"github.com/farelkdhfi/payrecon/internal/httpapi"
	"github.com/farelkdhfi/payrecon/internal/logging"
)

const usage = `usage: payrecon <command>

commands:
  serve    run the HTTP API
  migrate  apply pending database migrations
`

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
	if len(args) != 1 || (args[0] != "serve" && args[0] != "migrate") {
		return fmt.Errorf("unknown command\n%s", usage)
	}

	cfg, err := config.Load(getenv)
	if err != nil {
		return fmt.Errorf("load configuration: %w", err)
	}
	log := logging.New(stdout, cfg.LogLevel)

	pool, err := database.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer pool.Close()

	if args[0] == "migrate" {
		applied, err := database.Migrate(ctx, pool)
		if err != nil {
			return err
		}
		log.Info("migrations are up to date", "applied", applied)
		return nil
	}

	ln, err := new(net.ListenConfig).Listen(ctx, "tcp", cfg.HTTPAddr)
	if err != nil {
		return fmt.Errorf("listen on %s: %w", cfg.HTTPAddr, err)
	}
	log.Info("HTTP server is listening", "addr", ln.Addr().String())
	return httpapi.Serve(ctx, log, ln, httpapi.NewRouter(log, pool), cfg.ShutdownTimeout)
}
