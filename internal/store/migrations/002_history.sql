-- +goose Up
CREATE TABLE study_history (
  id TEXT PRIMARY KEY,
  turns TEXT NOT NULL,
  updated_ns INTEGER NOT NULL
);
-- +goose Down
DROP TABLE study_history;
