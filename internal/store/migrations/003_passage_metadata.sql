-- +goose Up
CREATE TABLE passage_metadata(
    id TEXT PRIMARY KEY,
    clean TEXT NOT NULL,
    tags_json TEXT NOT NULL,
    disposition TEXT NOT NULL,
    canonical_id TEXT NOT NULL
);
-- +goose Down
DROP TABLE passage_metadata;
