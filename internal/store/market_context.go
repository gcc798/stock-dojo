package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"

	"stock-dojo/internal/market"
)

// LoadQuotes 按股票读取最近成功的报价，保留来源与原始时点。
func (s *Store) LoadQuotes(ctx context.Context, codes []string) (map[string]market.PoolStock, error) {
	out := make(map[string]market.PoolStock, len(codes))
	if len(codes) == 0 {
		return out, nil
	}
	args := make([]any, len(codes))
	for i, code := range codes {
		args[i] = code
	}
	rows, err := s.db.QueryContext(ctx, `SELECT code,quote_json FROM market_latest_quotes WHERE code IN (`+
		strings.TrimRight(strings.Repeat("?,", len(args)), ",")+`) ORDER BY source_ns DESC, received_ns DESC`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var code, raw string
		if err := rows.Scan(&code, &raw); err != nil {
			return nil, err
		}
		if _, ok := out[code]; ok {
			continue
		}
		var quote market.PoolStock
		if err := json.Unmarshal([]byte(raw), &quote); err != nil {
			return nil, fmt.Errorf("解析本地报价: %w", err)
		}
		out[code] = quote
	}
	return out, rows.Err()
}

// SaveQuotes 按标的及来源原子更新，旧行情或时间未知的响应不能覆盖已验证版本。
func (s *Store) SaveQuotes(ctx context.Context, quotes map[string]market.PoolStock) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for code, quote := range quotes {
		if code == "" || quote.QuoteSource == "" || quote.Price <= 0 {
			continue
		}
		raw, err := json.Marshal(quote)
		if err != nil {
			return err
		}
		var sourceNS int64
		if !quote.SourceAt.IsZero() {
			sourceNS = quote.SourceAt.UnixNano()
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO market_latest_quotes VALUES (?,?,?,?,?)
			ON CONFLICT(code,provider) DO UPDATE SET source_ns=excluded.source_ns,received_ns=excluded.received_ns,quote_json=excluded.quote_json
			WHERE excluded.source_ns > market_latest_quotes.source_ns OR
			(excluded.source_ns = market_latest_quotes.source_ns AND excluded.received_ns >= market_latest_quotes.received_ns)`,
			code, quote.QuoteSource, sourceNS, quote.ReceivedAt.UnixNano(), string(raw))
		if err != nil {
			return err
		}
	}
	return tx.Commit()
}

// ReadExternalSnapshot 读取指定数据类型最近一次成功发布的结构化快照。
func (s *Store) ReadExternalSnapshot(ctx context.Context, kind string) (json.RawMessage, int64, error) {
	var raw string
	var captured int64
	err := s.db.QueryRowContext(ctx, `SELECT data_json,captured_ns FROM market_external_snapshots WHERE kind=?`, kind).Scan(&raw, &captured)
	if err == sql.ErrNoRows {
		return nil, 0, nil
	}
	return json.RawMessage(raw), captured, err
}

// SaveExternalSnapshot 发布成功采集的快照，较旧的任务不可覆盖新版。
func (s *Store) SaveExternalSnapshot(ctx context.Context, kind string, raw json.RawMessage, captured int64) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO market_external_snapshots VALUES (?,?,?)
		ON CONFLICT(kind) DO UPDATE SET captured_ns=excluded.captured_ns,data_json=excluded.data_json
		WHERE excluded.captured_ns>=market_external_snapshots.captured_ns`, kind, captured, string(raw))
	return err
}
