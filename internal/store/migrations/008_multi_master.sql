-- +goose Up
ALTER TABLE passage_metadata ADD COLUMN master_id TEXT NOT NULL DEFAULT 'laiquyouxin';
CREATE INDEX IF NOT EXISTS idx_passage_metadata_master ON passage_metadata(master_id);

ALTER TABLE chat_sessions ADD COLUMN master_id TEXT NOT NULL DEFAULT 'laiquyouxin';
CREATE INDEX IF NOT EXISTS idx_chat_sessions_master ON chat_sessions(master_id, updated_ns DESC);

-- +goose Down
DROP INDEX IF EXISTS idx_chat_sessions_master;
DROP INDEX IF EXISTS idx_passage_metadata_master;
