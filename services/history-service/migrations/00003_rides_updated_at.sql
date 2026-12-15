-- +goose Up
-- When a row was last written, so a payment-only row whose terminal event
-- never arrives (its trip was purged by a reset) can be pruned.
ALTER TABLE rides ADD COLUMN updated_at timestamptz NOT NULL DEFAULT now();

-- +goose Down
ALTER TABLE rides DROP COLUMN updated_at;
