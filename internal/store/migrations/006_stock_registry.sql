-- +goose Up
CREATE TABLE stock_registry (
  code TEXT PRIMARY KEY,
  market TEXT NOT NULL,
  name TEXT NOT NULL,
  aliases_json TEXT NOT NULL,
  industry TEXT NOT NULL,
  concepts_json TEXT NOT NULL,
  profile TEXT NOT NULL,
  updated_ns INTEGER NOT NULL
);
CREATE INDEX idx_stock_registry_name ON stock_registry(name);

CREATE TABLE stock_daily_cache (
  code TEXT NOT NULL,
  trade_date TEXT NOT NULL,
  open REAL NOT NULL,
  close REAL NOT NULL,
  high REAL NOT NULL,
  low REAL NOT NULL,
  volume REAL NOT NULL,
  amount REAL NOT NULL,
  pct_chg REAL NOT NULL,
  turnover REAL NOT NULL,
  PRIMARY KEY (code, trade_date)
);
CREATE INDEX idx_stock_daily_code_date ON stock_daily_cache(code, trade_date DESC);

-- +goose Down
DROP TABLE stock_daily_cache;
DROP TABLE stock_registry;
