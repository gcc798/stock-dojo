-- +goose Up
CREATE TABLE proactive_notifications (
  id TEXT PRIMARY KEY,
  dedup_key TEXT NOT NULL UNIQUE,
  event_type TEXT NOT NULL,
  action TEXT NOT NULL,
  priority TEXT NOT NULL DEFAULT 'P1',
  trade_date TEXT NOT NULL,
  master_id TEXT NOT NULL DEFAULT '',
  code TEXT NOT NULL DEFAULT '',
  recipient TEXT NOT NULL,
  msg_type TEXT NOT NULL DEFAULT 'interactive',
  message TEXT NOT NULL,
  card_json TEXT NOT NULL DEFAULT '',
  state TEXT NOT NULL DEFAULT 'pending',
  attempts INTEGER NOT NULL DEFAULT 0,
  next_attempt_ns INTEGER NOT NULL,
  expires_ns INTEGER NOT NULL,
  sent_ns INTEGER NOT NULL DEFAULT 0,
  created_ns INTEGER NOT NULL
);
CREATE INDEX idx_proactive_notifications_due ON proactive_notifications(recipient, state, next_attempt_ns);
CREATE INDEX idx_proactive_notifications_date ON proactive_notifications(trade_date, event_type, created_ns DESC);

CREATE TABLE trading_signals (
  id TEXT PRIMARY KEY,
  trade_date TEXT NOT NULL,
  event_type TEXT NOT NULL,
  action TEXT NOT NULL,
  priority TEXT NOT NULL DEFAULT 'P1',
  master_id TEXT NOT NULL DEFAULT '',
  code TEXT NOT NULL DEFAULT '',
  name TEXT NOT NULL DEFAULT '',
  price REAL NOT NULL DEFAULT 0,
  title TEXT NOT NULL,
  summary TEXT NOT NULL,
  reason TEXT NOT NULL DEFAULT '',
  risk_note TEXT NOT NULL DEFAULT '',
  guard_status TEXT NOT NULL DEFAULT 'passed',
  guard_reason TEXT NOT NULL DEFAULT '',
  notification_id TEXT NOT NULL DEFAULT '',
  created_ns INTEGER NOT NULL
);
CREATE INDEX idx_trading_signals_recent ON trading_signals(created_ns DESC);
CREATE INDEX idx_trading_signals_lookup ON trading_signals(trade_date, event_type, code, action, created_ns DESC);

-- +goose Down
DROP TABLE trading_signals;
DROP TABLE proactive_notifications;
