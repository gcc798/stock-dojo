-- +goose Up
CREATE TABLE user_watchlist (
  code TEXT PRIMARY KEY,
  market TEXT NOT NULL,
  name TEXT NOT NULL,
  status TEXT NOT NULL,
  cost_price REAL NOT NULL DEFAULT 0,
  entry_note TEXT NOT NULL DEFAULT '',
  added_ns INTEGER NOT NULL,
  updated_ns INTEGER NOT NULL
);
CREATE INDEX idx_user_watchlist_updated ON user_watchlist(updated_ns DESC);

CREATE TABLE radar_reports (
  id TEXT PRIMARY KEY,
  master_id TEXT NOT NULL,
  trade_date TEXT NOT NULL,
  session_state TEXT NOT NULL,
  mode TEXT NOT NULL,
  captured_at TEXT NOT NULL,
  report_json TEXT NOT NULL,
  created_ns INTEGER NOT NULL
);
CREATE INDEX idx_radar_reports_master_time ON radar_reports(master_id, created_ns DESC);

-- +goose Down
DROP TABLE radar_reports;
DROP TABLE user_watchlist;
