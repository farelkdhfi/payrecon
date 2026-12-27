-- +goose Up
CREATE TABLE api_clients (
    id          uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    name        text        NOT NULL UNIQUE,
    -- SHA-256 of a random, high-entropy key. The key itself is never stored.
    key_hash    bytea       NOT NULL UNIQUE CHECK (octet_length(key_hash) = 32),
    created_at  timestamptz NOT NULL DEFAULT now(),
    disabled_at timestamptz
);

CREATE TABLE payments (
    id                   uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    client_id            uuid        NOT NULL REFERENCES api_clients (id),
    idempotency_key      text        NOT NULL CHECK (length(idempotency_key) BETWEEN 1 AND 255),
    -- Tells a retry of the same request from a reused key with a new body.
    request_hash         bytea       NOT NULL CHECK (octet_length(request_hash) = 32),
    -- The client's own order ID, such as Duonear's order_id.
    client_reference     text        NOT NULL CHECK (length(client_reference) BETWEEN 1 AND 255),
    amount_idr           bigint      NOT NULL CHECK (amount_idr > 0),
    description          text        NOT NULL,
    customer_name        text        NOT NULL,
    customer_email       text        NOT NULL,
    customer_mobile      text        NOT NULL,
    status               text        NOT NULL DEFAULT 'creating' CHECK (status IN (
        'creating', 'invoice_unknown', 'pending', 'paid', 'expired', 'failed', 'needs_review'
    )),
    mayar_invoice_id     text        UNIQUE,
    mayar_transaction_id text        UNIQUE,
    payment_url          text,
    expires_at           timestamptz NOT NULL,
    paid_at              timestamptz,
    paid_amount_idr      bigint,
    -- When the worker should next compare this payment with Mayar.
    next_check_at        timestamptz,
    check_attempts       integer     NOT NULL DEFAULT 0,
    last_error           text,
    created_at           timestamptz NOT NULL DEFAULT now(),
    updated_at           timestamptz NOT NULL DEFAULT now(),

    UNIQUE (client_id, idempotency_key),
    UNIQUE (client_id, client_reference),
    CONSTRAINT payments_pending_has_invoice CHECK (
        status <> 'pending' OR (mayar_invoice_id IS NOT NULL AND payment_url IS NOT NULL)
    ),
    CONSTRAINT payments_paid_is_complete CHECK (
        status <> 'paid' OR (
            mayar_invoice_id IS NOT NULL
            AND paid_at IS NOT NULL
            AND paid_amount_idr IS NOT NULL
            AND paid_amount_idr >= amount_idr
        )
    )
);

CREATE INDEX payments_next_check_idx ON payments (next_check_at) WHERE next_check_at IS NOT NULL;

CREATE TABLE webhook_events (
    id              uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    -- Mayar documents no delivery ID, so identical bodies count as one event.
    payload_hash    bytea       NOT NULL UNIQUE CHECK (octet_length(payload_hash) = 32),
    -- The exact bytes received, kept even when they are not valid JSON.
    payload         bytea       NOT NULL,
    event_type      text,
    status          text        NOT NULL DEFAULT 'received' CHECK (status IN (
        'received', 'processed', 'ignored', 'unmatched', 'failed'
    )),
    payment_id      uuid        REFERENCES payments (id),
    delivery_count  integer     NOT NULL DEFAULT 1,
    attempts        integer     NOT NULL DEFAULT 0,
    next_attempt_at timestamptz DEFAULT now(),
    last_error      text,
    received_at     timestamptz NOT NULL DEFAULT now(),
    processed_at    timestamptz
);

CREATE INDEX webhook_events_next_attempt_idx ON webhook_events (next_attempt_at) WHERE next_attempt_at IS NOT NULL;
CREATE INDEX webhook_events_payment_idx ON webhook_events (payment_id);

CREATE TABLE payment_status_history (
    id               bigint      GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    payment_id       uuid        NOT NULL REFERENCES payments (id),
    from_status      text,
    to_status        text        NOT NULL,
    reason           text        NOT NULL,
    webhook_event_id uuid        REFERENCES webhook_events (id),
    created_at       timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX payment_status_history_payment_idx ON payment_status_history (payment_id, id);
-- A payment can be settled only once, even if application code has a bug.
CREATE UNIQUE INDEX payment_status_history_paid_once_idx ON payment_status_history (payment_id) WHERE to_status = 'paid';

CREATE TABLE outbox_events (
    -- Sent to the client as the event ID, so it can drop duplicates.
    id              uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    payment_id      uuid        NOT NULL REFERENCES payments (id),
    event_type      text        NOT NULL,
    payload         jsonb       NOT NULL,
    status          text        NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'delivered', 'dead')),
    attempts        integer     NOT NULL DEFAULT 0,
    next_attempt_at timestamptz NOT NULL DEFAULT now(),
    last_error      text,
    created_at      timestamptz NOT NULL DEFAULT now(),
    delivered_at    timestamptz
);

CREATE INDEX outbox_events_due_idx ON outbox_events (next_attempt_at) WHERE status = 'pending';
CREATE UNIQUE INDEX outbox_events_paid_once_idx ON outbox_events (payment_id) WHERE event_type = 'payment.paid';

-- +goose Down
DROP TABLE outbox_events;
DROP TABLE payment_status_history;
DROP TABLE webhook_events;
DROP TABLE payments;
DROP TABLE api_clients;
