-- +goose Up
CREATE TABLE chat_sessions (
  id TEXT PRIMARY KEY,
  title TEXT NOT NULL,
  created_ns INTEGER NOT NULL,
  updated_ns INTEGER NOT NULL
);
CREATE INDEX idx_chat_sessions_updated ON chat_sessions(updated_ns DESC);

CREATE TABLE chat_turns (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  session_id TEXT NOT NULL,
  seq INTEGER NOT NULL,
  question TEXT NOT NULL,
  answer_json TEXT NOT NULL,
  created_ns INTEGER NOT NULL,
  UNIQUE(session_id, seq)
);
CREATE INDEX idx_chat_turns_session ON chat_turns(session_id, seq);

-- +goose Down
DROP TABLE chat_turns;
DROP TABLE chat_sessions;
