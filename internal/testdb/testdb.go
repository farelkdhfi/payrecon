// Package testdb gives each integration test its own PostgreSQL database.
package testdb

import (
	"context"
	"crypto/rand"
	"net/url"
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/farelkdhfi/payrecon/internal/database"
	"github.com/farelkdhfi/payrecon/internal/logging"
)

// New creates an empty database that is dropped when the test ends. Without
// TEST_DATABASE_URL the test is skipped locally, but fails in CI so that a
// broken setup cannot pass unnoticed.
func New(t *testing.T) *pgxpool.Pool {
	t.Helper()

	adminURL := os.Getenv("TEST_DATABASE_URL")
	if adminURL == "" {
		if os.Getenv("CI") != "" {
			t.Fatal("TEST_DATABASE_URL must be set in CI")
		}
		t.Skip("TEST_DATABASE_URL is not set")
	}
	u, err := url.Parse(adminURL)
	if err != nil {
		t.Fatal("TEST_DATABASE_URL is not a valid URL")
	}
	name := "payrecon_test_" + strings.ToLower(rand.Text())

	exec(t, adminURL, "CREATE DATABASE "+name)
	t.Cleanup(func() { exec(t, adminURL, "DROP DATABASE "+name+" WITH (FORCE)") })

	u.Path = "/" + name
	pool, err := database.Open(t.Context(), logging.Secret(u.String()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return pool
}

// NewMigrated is New with every migration applied.
func NewMigrated(t *testing.T) *pgxpool.Pool {
	t.Helper()
	pool := New(t)
	if _, err := database.Migrate(t.Context(), pool); err != nil {
		t.Fatal(err)
	}
	return pool
}

func exec(t *testing.T, databaseURL, sql string) {
	t.Helper()
	// t.Context is already canceled during cleanup.
	ctx := context.WithoutCancel(t.Context())
	conn, err := pgx.Connect(ctx, databaseURL)
	if err != nil {
		t.Fatalf("connect to the test server: %v", err)
	}
	defer func() { _ = conn.Close(ctx) }()
	if _, err := conn.Exec(ctx, sql); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}
