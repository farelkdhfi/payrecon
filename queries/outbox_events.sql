-- name: InsertOutboxEvent :exec
INSERT INTO outbox_events (payment_id, event_type, payload)
VALUES (@payment_id, @event_type, @payload);

-- name: ClaimOutboxEvent :one
-- Works like ClaimWebhookEvent.
WITH claimed AS (
    UPDATE outbox_events
    SET next_attempt_at = now() + interval '2 minutes',
        attempts        = attempts + 1
    WHERE id = (
        SELECT id FROM outbox_events
        WHERE status = 'pending' AND next_attempt_at <= now()
        ORDER BY next_attempt_at
        LIMIT 1
        FOR UPDATE SKIP LOCKED
    )
    RETURNING *
)
SELECT claimed.id, claimed.event_type, claimed.payload, claimed.attempts, claimed.created_at,
       api_clients.id AS client_id, api_clients.callback_url
FROM claimed
JOIN payments ON payments.id = claimed.payment_id
JOIN api_clients ON api_clients.id = payments.client_id;

-- name: MarkOutboxEventDelivered :exec
UPDATE outbox_events
SET status = 'delivered', delivered_at = now(), last_error = NULL
WHERE id = $1;

-- name: MarkOutboxEventFailed :exec
UPDATE outbox_events
SET status = @status, last_error = @last_error, next_attempt_at = @next_attempt_at
WHERE id = @id;

-- name: RetryDeadOutboxEvents :execrows
UPDATE outbox_events
SET status = 'pending', attempts = 0, next_attempt_at = now()
WHERE status = 'dead';
