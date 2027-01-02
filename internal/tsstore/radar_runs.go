package tsstore

import (
	"context"
	"log/slog"
	"time"

	"stock-dojo/internal/infra"
)

// MarketSnapshotRow 记录单次看板刷新时的大盘与全市场情绪时序快照。
type MarketSnapshotRow struct {
	RunID         string  `json:"run_id"`          // 本次扫描唯一 ID
	TradeDate     string  `json:"trade_date"`      // 交易日期（YYYY-MM-DD）
	CapturedAt    string  `json:"captured_at"`     // 采集时间（YYYY-MM-DD HH:MM:SS）
	SessionState  string  `json:"session_state"`   // 交易时段状态
	MasterID      string  `json:"master_id"`       // 大师标识
	Mode          string  `json:"mode"`            // 刷新模式（fast / ai）
	SHPct         float64 `json:"sh_pct"`          // 上证指数涨跌幅（%）
	SZPct         float64 `json:"sz_pct"`          // 深证成指涨跌幅（%）
	CYBPct        float64 `json:"cyb_pct"`         // 创业板指涨跌幅（%）
	TotalAmountYi float64 `json:"total_amount_yi"` // 两市成交额（亿元）
	LimitUpCount  int     `json:"limit_up_count"`  // 涨停家数
	BrokenCount   int     `json:"broken_count"`    // 炸板家数
	LimitDownCnt  int     `json:"limit_down_cnt"`  // 跌停家数
	BrokenRatePct float64 `json:"broken_rate_pct"` // 炸板率（%）
	MaxLBC        int     `json:"max_lbc"`         // 最高连板高度
	TotalMS       int64   `json:"total_ms"`        // 看板客观扫描总耗时（毫秒）
}

// CandidateSnapshotRow 记录单次刷新入选看板的候选股或自选股核心因子与结论快照，供盘后复盘对比。
type CandidateSnapshotRow struct {
	RunID       string  `json:"run_id"`        // 关联扫描 ID
	TradeDate   string  `json:"trade_date"`    // 交易日期
	CapturedAt  string  `json:"captured_at"`   // 采集时间
	MasterID    string  `json:"master_id"`     // 大师标识
	Code        string  `json:"code"`          // 6 位股票代码
	Name        string  `json:"name"`          // 股票简称
	TrackID     string  `json:"track_id"`      // 命中赛道 ID（自选可为 watchlist）
	IsWatchlist bool    `json:"is_watchlist"`  // 是否属于用户自选股
	Price       float64 `json:"price"`         // 快照时刻最新价（元）
	PctChg      float64 `json:"pct_chg"`       // 快照时刻涨跌幅（%）
	EstVolRatio float64 `json:"est_vol_ratio"` // 盘中折算量能倍数
	Turnover    float64 `json:"turnover"`      // 换手率（%）
	AmountYi    float64 `json:"amount_yi"`     // 成交额（亿元）
	MainFlowWan float64 `json:"main_flow_wan"` // 主力资金净流入（万元）
	Score       float64 `json:"score"`         // 动态多维综合客观分（0~100）
	Verdict     string  `json:"verdict"`       // 大师实战结论（focus / watch / avoid / hold / reduce）
}

