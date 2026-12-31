-- +goose Up
CREATE TABLE daily_topic_pools (
    trade_date TEXT NOT NULL,
    pool_type TEXT NOT NULL,
    code TEXT NOT NULL,
    market TEXT NOT NULL,
    name TEXT NOT NULL,
    price REAL NOT NULL DEFAULT 0,
    pct_chg REAL NOT NULL DEFAULT 0,
    turnover REAL NOT NULL DEFAULT 0,
    amount_yi REAL NOT NULL DEFAULT 0,
    consecutive_boards INTEGER NOT NULL DEFAULT 0,
    broken_count INTEGER NOT NULL DEFAULT 0,
    seal_amount_yi REAL NOT NULL DEFAULT 0,
    first_seal_time TEXT NOT NULL DEFAULT '',
    reason TEXT NOT NULL DEFAULT '',
    sector_name TEXT NOT NULL DEFAULT '',
    prev_boards INTEGER NOT NULL DEFAULT 0,
    extra_json TEXT NOT NULL DEFAULT '{}',
    updated_ns INTEGER NOT NULL,
    PRIMARY KEY (trade_date, pool_type, code)
);
CREATE INDEX daily_topic_pools_date ON daily_topic_pools (trade_date DESC, pool_type);
CREATE INDEX daily_topic_pools_stock ON daily_topic_pools (code, trade_date DESC);

CREATE TABLE rolling_pool_items (
    code TEXT PRIMARY KEY NOT NULL,
    market TEXT NOT NULL,
    name TEXT NOT NULL,
    status TEXT NOT NULL,
    first_seen_date TEXT NOT NULL,
    last_pool_date TEXT NOT NULL,
    last_pool_types TEXT NOT NULL,
    hit_count INTEGER NOT NULL,
    sector_name TEXT NOT NULL DEFAULT '',
    reason TEXT NOT NULL DEFAULT '',
    user_note TEXT NOT NULL DEFAULT '',
    eliminate_reason TEXT NOT NULL DEFAULT '',
    eliminated_on TEXT NOT NULL DEFAULT '',
    ai_status TEXT NOT NULL DEFAULT '',
    ai_reason TEXT NOT NULL DEFAULT '',
    added_ns INTEGER NOT NULL,
    updated_ns INTEGER NOT NULL
);
CREATE INDEX rolling_pool_items_status ON rolling_pool_items (status, updated_ns DESC);

-- +goose Down
DROP TABLE rolling_pool_items;
DROP TABLE daily_topic_pools;
