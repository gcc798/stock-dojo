package tsstore

import (
	"context"
	"database/sql"
	"log/slog"
	"time"

	"stock-dojo/internal/market"
	"stock-dojo/internal/infra"
)

// SaveIntradayBatch 在单事务内按 (trade_date, code) 幂等替换并批量写入多只股票的当日分时分钟序列。
func (s *Store) SaveIntradayBatch(ctx context.Context, tradeDate string, series map[string][]market.IntradayPoint) (int, time.Duration, error) {
	batches := make(map[string]IntradaySeries, len(series))
	for code, points := range series {
		batches[code] = IntradaySeries{Points: points}
	}
	return s.SaveIntradaySeries(ctx, tradeDate, batches)
}

// IntradaySeries 保留后台分时批次的来源、分钟粒度及采样点。
type IntradaySeries struct {
	Source          string                 // 该批后台分时的行情源
	IntervalMinutes int                    // 标称采样间隔，单位分钟
	Points          []market.IntradayPoint // 同一批次的分时采样点
}

// SaveIntradaySeries 原子更新后台分时，避免降粒度或用不完整序列覆盖已存分时。
func (s *Store) SaveIntradaySeries(ctx context.Context, tradeDate string, series map[string]IntradaySeries) (int, time.Duration, error) {
	if s == nil || s.db == nil || tradeDate == "" || len(series) == 0 {
		return 0, 0, nil
	}
	started := time.Now()
	s.mu.Lock()
	defer s.mu.Unlock()

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, time.Since(started), err
	}
	defer tx.Rollback()

	delStmt, err := tx.PrepareContext(ctx, "DELETE FROM intraday_points WHERE trade_date=? AND code=?")
	if err != nil {
		return 0, time.Since(started), err
	}
	defer delStmt.Close()

	insStmt, err := tx.PrepareContext(ctx, `
		INSERT INTO intraday_points(trade_date, code, minute, price, avg_price, volume, amount, pct_chg, captured_ns, source, interval_minutes)
		VALUES(?,?,?,?,?,?,?,?,?,?,?)`)
	if err != nil {
		return 0, time.Since(started), err
	}
	defer insStmt.Close()

	nowNS := time.Now().UnixNano()
	totalRows := 0
	for code, batch := range series {
		points := batch.Points
		if code == "" || len(points) == 0 {
			continue
		}
		var latestMinute sql.NullString
		var currentPoints, intervalMinutes int
		if err := tx.QueryRowContext(ctx, "SELECT MAX(minute), COUNT(*), COALESCE(MIN(interval_minutes), 0) FROM intraday_points WHERE trade_date=? AND code=?",
			tradeDate, code).Scan(&latestMinute, &currentPoints, &intervalMinutes); err != nil {
			return 0, time.Since(started), err
		}
		if intervalMinutes > 0 && (batch.IntervalMinutes == 0 || batch.IntervalMinutes > intervalMinutes) {
			continue
		}
		lastMinute := ""
		for _, pt := range points {
			lastMinute = max(lastMinute, pt.Minute)
		}
		if latestMinute.Valid && (lastMinute < latestMinute.String || (lastMinute == latestMinute.String && len(points) < currentPoints)) {
			continue
		}
		if _, err := delStmt.ExecContext(ctx, tradeDate, code); err != nil {
			return 0, time.Since(started), err
		}
		for _, pt := range points {
			if _, err := insStmt.ExecContext(ctx, tradeDate, code, pt.Minute, pt.Price, pt.AvgPrice, pt.Volume, pt.Amount, pt.PctChg, nowNS, batch.Source, batch.IntervalMinutes); err != nil {
				return 0, time.Since(started), err
			}
			totalRows++
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, time.Since(started), err
	}
	elapsed := time.Since(started)
	slog.Debug("DuckDB 批量写入分时序列",
		"req_id", infra.RequestID(ctx),
		"trade_date", tradeDate,
		"stocks", len(series),
		"points", totalRows,
		"duration_ms", elapsed.Milliseconds(),
	)
	return totalRows, elapsed, nil
}

// QueryIntradayPoints 按时间升序查询指定股票在某交易日的分钟分时点。
func (s *Store) QueryIntradayPoints(ctx context.Context, tradeDate, code string) ([]market.IntradayPoint, error) {
	if s == nil || s.db == nil || tradeDate == "" || code == "" {
		return nil, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	rows, err := s.db.QueryContext(ctx, `
		SELECT minute, price, avg_price, volume, amount, pct_chg
		FROM intraday_points
		WHERE trade_date=? AND code=?
		ORDER BY minute ASC`, tradeDate, code)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []market.IntradayPoint
	for rows.Next() {
		var pt market.IntradayPoint
		if err := rows.Scan(&pt.Minute, &pt.Price, &pt.AvgPrice, &pt.Volume, &pt.Amount, &pt.PctChg); err != nil {
			return nil, err
		}
		out = append(out, pt)
	}
	return out, rows.Err()
}
