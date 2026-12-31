// Package tsstore 基于 DuckDB 管理盘中分钟分时、看板刷新轨迹与第三方接口耗时等时序分析数据。
package tsstore

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"time"

	_ "github.com/duckdb/duckdb-go/v2"

	"stock-dojo/internal/market"
	"stock-dojo/internal/utils"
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

// APIMetricSummary 汇总 DuckDB 中沉淀的第三方接口历史耗时与失败统计。
type APIMetricSummary struct {
	Provider   string  `json:"provider"`    // 服务商
	Endpoint   string  `json:"endpoint"`    // 接口标识
	TotalCalls int64   `json:"total_calls"` // 累计调用次数
	TotalFails int64   `json:"total_fails"` // 累计失败次数
	AvgMS      float64 `json:"avg_ms"`      // 平均耗时（毫秒）
	MaxP95MS   float64 `json:"max_p95_ms"`  // 历史最高 P95 耗时（毫秒）
}

// Store 封装单连接串行保护的 DuckDB 时序分析库，负责高频分时序列与看板历史快照的高效批量落库与聚合查询。
type Store struct {
	db   *sql.DB    // DuckDB 数据库连接句柄
	mu   sync.Mutex // 保护批量事务写入与表维护，避免多协程并发写锁竞争
	path string     // 数据库文件路径（测试可为 :memory:）
}

// Open 初始化 DuckDB 时序分析库并建表（不设置物理外键或 CHECK 约束）；path 为 ":memory:" 时创建内存库。
func Open(ctx context.Context, path string) (*Store, error) {
	if path != "" && path != ":memory:" {
		if dir := filepath.Dir(path); dir != "" && dir != "." {
			if err := os.MkdirAll(dir, 0o700); err != nil {
				return nil, fmt.Errorf("创建时序库目录 %s: %w", dir, err)
			}
		}
	}
	db, err := sql.Open("duckdb", path)
	if err != nil {
		return nil, fmt.Errorf("打开 DuckDB 时序库 %s: %w", path, err)
	}
	db.SetMaxOpenConns(1)
	s := &Store{db: db, path: path}
	if err := s.initSchema(ctx); err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}

// Close 关闭底层 DuckDB 连接并释放文件句柄。
func (s *Store) Close() error {
	if s == nil || s.db == nil {
		return nil
	}
	return s.db.Close()
}

func (s *Store) initSchema(ctx context.Context) error {
	stmts := []string{
		`CREATE TABLE IF NOT EXISTS intraday_points (
			trade_date VARCHAR NOT NULL,
			code VARCHAR NOT NULL,
			minute VARCHAR NOT NULL,
			price DOUBLE NOT NULL,
			avg_price DOUBLE NOT NULL,
			volume DOUBLE NOT NULL,
			amount DOUBLE NOT NULL,
			pct_chg DOUBLE NOT NULL,
			captured_ns BIGINT NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS market_snapshots (
			run_id VARCHAR NOT NULL,
			trade_date VARCHAR NOT NULL,
			captured_at VARCHAR NOT NULL,
			session_state VARCHAR NOT NULL,
			master_id VARCHAR NOT NULL,
			mode VARCHAR NOT NULL,
			sh_pct DOUBLE NOT NULL,
			sz_pct DOUBLE NOT NULL,
			cyb_pct DOUBLE NOT NULL,
			total_amount_yi DOUBLE NOT NULL,
			limit_up_cnt INTEGER NOT NULL,
			broken_cnt INTEGER NOT NULL,
			limit_down_cnt INTEGER NOT NULL,
			broken_rate_pct DOUBLE NOT NULL,
			max_lbc INTEGER NOT NULL,
			total_ms BIGINT NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS candidate_snapshots (
			run_id VARCHAR NOT NULL,
			trade_date VARCHAR NOT NULL,
			captured_at VARCHAR NOT NULL,
			master_id VARCHAR NOT NULL,
			code VARCHAR NOT NULL,
			name VARCHAR NOT NULL,
			track_id VARCHAR NOT NULL,
			is_watchlist BOOLEAN NOT NULL,
			price DOUBLE NOT NULL,
			pct_chg DOUBLE NOT NULL,
			est_vol_ratio DOUBLE NOT NULL,
			turnover DOUBLE NOT NULL,
			amount_yi DOUBLE NOT NULL,
			main_flow_wan DOUBLE NOT NULL,
			score DOUBLE NOT NULL,
			verdict VARCHAR NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS api_call_metrics (
			run_id VARCHAR NOT NULL,
			captured_at VARCHAR NOT NULL,
			provider VARCHAR NOT NULL,
			endpoint VARCHAR NOT NULL,
			calls BIGINT NOT NULL,
			failures BIGINT NOT NULL,
			cache_hits BIGINT NOT NULL,
			avg_ms DOUBLE NOT NULL,
			p95_ms DOUBLE NOT NULL,
			max_ms DOUBLE NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS llm_traces (
			trace_id VARCHAR NOT NULL,
			req_id VARCHAR NOT NULL,
			scene VARCHAR NOT NULL,
			master_id VARCHAR NOT NULL,
			chat_id VARCHAR NOT NULL,
			chat_title VARCHAR NOT NULL,
			stock_code VARCHAR NOT NULL,
			stock_name VARCHAR NOT NULL,
			source_scene VARCHAR NOT NULL,
			provider VARCHAR NOT NULL,
			model VARCHAR NOT NULL,
			thinking BOOLEAN NOT NULL,
			skills_json VARCHAR NOT NULL,
			tools_json VARCHAR NOT NULL,
			llm_step_cnt INTEGER NOT NULL,
			tool_call_cnt INTEGER NOT NULL,
			ttft_ms BIGINT NOT NULL,
			total_ms BIGINT NOT NULL,
			cache_hit_tokens INTEGER NOT NULL,
			cache_miss_tokens INTEGER NOT NULL,
			output_tokens INTEGER NOT NULL,
			total_tokens INTEGER NOT NULL,
			est_cost_rmb DOUBLE NOT NULL,
			status VARCHAR NOT NULL,
			error_msg VARCHAR NOT NULL,
			input_preview VARCHAR NOT NULL,
			output_preview VARCHAR NOT NULL,
			rating INTEGER NOT NULL,
			review_note VARCHAR NOT NULL,
			started_at VARCHAR NOT NULL,
			created_ns BIGINT NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS llm_observations (
			obs_id VARCHAR NOT NULL,
			trace_id VARCHAR NOT NULL,
			seq INTEGER NOT NULL,
			kind VARCHAR NOT NULL,
			name VARCHAR NOT NULL,
			model VARCHAR NOT NULL,
			thinking BOOLEAN NOT NULL,
			started_offset_ms BIGINT NOT NULL,
			duration_ms BIGINT NOT NULL,
			ttft_ms BIGINT NOT NULL,
			cache_hit_tokens INTEGER NOT NULL,
			cache_miss_tokens INTEGER NOT NULL,
			output_tokens INTEGER NOT NULL,
			finish_reason VARCHAR NOT NULL,
			status VARCHAR NOT NULL,
			error_msg VARCHAR NOT NULL,
			input_text VARCHAR NOT NULL,
			reasoning_text VARCHAR NOT NULL,
			output_text VARCHAR NOT NULL,
			truncated BOOLEAN NOT NULL
		)`,
	}
	for _, stmt := range stmts {
		if _, err := s.db.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("初始化 DuckDB 表结构: %w", err)
		}
	}
	return nil
}

