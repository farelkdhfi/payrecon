-- +goose Up
-- Where status changes are sent. No client exists before this migration, so
-- the column needs no default.
ALTER TABLE api_clients ADD COLUMN callback_url text NOT NULL;

-- +goose Down
ALTER TABLE api_clients DROP COLUMN callback_url;
