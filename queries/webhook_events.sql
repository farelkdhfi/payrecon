-- name: SaveWebhookEvent :one
-- A repeated delivery is counted and queued again. Processing it twice is
-- harmless, because every payment is verified with Mayar.
INSERT INTO webhook_events (payload_hash, payload)
VALUES (@payload_hash, @payload)
ON CONFLICT (payload_hash) DO UPDATE
SET delivery_count  = webhook_events.delivery_count + 1,
    status          = 'received',
    attempts        = 0,
    next_attempt_at = now()
RETURNING id;

-- name: ClaimWebhookEvent :one
-- Moving next_attempt_at forward is a lease. If this process dies, the event
-- becomes due again. SKIP LOCKED lets several workers claim different events.
UPDATE webhook_events
SET next_attempt_at = now() + interval '2 minutes',
    attempts        = attempts + 1
WHERE id = (
    SELECT id FROM webhook_events
    WHERE next_attempt_at <= now()
    ORDER BY next_attempt_at
    LIMIT 1
    FOR UPDATE SKIP LOCKED
)
RETURNING *;

-- name: UpdateWebhookEvent :exec
UPDATE webhook_events
SET status          = @status,
    event_type      = sqlc.narg(event_type),
    payment_id      = sqlc.narg(payment_id),
    last_error      = sqlc.narg(last_error),
    next_attempt_at = sqlc.narg(next_attempt_at),
    processed_at    = CASE WHEN sqlc.narg(next_attempt_at)::timestamptz IS NULL THEN now() END
WHERE id = @id;
