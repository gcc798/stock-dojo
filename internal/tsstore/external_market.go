package tsstore

import (
	"context"
	"encoding/json"
	"time"

	"stock-dojo/internal/market"
)

// SaveOnDemandIntraday 按分时来源逐点合并，短窗口回补不会覆盖其他粒度或删除旧点。
func (s *Store) SaveOnDemandIntraday(ctx context.Context, date, code, source string, points []market.IntradayPoint) error {
	if s == nil || source == "" || len(points) == 0 {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, point := range points {
		raw, err := json.Marshal(point)
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO on_demand_intraday VALUES (?,?,?,?,?) ON CONFLICT DO NOTHING`,
			date, code, source, point.Minute, string(raw))
		if err != nil {
			return err
		}
	}
	return tx.Commit()
}

// SaveExternalQuote 记录白名单外部品种的采样，同源同一时点去重。
func (s *Store) SaveExternalQuote(ctx context.Context, code string, at time.Time, raw json.RawMessage) error {
	if s == nil || code == "" || at.IsZero() {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.ExecContext(ctx, `INSERT INTO external_quote_samples VALUES (?,?,?,?) ON CONFLICT DO NOTHING`, "jin10", code, at.UnixNano(), string(raw))
	return err
}
