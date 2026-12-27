-- name: CreateAPIClient :one
INSERT INTO api_clients (name, key_hash)
VALUES ($1, $2)
RETURNING *;

-- name: GetActiveAPIClientByKeyHash :one
SELECT *
FROM api_clients
WHERE key_hash = $1 AND disabled_at IS NULL;
