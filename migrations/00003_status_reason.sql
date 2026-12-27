-- +goose Up
-- The column explains the current status, which is not always an error.
ALTER TABLE payments RENAME COLUMN last_error TO status_reason;

-- +goose Down
ALTER TABLE payments RENAME COLUMN status_reason TO last_error;
