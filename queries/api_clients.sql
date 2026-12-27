-- name: CreateAPIClient :one
INSERT INTO api_clients (name, key_hash, callback_url)
VALUES ($1, $2, $3)
RETURNING *;

-- name: GetActiveAPIClientByKeyHash :one
SELECT *
FROM api_clients
WHERE key_hash = $1 AND disabled_at IS NULL;
