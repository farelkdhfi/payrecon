-- name: InsertPayment :one
-- Returns no row when the client already used this idempotency key.
INSERT INTO payments (
    client_id, idempotency_key, request_hash, client_reference, amount_idr, description,
    customer_name, customer_email, customer_mobile, expires_at, next_check_at
) VALUES (
    @client_id, @idempotency_key, @request_hash, @client_reference, @amount_idr, @description,
    @customer_name, @customer_email, @customer_mobile, @expires_at, @next_check_at
)
ON CONFLICT (client_id, idempotency_key) DO NOTHING
RETURNING *;

-- name: GetPaymentByIdempotencyKey :one
SELECT * FROM payments WHERE client_id = $1 AND idempotency_key = $2;

-- name: GetClientPayment :one
SELECT * FROM payments WHERE id = $1 AND client_id = $2;

-- name: InsertStatusHistory :exec
INSERT INTO payment_status_history (payment_id, from_status, to_status, reason, webhook_event_id)
VALUES (@payment_id, sqlc.narg(from_status), @to_status, @reason, sqlc.narg(webhook_event_id));

-- name: GetPayment :one
SELECT * FROM payments WHERE id = $1;

-- name: TransitionPayment :one
-- Returns no row when another process changed the status first.
UPDATE payments
SET status               = @to_status,
    status_reason        = @reason,
    mayar_invoice_id     = COALESCE(sqlc.narg(mayar_invoice_id), mayar_invoice_id),
    mayar_transaction_id = COALESCE(sqlc.narg(mayar_transaction_id), mayar_transaction_id),
    payment_url          = COALESCE(sqlc.narg(payment_url), payment_url),
    paid_at              = sqlc.narg(paid_at),
    paid_amount_idr      = sqlc.narg(paid_amount_idr),
    next_check_at        = sqlc.narg(next_check_at),
    check_attempts       = 0,
    updated_at           = now()
WHERE id = @id AND status = @from_status
RETURNING *;

-- name: FindPaymentForWebhook :one
SELECT * FROM payments
WHERE mayar_invoice_id = ANY(@mayar_ids::text[])
   OR mayar_transaction_id = ANY(@mayar_ids::text[])
   OR id = ANY(@payment_ids::uuid[])
LIMIT 1;

-- name: ClaimPayment :one
-- Works like ClaimWebhookEvent.
UPDATE payments
SET next_check_at  = now() + interval '2 minutes',
    check_attempts = check_attempts + 1
WHERE id = (
    SELECT id FROM payments
    WHERE next_check_at <= now()
    ORDER BY next_check_at
    LIMIT 1
    FOR UPDATE SKIP LOCKED
)
RETURNING *;

-- name: ReschedulePayment :exec
-- Does nothing when the status changed meanwhile, because that change also set
-- the next check.
UPDATE payments
SET next_check_at = sqlc.narg(next_check_at), check_attempts = @check_attempts
WHERE id = @id AND status = @status;
