-- +goose Up
CREATE TABLE passages(id TEXT PRIMARY KEY, title TEXT NOT NULL, marker TEXT NOT NULL, line INTEGER NOT NULL, body TEXT NOT NULL);
CREATE VIRTUAL TABLE search USING fts5(id UNINDEXED, title, body);
-- +goose Down
DROP TABLE search;
DROP TABLE passages;
