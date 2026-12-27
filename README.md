# PayRecon

Payment service in Go and PostgreSQL that creates Mayar.id invoices, processes webhooks, and reconciles payments that get stuck.

**Work in progress.** So far the project has the HTTP server, database schema, migrations, and CI. The payment API, Mayar integration, webhooks, and worker come in later stages.

## Run it

With Docker:

```sh
docker compose up --build
curl http://localhost:8080/readyz
```

With Go and only PostgreSQL in Docker:

```sh
docker compose up --detach db
export DATABASE_URL='postgres://payrecon:payrecon@localhost:5432/payrecon?sslmode=disable'
go run ./cmd/payrecon migrate
go run ./cmd/payrecon serve
```

The application reads environment variables and does not load `.env` by itself. [`.env.example`](.env.example) lists every setting.

## Test it

Integration tests use a real PostgreSQL server and create a separate database for each test. Without `TEST_DATABASE_URL` they are skipped locally, but fail in CI.

```sh
export TEST_DATABASE_URL='postgres://payrecon:payrecon@localhost:5432/postgres?sslmode=disable'
go test -race ./...
```

After changing `migrations/` or `queries/`, run `sqlc generate` (version 1.32.0).
