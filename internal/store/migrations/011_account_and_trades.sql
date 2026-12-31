-- +goose Up
-- 账户总资金配置（单行记录，id 固定为 default，不设 CHECK 约束）。
CREATE TABLE IF NOT EXISTS account_profile (
	id            TEXT PRIMARY KEY,
	total_capital REAL    NOT NULL DEFAULT 0,
	updated_ns    INTEGER NOT NULL DEFAULT 0
);

-- 持仓逐笔买卖流水（逻辑关联 user_watchlist.code，不建物理外键，业务校验在应用层完成）。
CREATE TABLE IF NOT EXISTS position_trades (
	id          TEXT PRIMARY KEY,
	stock_code  TEXT    NOT NULL,
	stock_name  TEXT    NOT NULL,
	side        TEXT    NOT NULL,
	lots        INTEGER NOT NULL,
	shares      INTEGER NOT NULL,
	price       REAL    NOT NULL,
	amount      REAL    NOT NULL,
	trade_time  TEXT    NOT NULL,
	trade_date  TEXT    NOT NULL,
	is_initial  INTEGER NOT NULL DEFAULT 0,
	tag         TEXT    NOT NULL DEFAULT '',
	note        TEXT    NOT NULL DEFAULT '',
	created_ns  INTEGER NOT NULL DEFAULT 0
);

CREATE INDEX IF NOT EXISTS idx_position_trades_code_time ON position_trades(stock_code, trade_time, created_ns);
CREATE INDEX IF NOT EXISTS idx_position_trades_date ON position_trades(trade_date, trade_time);

-- +goose Down
DROP INDEX IF EXISTS idx_position_trades_date;
DROP INDEX IF EXISTS idx_position_trades_code_time;
DROP TABLE IF EXISTS position_trades;
DROP TABLE IF EXISTS account_profile;
