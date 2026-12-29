-- +goose Up
ALTER TABLE passage_metadata ADD COLUMN source_type TEXT NOT NULL DEFAULT 'transcript';
CREATE INDEX idx_passage_metadata_source_type ON passage_metadata(source_type);

-- +goose Down
DROP INDEX IF EXISTS idx_passage_metadata_source_type;
