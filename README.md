# PayRecon

A payment service written in Go and PostgreSQL. It creates [Mayar.id](https://mayar.id) invoices, verifies payments, and keeps checking the ones that get stuck.

It was built to take over payments from [Duonear](https://github.com/farelkdhfi/duonear), a Next.js and Supabase app. Duonear keeps its users, prices, and premium activation. PayRecon handles everything between "create an invoice" and "this was paid".

**Status:** connected to Duonear behind a switch that is off by default. Duonear's CI runs a payment through both applications, from checkout to premium activation. Mayar is still a fake server there: PayRecon has not run against the Mayar sandbox, is not deployed, and handles no live payments.

## The problem

Calling a payment provider is easy while everything works. These cases in Duonear's direct Mayar integration are what PayRecon is designed for:

| What goes wrong | Duonear without PayRecon | With PayRecon |
|---|---|---|
| The create request times out | The order is marked failed, although an invoice may exist | The payment becomes `invoice_unknown`, and the worker searches for the invoice |
| A webhook matches no payment | Answered with 200 and forgotten | Stored with its exact payload, retried, and kept for tracing |
| A webhook arrives before Mayar's API says paid | Checked again only when someone opens the status page | Retried, and open payments are also polled |
| Money arrives after the deadline | The webhook only looks at pending payments, so it is ignored | An expired payment can still become `paid` |
| Two requests arrive at once | Can create two invoices | A unique constraint lets only one through |

## How it works

```mermaid
flowchart LR
    D[Client, such as Duonear] -->|POST /v1/payments| API
    M[Mayar] -->|webhook| API
    subgraph P[PayRecon, one process]
        API[HTTP API]
        W[Worker]
    end
    API -->|create invoice| M
    API <--> DB[(PostgreSQL)]
    W <--> DB
    W -->|read invoice status| M
    W -->|signed event| D
```

1. The API stores the payment, then asks Mayar for an invoice.
2. Webhooks are stored and answered at once. They only say which payment to check.
3. The worker reads the status and amount from Mayar's API before it marks anything as paid.
4. The status change and its event for the client are saved in one transaction. The worker then delivers the event.

### Payment statuses

```mermaid
stateDiagram-v2
    [*] --> creating
    creating --> pending: invoice created
    creating --> invoice_unknown: timeout, 5xx, or crash
    creating --> failed: refused by Mayar
    invoice_unknown --> pending: invoice found
    invoice_unknown --> paid: found and already paid
    invoice_unknown --> expired: found but closed or too late
    invoice_unknown --> failed: no invoice exists
    invoice_unknown --> needs_review: search was inconclusive
    pending --> paid: verified
    pending --> expired: closed or past the deadline
    pending --> needs_review: paid too little
    expired --> paid: late money
    failed --> paid: late money
    expired --> needs_review: paid too little
    failed --> needs_review: paid too little
    needs_review --> paid: verified
    paid --> [*]
```

Only `paid` is final. A person can also resolve `needs_review` as `expired` or `failed`, but there is no command for that yet.

## Run it

With Docker. This uses a fake Mayar server, so you need no Mayar account:

```sh
docker compose up --build --detach
./scripts/smoke-test.sh   # needs curl and jq
```

The script registers a client, creates a payment, pays it at the fake server, and waits until PayRecon reports `paid`.

With Go, against the Mayar sandbox:

```sh
docker compose up --detach db
export DATABASE_URL='postgres://payrecon:payrecon@localhost:5432/payrecon?sslmode=disable'
export MAYAR_API_KEY='your sandbox key'
export MAYAR_WEBHOOK_TOKEN="$(openssl rand -hex 32)"
export CALLBACK_SIGNING_KEY="$(openssl rand -hex 32)"
go run ./cmd/payrecon migrate
go run ./cmd/payrecon serve
```

[`.env.example`](.env.example) lists every setting. The application reads environment variables and does not load `.env` by itself.

## Use the API

Register a client. This prints its API key and the secret that signs its events. The API key is shown once, because only its hash is stored:

```sh
go run ./cmd/payrecon create-client duonear http://localhost:3000/api/webhooks/payrecon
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

The full contract, including the signed events, is in [`api/openapi.yaml`](api/openapi.yaml). [`docs/integration-duonear.md`](docs/integration-duonear.md) shows how Duonear uses it.

## Technical decisions

- **The database prevents duplicates.** Unique constraints cover idempotency keys, webhook payloads, and settlements. Application code can have a race condition, but two rows cannot get past a constraint.
- **An unclear answer is not a failure.** After a timeout nobody knows whether the invoice exists. Creating another one could charge a customer twice, so PayRecon searches first.
- **PostgreSQL is the queue.** Workers claim rows with `FOR UPDATE SKIP LOCKED` and a two-minute lease. This avoids a second system to run, and work from a crashed process becomes due again by itself.
- **No transaction stays open during an HTTP call.** Slow answers from Mayar therefore do not hold database locks.
- **Events use an outbox.** Sending a request inside the transaction could report a payment that was then rolled back. Delivery is at least once, so receivers deduplicate by event ID.
- **sqlc instead of an ORM.** Queries are plain SQL, and the generated Go code is type-safe.
- **API and worker share one process.** That is enough at this size. Claims are safe across processes, so they can be split later.

## Limitations

- **Mayar documents no webhook signature or custom header.** The shared token has to be part of the webhook URL. PayRecon keeps it out of its own logs, but a proxy or Mayar's dashboard can still show it. A leaked token lets someone store fake webhooks, but not mark a payment as paid, because that needs confirmation from Mayar's API.
- **The Mayar client follows the public documentation only.** Two assumptions need a test in the sandbox: that invoices return their `extraData`, and that `productId` in a webhook is the invoice ID. If the first is wrong, lost invoices end up in `needs_review`. If the second is wrong, polling still finds the payment, only later.
- **Request limits apply to each process.** Background reads stay at 30 per minute, below Mayar's documented 50 per API key. Several instances, or another app with the same key, need a lower value.
- **Customer data is stored.** Payments keep the name, email, and phone number, and webhooks keep Mayar's full payload. There is no automatic deletion.
- **Refunds and partial payments are not supported.**
- **There is no dashboard, metrics endpoint, or alerting.** Payments in `needs_review` have to be found with SQL.

## Look into problems

```sql
-- Webhooks that could not be used
SELECT id, status, last_error, payment_id, delivery_count, received_at
FROM webhook_events WHERE status IN ('unmatched', 'failed') ORDER BY received_at DESC;

-- Payments that need a person
SELECT id, client_reference, status_reason, updated_at
FROM payments WHERE status = 'needs_review' ORDER BY updated_at;

-- What happened to one payment
SELECT from_status, to_status, reason, webhook_event_id, created_at
FROM payment_status_history WHERE payment_id = '...' ORDER BY id;
```

`payrecon retry-events` sends events again that ran out of attempts.

## Development

Integration tests use a real PostgreSQL server and create a separate database for each test. Without `TEST_DATABASE_URL` they are skipped locally, but fail in CI.

```sh
export TEST_DATABASE_URL='postgres://payrecon:payrecon@localhost:5432/postgres?sslmode=disable'
go test -race ./...
golangci-lint run ./...
sqlc generate   # version 1.32.0, after changing migrations/ or queries/
```

| Path | Content |
|---|---|
| `cmd/payrecon` | Commands: `serve`, `migrate`, `create-client`, `retry-events` |
| `internal/payment` | Status rules and request validation, without I/O |
| `internal/service` | Use cases: create, reconcile, webhooks, outbox |
| `internal/httpapi` | Routes, authentication, and error responses |
| `internal/mayar` | Mayar client |
| `internal/worker` | Background loops with graceful shutdown |
| `internal/fakemayar` | Fake Mayar server for tests and the local demo |
| `internal/store` | Code generated by sqlc |

[`docs/walkthrough.md`](docs/walkthrough.md) explains the code in Indonesian.