// SaveIntradayBatch 在单事务内按 (trade_date, code) 幂等替换并批量写入多只股票的当日分时分钟序列。
func (s *Store) SaveIntradayBatch(ctx context.Context, tradeDate string, series map[string][]market.IntradayPoint) (int, time.Duration, error) {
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
		INSERT INTO intraday_points(trade_date, code, minute, price, avg_price, volume, amount, pct_chg, captured_ns)
		VALUES(?,?,?,?,?,?,?,?,?)`)
	if err != nil {
		return 0, time.Since(started), err
	}
	defer insStmt.Close()

	nowNS := time.Now().UnixNano()
	totalRows := 0
	for code, points := range series {
		if code == "" || len(points) == 0 {
			continue
		}
		var latestMinute sql.NullString
		var currentPoints int
		if err := tx.QueryRowContext(ctx, "SELECT MAX(minute), COUNT(*) FROM intraday_points WHERE trade_date=? AND code=?",
			tradeDate, code).Scan(&latestMinute, &currentPoints); err != nil {
			return 0, time.Since(started), err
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
			if _, err := insStmt.ExecContext(ctx, tradeDate, code, pt.Minute, pt.Price, pt.AvgPrice, pt.Volume, pt.Amount, pt.PctChg, nowNS); err != nil {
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
		"req_id", utils.RequestID(ctx),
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

// SaveRadarRun 在单事务内批量落库一次看板刷新的大盘情绪、候选标的快照及第三方接口耗时指标。
func (s *Store) SaveRadarRun(ctx context.Context, snap MarketSnapshotRow, candidates []CandidateSnapshotRow, metrics []utils.EndpointMetric) (time.Duration, error) {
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
		"req_id", utils.RequestID(ctx),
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

// QueryAPIMetricsSummary 使用 DuckDB 聚合查询历史第三方接口平均耗时与最高 P95 耗时。
func (s *Store) QueryAPIMetricsSummary(ctx context.Context) ([]APIMetricSummary, error) {
	if s == nil || s.db == nil {
		return nil, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	rows, err := s.db.QueryContext(ctx, `
		SELECT provider, endpoint,
			CAST(MAX(calls) AS BIGINT) AS total_calls,
			CAST(MAX(failures) AS BIGINT) AS total_fails,
			ROUND(AVG(avg_ms), 1) AS avg_ms,
			ROUND(MAX(p95_ms), 1) AS max_p95_ms
		FROM api_call_metrics
		GROUP BY provider, endpoint
		ORDER BY max_p95_ms DESC, provider, endpoint`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []APIMetricSummary
	for rows.Next() {
		var m APIMetricSummary
		if err := rows.Scan(&m.Provider, &m.Endpoint, &m.TotalCalls, &m.TotalFails, &m.AvgMS, &m.MaxP95MS); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}
