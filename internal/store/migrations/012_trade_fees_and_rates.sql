-- +goose Up
-- 为账户总资金配置补充券商佣金率、最低佣金与卖出印花税率（默认万2.5、最低5元、千0.5）。
ALTER TABLE account_profile ADD COLUMN commission_rate REAL NOT NULL DEFAULT 0.00025;
ALTER TABLE account_profile ADD COLUMN min_commission  REAL NOT NULL DEFAULT 5.0;
ALTER TABLE account_profile ADD COLUMN stamp_duty_rate REAL NOT NULL DEFAULT 0.0005;

-- 为逐笔交易流水补充单笔实际税费字段（元，佣金 + 卖出印花税；0 表示按账户默认费率估算）。
ALTER TABLE position_trades ADD COLUMN fee REAL NOT NULL DEFAULT 0;

-- +goose Down
-- SQLite 回滚提示：历史列保持兼容，无需强制重建表。
SELECT 1;
