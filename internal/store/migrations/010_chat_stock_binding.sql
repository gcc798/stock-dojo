-- +goose Up
ALTER TABLE chat_sessions ADD COLUMN stock_code TEXT NOT NULL DEFAULT '';
ALTER TABLE chat_sessions ADD COLUMN stock_name TEXT NOT NULL DEFAULT '';
ALTER TABLE chat_sessions ADD COLUMN source_scene TEXT NOT NULL DEFAULT '';
CREATE INDEX IF NOT EXISTS idx_chat_sessions_master_stock ON chat_sessions(master_id, stock_code, updated_ns DESC);

-- +goose Down
DROP INDEX IF EXISTS idx_chat_sessions_master_stock;
