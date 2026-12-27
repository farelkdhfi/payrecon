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
