-- +goose Up
ALTER TABLE chat_sessions ADD COLUMN summary TEXT NOT NULL DEFAULT '';
ALTER TABLE chat_sessions ADD COLUMN summary_until_turn INTEGER NOT NULL DEFAULT 0;

CREATE TABLE IF NOT EXISTS user_memories (
    id TEXT PRIMARY KEY,
    category TEXT NOT NULL DEFAULT 'general',
    content TEXT NOT NULL,
    updated_ns INTEGER NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_user_memories_updated ON user_memories(updated_ns DESC);

-- +goose Down
DROP INDEX IF EXISTS idx_user_memories_updated;
DROP TABLE IF EXISTS user_memories;