// SaveRadarRun 在单事务内批量落库一次看板刷新的大盘情绪、候选标的快照及第三方接口耗时指标。
func (s *Store) SaveRadarRun(ctx context.Context, snap MarketSnapshotRow, candidates []CandidateSnapshotRow, metrics []infra.EndpointMetric) (time.Duration, error) {
	if s == nil || s.db == nil || snap.RunID == "" {
		return 0, nil
	}
	started := time.Now()
	s.mu.Lock()
	defer s.mu.Unlock()

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return time.Since(started), err
	}
	defer tx.Rollback()

	// 1：写入本次刷新的市场情绪总览轨迹。
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO market_snapshots(
			run_id, trade_date, captured_at, session_state, master_id, mode,
			sh_pct, sz_pct, cyb_pct, total_amount_yi, limit_up_cnt, broken_cnt,
			limit_down_cnt, broken_rate_pct, max_lbc, total_ms
		) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		snap.RunID, snap.TradeDate, snap.CapturedAt, snap.SessionState, snap.MasterID, snap.Mode,
		snap.SHPct, snap.SZPct, snap.CYBPct, snap.TotalAmountYi, snap.LimitUpCount, snap.BrokenCount,
		snap.LimitDownCnt, snap.BrokenRatePct, snap.MaxLBC, snap.TotalMS,
	); err != nil {
		return time.Since(started), err
	}

	// 2：批量写入本次看板的候选与自选快照。
	if len(candidates) > 0 {
		stmt, err := tx.PrepareContext(ctx, `
			INSERT INTO candidate_snapshots(
				run_id, trade_date, captured_at, master_id, code, name, track_id,
				is_watchlist, price, pct_chg, est_vol_ratio, turnover, amount_yi,
				main_flow_wan, score, verdict
			) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`)
		if err != nil {
			return time.Since(started), err
		}
		defer stmt.Close()
		for _, c := range candidates {
			if _, err := stmt.ExecContext(ctx,
				snap.RunID, snap.TradeDate, snap.CapturedAt, snap.MasterID, c.Code, c.Name, c.TrackID,
				c.IsWatchlist, c.Price, c.PctChg, c.EstVolRatio, c.Turnover, c.AmountYi,
				c.MainFlowWan, c.Score, c.Verdict,
			); err != nil {
				return time.Since(started), err
			}
		}
	}

	// 3：批量沉淀本轮第三方接口耗时与失败统计，便于后续按时段复盘分析。
	if len(metrics) > 0 {
		stmt, err := tx.PrepareContext(ctx, `
			INSERT INTO api_call_metrics(
				run_id, captured_at, provider, endpoint, calls, failures, cache_hits, avg_ms, p95_ms, max_ms
			) VALUES(?,?,?,?,?,?,?,?,?,?)`)
		if err != nil {
			return time.Since(started), err
		}
		defer stmt.Close()
		for _, m := range metrics {
			if _, err := stmt.ExecContext(ctx,
				snap.RunID, snap.CapturedAt, m.Provider, m.Endpoint, m.Calls, m.Failures, m.CacheHits, m.AvgMS, m.P95MS, m.MaxMS,
			); err != nil {
				return time.Since(started), err
			}
		}
	}

	if err := tx.Commit(); err != nil {
		return time.Since(started), err
	}
	elapsed := time.Since(started)
	slog.Debug("DuckDB 看板时序快照已落库",
		"req_id", infra.RequestID(ctx),
		"run_id", snap.RunID,
		"candidates", len(candidates),
		"metrics", len(metrics),
		"duration_ms", elapsed.Milliseconds(),
	)
	return elapsed, nil
}

// UpdateCandidateVerdicts 在阶段 2 大师研判完成后，按 run_id 与股票代码回写结论标签供历史复盘分析。
func (s *Store) UpdateCandidateVerdicts(ctx context.Context, runID string, verdicts map[string]string) error {
	if s == nil || s.db == nil || runID == "" || len(verdicts) == 0 {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	stmt, err := tx.PrepareContext(ctx, "UPDATE candidate_snapshots SET verdict=? WHERE run_id=? AND code=?")
	if err != nil {
		return err
	}
	defer stmt.Close()
	for code, verdict := range verdicts {
		if _, err := stmt.ExecContext(ctx, verdict, runID, code); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// QueryRecentSnapshots 查询指定大师最近 limit 次盘中/盘后大盘与情绪刷新轨迹。
func (s *Store) QueryRecentSnapshots(ctx context.Context, masterID string, limit int) ([]MarketSnapshotRow, error) {
	if s == nil || s.db == nil {
		return nil, nil
	}
	if limit <= 0 {
		limit = 20
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	rows, err := s.db.QueryContext(ctx, `
		SELECT run_id, trade_date, captured_at, session_state, master_id, mode,
			sh_pct, sz_pct, cyb_pct, total_amount_yi, limit_up_cnt, broken_cnt,
			limit_down_cnt, broken_rate_pct, max_lbc, total_ms
		FROM market_snapshots
		WHERE master_id=?
		ORDER BY captured_at DESC
		LIMIT ?`, masterID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]MarketSnapshotRow, 0, limit)
	for rows.Next() {
		var r MarketSnapshotRow
		if err := rows.Scan(
			&r.RunID, &r.TradeDate, &r.CapturedAt, &r.SessionState, &r.MasterID, &r.Mode,
			&r.SHPct, &r.SZPct, &r.CYBPct, &r.TotalAmountYi, &r.LimitUpCount, &r.BrokenCount,
			&r.LimitDownCnt, &r.BrokenRatePct, &r.MaxLBC, &r.TotalMS,
		); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}
