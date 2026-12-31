-- +goose Up
CREATE TABLE market_latest_quotes (
  code TEXT NOT NULL, provider TEXT NOT NULL, source_ns INTEGER NOT NULL,
  received_ns INTEGER NOT NULL, quote_json TEXT NOT NULL,
  PRIMARY KEY (code, provider)
);
CREATE TABLE market_external_snapshots (
  kind TEXT PRIMARY KEY, captured_ns INTEGER NOT NULL, data_json TEXT NOT NULL
);
-- +goose Down
DROP TABLE market_external_snapshots;
DROP TABLE market_latest_quotes;
