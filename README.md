# PayRecon

Payment service in Go and PostgreSQL that creates Mayar.id invoices, processes webhooks, and reconciles payments that get stuck.

**Work in progress.** The features are in place, and the full documentation comes in the next stage.

## Run it

With Docker. This uses a fake Mayar server, so you need no Mayar account:

```sh
docker compose up --build
curl http://localhost:8080/readyz
```

With Go and only PostgreSQL in Docker:

```sh
docker compose up --detach db
export DATABASE_URL='postgres://payrecon:payrecon@localhost:5432/payrecon?sslmode=disable'
export MAYAR_API_KEY='your sandbox key'
export MAYAR_WEBHOOK_TOKEN="$(openssl rand -hex 32)"
export CALLBACK_SIGNING_KEY="$(openssl rand -hex 32)"
go run ./cmd/payrecon migrate
go run ./cmd/payrecon serve
```

The application reads environment variables and does not load `.env` by itself. [`.env.example`](.env.example) lists every setting.

## Use the API

Register a client. This prints its API key and the secret that signs its events. The API key is shown once, because only its hash is stored:

```sh
go run ./cmd/payrecon create-client duonear http://localhost:3000/api/payrecon
```

Create a payment:

```sh
curl http://localhost:8080/v1/payments \
  -H "Authorization: Bearer $API_KEY" \
  -H "Idempotency-Key: order-1" \
  -d '{
    "reference": "order-1",
    "amount_idr": 17999,
    "description": "Plus plan, 30 days",
    "customer": {"name": "Test", "email": "test@example.com", "mobile": "081234567890"}
  }'
```

The full contract is in [`api/openapi.yaml`](api/openapi.yaml).

## Trace a webhook

Every webhook is stored with its exact payload, even when no payment matches it:

```sql
SELECT id, status, last_error, payment_id, delivery_count, received_at
FROM webhook_events
WHERE status IN ('unmatched', 'failed')
ORDER BY received_at DESC;
```

## Test it

Integration tests use a real PostgreSQL server and create a separate database for each test. Without `TEST_DATABASE_URL` they are skipped locally, but fail in CI.

```sh
export TEST_DATABASE_URL='postgres://payrecon:payrecon@localhost:5432/postgres?sslmode=disable'
go test -race ./...
```

`./scripts/smoke-test.sh` creates and pays a payment on the running Compose stack.

After changing `migrations/` or `queries/`, run `sqlc generate` (version 1.32.0).
