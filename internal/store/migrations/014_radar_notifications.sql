-- +goose Up
CREATE INDEX idx_radar_reports_master_captured ON radar_reports(master_id, captured_at DESC, created_ns DESC);
CREATE TABLE radar_notifications (
  id TEXT PRIMARY KEY,
  trade_date TEXT NOT NULL,
  master_id TEXT NOT NULL,
  code TEXT NOT NULL,
  recipient TEXT NOT NULL,
  message TEXT NOT NULL,
  state TEXT NOT NULL DEFAULT 'pending',
  attempts INTEGER NOT NULL DEFAULT 0,
  next_attempt_ns INTEGER NOT NULL,
  expires_ns INTEGER NOT NULL,
  sent_ns INTEGER NOT NULL DEFAULT 0,
  UNIQUE(trade_date, master_id, code, recipient)
);
CREATE INDEX idx_radar_notifications_due ON radar_notifications(recipient, state, next_attempt_ns);

-- +goose Down
DROP TABLE radar_notifications;
DROP INDEX idx_radar_reports_master_captured;
