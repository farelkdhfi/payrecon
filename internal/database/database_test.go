package database_test

import (
	"crypto/sha256"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"

	"github.com/farelkdhfi/payrecon/internal/database"
	"github.com/farelkdhfi/payrecon/internal/store"
	"github.com/farelkdhfi/payrecon/internal/testdb"
	"github.com/farelkdhfi/payrecon/migrations"
)

func TestOpenDoesNotLeakInvalidURL(t *testing.T) {
	_, err := database.Open(t.Context(), "postgres://user:hunter2@host:notaport/db")
	if err == nil {
		t.Fatal("expected an error")
	}
	if strings.Contains(err.Error(), "hunter2") {
		t.Errorf("error leaks the password: %v", err)
	}
}

func TestMigrateIsSafeToRunConcurrently(t *testing.T) {
	pool := testdb.New(t)

	var wg sync.WaitGroup
	applied := make([]int, 4)
	errs := make([]error, 4)
	for i := range applied {
		wg.Go(func() { applied[i], errs[i] = database.Migrate(t.Context(), pool) })
	}
	wg.Wait()

	if err := errors.Join(errs...); err != nil {
		t.Fatal(err)
	}
	total := 0
	for _, n := range applied {
		total += n
	}
	files, err := migrations.FS.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	if total != len(files) {
		t.Errorf("applied %d migrations in total, want %d", total, len(files))
	}
}

func TestMigrationsRollBack(t *testing.T) {
	pool := testdb.NewMigrated(t)
	db := stdlib.OpenDBFromPool(pool)
	defer func() { _ = db.Close() }()

	provider, err := goose.NewProvider(goose.DialectPostgres, db, migrations.FS)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := provider.DownTo(t.Context(), 0); err != nil {
		t.Fatal(err)
	}
	var left int
	err = pool.QueryRow(t.Context(),
		`SELECT count(*) FROM pg_tables WHERE schemaname = 'public' AND tablename <> 'goose_db_version'`).Scan(&left)
	if err != nil {
		t.Fatal(err)
	}
	if left != 0 {
		t.Errorf("%d tables left after rolling back", left)
	}
}

func TestAPIClientLookup(t *testing.T) {
	pool := testdb.NewMigrated(t)
	queries := store.New(pool)
	hash := sha256.Sum256([]byte("test-key"))

	created, err := queries.CreateAPIClient(t.Context(), store.CreateAPIClientParams{Name: "duonear", KeyHash: hash[:], CallbackUrl: "https://example.com"})
	if err != nil {
		t.Fatal(err)
	}
	found, err := queries.GetActiveAPIClientByKeyHash(t.Context(), hash[:])
	if err != nil {
		t.Fatal(err)
	}
	if found.ID != created.ID {
		t.Errorf("found client %s, want %s", found.ID, created.ID)
	}

	mustExec(t, pool, `UPDATE api_clients SET disabled_at = now()`)
	if _, err := queries.GetActiveAPIClientByKeyHash(t.Context(), hash[:]); !errors.Is(err, pgx.ErrNoRows) {
		t.Errorf("disabled client: got error %v, want ErrNoRows", err)
	}
}

func TestSchemaRejectsInvalidData(t *testing.T) {
	const history = `INSERT INTO payment_status_history (payment_id, to_status, reason) SELECT id, 'paid', 'test' FROM payments`
	const webhook = `INSERT INTO webhook_events (payload_hash, payload) VALUES (sha256('p'), 'p')`
	const outbox = `INSERT INTO outbox_events (payment_id, event_type, payload) SELECT id, 'payment.paid', '{}' FROM payments`

	tests := []struct {
		name       string
		setup, sql string
		constraint string
	}{
		{"amount must be positive", "", `UPDATE payments SET amount_idr = 0`, "payments_amount_idr_check"},
		{"unknown status", "", `UPDATE payments SET status = 'bogus'`, "payments_status_check"},
		{"pending without an invoice", "", `UPDATE payments SET status = 'pending'`, "payments_pending_has_invoice"},
		{
			"paid without an amount", "",
			`UPDATE payments SET status = 'paid', mayar_invoice_id = 'inv', paid_at = now()`,
			"payments_paid_is_complete",
		},
		{
			"paid with too little money", "",
			`UPDATE payments SET status = 'paid', mayar_invoice_id = 'inv', paid_at = now(), paid_amount_idr = amount_idr - 1`,
			"payments_paid_is_complete",
		},
		{"settled twice", history, history, "payment_status_history_paid_once_idx"},
		{"same webhook stored twice", webhook, webhook, "webhook_events_payload_hash_key"},
		{"client told twice about one payment", outbox, outbox, "outbox_events_paid_once_idx"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			pool := testdb.NewMigrated(t)
			if _, err := insertPayment(t, pool, createClient(t, pool), "key-1", "order-1"); err != nil {
				t.Fatal(err)
			}
			if tt.setup != "" {
				mustExec(t, pool, tt.setup)
			}
			_, err := pool.Exec(t.Context(), tt.sql)
			assertConstraint(t, err, tt.constraint)
		})
	}
}

func TestConcurrentPaymentsWithOneIdempotencyKey(t *testing.T) {
	pool := testdb.NewMigrated(t)
	clientID := createClient(t, pool)

	const workers = 20
	inserted := make([]bool, workers)
	errs := make([]error, workers)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range workers {
		wg.Go(func() {
			<-start
			// Different references, so only the idempotency key can conflict.
			inserted[i], errs[i] = insertPayment(t, pool, clientID, "same-key", uuid.NewString())
		})
	}
	close(start)
	wg.Wait()

	created := 0
	for i := range workers {
		if inserted[i] {
			created++
			continue
		}
		assertConstraint(t, errs[i], "payments_client_id_idempotency_key_key")
	}
	if created != 1 {
		t.Errorf("created %d payments, want 1", created)
	}
}

func createClient(t *testing.T, pool *pgxpool.Pool) uuid.UUID {
	t.Helper()
	hash := sha256.Sum256([]byte("test-key"))
	client, err := store.New(pool).CreateAPIClient(t.Context(), store.CreateAPIClientParams{Name: "test", KeyHash: hash[:], CallbackUrl: "https://example.com"})
	if err != nil {
		t.Fatal(err)
	}
	return client.ID
}

func insertPayment(t *testing.T, pool *pgxpool.Pool, clientID uuid.UUID, key, reference string) (bool, error) {
	t.Helper()
	tag, err := pool.Exec(t.Context(), `
		INSERT INTO payments (client_id, idempotency_key, request_hash, client_reference, amount_idr,
			description, customer_name, customer_email, customer_mobile, expires_at)
		VALUES ($1, $2, sha256('body'), $3, 17999, 'Test plan', 'Test', 'test@example.com', '08000000000',
			now() + interval '1 day')`, clientID, key, reference)
	return tag.RowsAffected() == 1, err
}

func mustExec(t *testing.T, pool *pgxpool.Pool, sql string) {
	t.Helper()
	if _, err := pool.Exec(t.Context(), sql); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}

func assertConstraint(t *testing.T, err error, constraint string) {
	t.Helper()
	pgErr, ok := errors.AsType[*pgconn.PgError](err)
	if !ok {
		t.Errorf("got error %v, want a violation of %s", err, constraint)
		return
	}
	if pgErr.ConstraintName != constraint {
		t.Errorf("violated %q, want %q", pgErr.ConstraintName, constraint)
	}
}
