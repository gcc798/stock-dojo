package tsstore

import (
	"context"
	"fmt"
	"math"
	"strings"
)

// DecisionSignalRow 表示写入 DuckDB 的单条结构化大师决策信号（供 T+1/T+3/T+5 后验对账）。
type DecisionSignalRow struct {
	SignalID        string  `json:"signal_id"`        // 唯一信号 ID（run_id:code）
	RunID           string  `json:"run_id"`           // 关联看板刷新批次 ID
	TraceID         string  `json:"trace_id"`         // 关联 LLM Trace ID，便于复盘跳转
	TradeDate       string  `json:"trade_date"`       // 信号归属权威交易日（YYYY-MM-DD）
	CapturedAt      string  `json:"captured_at"`      // 信号生成上海时间（YYYY-MM-DD HH:MM:SS）
	MasterID        string  `json:"master_id"`        // 大师 ID
	Code            string  `json:"code"`             // 6 位 A 股代码
	Name            string  `json:"name"`             // 股票简称
	SectorName      string  `json:"sector_name"`      // 所属行业或主线题材
	SessionPhase    string  `json:"session_phase"`    // 交易时段（auction/morning/intraday/closed）
	CycleStage      string  `json:"cycle_stage"`      // 当时大盘情绪周期
	IsFocus         bool    `json:"is_focus"`         // 是否入选精选 FocusCodes
	IsWatchlist     bool    `json:"is_watchlist"`     // 是否为用户自选股
	DataQuality     string  `json:"data_quality"`     // 输入数据质量（ok/partial/degraded）
	RawVerdict      string  `json:"raw_verdict"`      // 护栏前模型原始结论
	FinalVerdict    string  `json:"final_verdict"`    // 护栏后正式发布结论（focus/watch/avoid/hold/reduce）
	GuardrailReason string  `json:"guardrail_reason"` // 若触发护栏降级/修正，记录具体原因
	StrategyTag     string  `json:"strategy_tag"`     // 命中的战法标签
	ObjectiveScore  float64 `json:"objective_score"`  // 客观预筛得分
	AnchorPrice     float64 `json:"anchor_price"`     // 发出信号时的基准价格（元）
	InvalidSignal   string  `json:"invalid_signal"`   // 结构化失效/防守条件文本
	Status          string  `json:"status"`           // 生命周期状态：active / completed / expired
	CreatedNS       int64   `json:"created_ns"`       // 创建纳秒时间戳
}

// SignalOutcomeRow 表示单条决策信号在指定交易日窗口（T+1/T+3/T+5）的后验对账结果。
type SignalOutcomeRow struct {
	SignalID        string  `json:"signal_id"`         // 关联信号 ID
	HorizonDays     int     `json:"horizon_days"`      // 评估窗口交易日数：1 / 3 / 5
	EvalStatus      string  `json:"eval_status"`       // completed（已结清）/ unable（缺日K或未满窗口，不计入分母）
	UnableReason    string  `json:"unable_reason"`     // unable 原因（如 insufficient_forward_bars）
	Outcome         string  `json:"outcome"`           // hit / miss / neutral（仅 completed 有效）
	CloseReturnPct  float64 `json:"close_return_pct"`  // 第 N 交易日收盘相对基准价涨跌幅（%）
	MaxFavorablePct float64 `json:"max_favorable_pct"` // 窗口内最高价相对基准价的最大浮盈（%）
	MaxAdversePct   float64 `json:"max_adverse_pct"`   // 窗口内最低价相对基准价的最大回撤（%）
	FirstHit        string  `json:"first_hit"`         // 路径先触达：take_profit / stop_loss / none
	FirstHitDays    int     `json:"first_hit_days"`    // 首次触达止盈或止损的交易日数
	EndTradeDate    string  `json:"end_trade_date"`    // 第 N 个评估交易日日期（YYYY-MM-DD）
	EvaluatedAt     string  `json:"evaluated_at"`      // 对账结算时间（Asia/Shanghai）
}

// SignalWithOutcome 聚合单条决策信号及其指定窗口的后验结果，供复盘列表展示。
type SignalWithOutcome struct {
	DecisionSignalRow
	HorizonDays     int     `json:"horizon_days"`
	EvalStatus      string  `json:"eval_status"`
	UnableReason    string  `json:"unable_reason,omitempty"`
	Outcome         string  `json:"outcome,omitempty"`
	CloseReturnPct  float64 `json:"close_return_pct"`
	MaxFavorablePct float64 `json:"max_favorable_pct"`
	MaxAdversePct   float64 `json:"max_adverse_pct"`
	FirstHit        string  `json:"first_hit,omitempty"`
	FirstHitDays    int     `json:"first_hit_days,omitempty"`
	EndTradeDate    string  `json:"end_trade_date,omitempty"`
}

// OutcomeFilter 定义后验绩效统计与明细查询条件。
type OutcomeFilter struct {
	MasterID     string
	FinalVerdict string
	SessionPhase string
	CycleStage   string
	HorizonDays  int
	FocusOnly    bool
	Limit        int
}

// OutcomeGroupStat 汇总某一维度分组（如按时段、大盘周期、战法）的后验胜率与校准建议。
type OutcomeGroupStat struct {
	GroupKey        string  `json:"group_key"`         // 分组名称
	TotalSignals    int     `json:"total_signals"`     // 信号总数
	CompletedCount  int     `json:"completed_count"`   // 已结清样本数（分母）
	UnableCount     int     `json:"unable_count"`      // 待结清/缺数样本数（不入分母）
	HitCount        int     `json:"hit_count"`         // 命中数
	MissCount       int     `json:"miss_count"`        // 失误数
	NeutralCount    int     `json:"neutral_count"`     // 中性震荡数
	HitRatePct      float64 `json:"hit_rate_pct"`      // 胜率（%）：hit / completed
	AvgCloseRetPct  float64 `json:"avg_close_ret_pct"` // 平均收盘收益率（%）
	AvgMaxFavPct    float64 `json:"avg_max_fav_pct"`   // 平均期间最大浮盈（%）
	AvgMaxAdvPct    float64 `json:"avg_max_adv_pct"`   // 平均期间最大回撤（%）
	FirstHitTPPct   float64 `json:"first_hit_tp_pct"`  // 路径先触达止盈占比（%）
	CalibrationHint string  `json:"calibration_hint"`  // 最小样本门槛(>=10)校准提示：insufficient / upgrade / downgrade / stable
}

// OutcomeStatsSummary 汇总全局后验表现、分维度下钻与高频失误案例。
type OutcomeStatsSummary struct {
	HorizonDays  int                 `json:"horizon_days"`
	Overall      OutcomeGroupStat    `json:"overall"`
	BySession    []OutcomeGroupStat  `json:"by_session"`
	ByCycle      []OutcomeGroupStat  `json:"by_cycle"`
	ByStrategy   []OutcomeGroupStat  `json:"by_strategy"`
	ByQuality    []OutcomeGroupStat  `json:"by_quality"`
	TopMissCases []SignalWithOutcome `json:"top_miss_cases"`
}

// SaveDecisionSignals 幂等批量写入决策信号，同一 signal_id 覆盖更新。
func (s *Store) SaveDecisionSignals(ctx context.Context, rows []DecisionSignalRow) error {
	if s == nil || len(rows) == 0 {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	for _, r := range rows {
		if r.SignalID == "" {
			continue
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM decision_signals WHERE signal_id = ?`, r.SignalID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO decision_signals (
				signal_id, run_id, trace_id, trade_date, captured_at, master_id, code, name, sector_name,
				session_phase, cycle_stage, is_focus, is_watchlist, data_quality, raw_verdict, final_verdict,
				guardrail_reason, strategy_tag, objective_score, anchor_price, invalid_signal, status, created_ns
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		`,
			r.SignalID, r.RunID, r.TraceID, r.TradeDate, r.CapturedAt, r.MasterID, r.Code, r.Name, r.SectorName,
			r.SessionPhase, r.CycleStage, r.IsFocus, r.IsWatchlist, r.DataQuality, r.RawVerdict, r.FinalVerdict,
			r.GuardrailReason, r.StrategyTag, r.ObjectiveScore, r.AnchorPrice, r.InvalidSignal, r.Status, r.CreatedNS,
		); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// ListPendingDecisionSignals 返回尚未完成全部 T+1/T+3/T+5 结算的活跃信号列表。
func (s *Store) ListPendingDecisionSignals(ctx context.Context, limit int) ([]DecisionSignalRow, error) {
	if s == nil {
		return nil, nil
	}
	if limit <= 0 {
		limit = 200
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	rows, err := s.db.QueryContext(ctx, `
		SELECT d.signal_id, d.run_id, d.trace_id, d.trade_date, d.captured_at, d.master_id, d.code, d.name, d.sector_name,
		       d.session_phase, d.cycle_stage, d.is_focus, d.is_watchlist, d.data_quality, d.raw_verdict, d.final_verdict,
		       d.guardrail_reason, d.strategy_tag, d.objective_score, d.anchor_price, d.invalid_signal, d.status, d.created_ns
		FROM decision_signals d
		WHERE (
			SELECT COUNT(*) FROM signal_outcomes o
			WHERE o.signal_id = d.signal_id AND o.eval_status = 'completed' AND o.horizon_days IN (1, 3, 5)
		) < 3
		ORDER BY d.created_ns DESC
		LIMIT ?
	`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []DecisionSignalRow
	for rows.Next() {
		var r DecisionSignalRow
		if err := rows.Scan(
			&r.SignalID, &r.RunID, &r.TraceID, &r.TradeDate, &r.CapturedAt, &r.MasterID, &r.Code, &r.Name, &r.SectorName,
			&r.SessionPhase, &r.CycleStage, &r.IsFocus, &r.IsWatchlist, &r.DataQuality, &r.RawVerdict, &r.FinalVerdict,
			&r.GuardrailReason, &r.StrategyTag, &r.ObjectiveScore, &r.AnchorPrice, &r.InvalidSignal, &r.Status, &r.CreatedNS,
		); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// SaveSignalOutcomes 按 (signal_id, horizon_days) 幂等写入后验对账结果。
func (s *Store) SaveSignalOutcomes(ctx context.Context, rows []SignalOutcomeRow) error {
	if s == nil || len(rows) == 0 {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	for _, r := range rows {
		if r.SignalID == "" || r.HorizonDays <= 0 {
			continue
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM signal_outcomes WHERE signal_id = ? AND horizon_days = ?`, r.SignalID, r.HorizonDays); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO signal_outcomes (
				signal_id, horizon_days, eval_status, unable_reason, outcome,
				close_return_pct, max_favorable_pct, max_adverse_pct,
				first_hit, first_hit_days, end_trade_date, evaluated_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		`,
			r.SignalID, r.HorizonDays, r.EvalStatus, r.UnableReason, r.Outcome,
			r.CloseReturnPct, r.MaxFavorablePct, r.MaxAdversePct,
			r.FirstHit, r.FirstHitDays, r.EndTradeDate, r.EvaluatedAt,
		); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// ListSignalOutcomes 查询决策信号及指定窗口的后验对账明细。
func (s *Store) ListSignalOutcomes(ctx context.Context, filter OutcomeFilter) ([]SignalWithOutcome, error) {
	if s == nil {
		return nil, nil
	}
	horizon := filter.HorizonDays
	if horizon <= 0 {
		horizon = 3
	}
	limit := filter.Limit
	if limit <= 0 {
		limit = 100
	}

	conds := []string{"1=1"}
	args := []any{horizon}
	if filter.MasterID != "" {
		conds = append(conds, "d.master_id = ?")
		args = append(args, filter.MasterID)
	}
	if filter.FinalVerdict != "" {
		conds = append(conds, "d.final_verdict = ?")
		args = append(args, filter.FinalVerdict)
	}
	if filter.SessionPhase != "" {
		conds = append(conds, "d.session_phase = ?")
		args = append(args, filter.SessionPhase)
	}
	if filter.CycleStage != "" {
		conds = append(conds, "d.cycle_stage = ?")
		args = append(args, filter.CycleStage)
	}
	if filter.FocusOnly {
		conds = append(conds, "d.is_focus = true")
	}
	args = append(args, limit)

	s.mu.Lock()
	defer s.mu.Unlock()

	query := fmt.Sprintf(`
		SELECT d.signal_id, d.run_id, d.trace_id, d.trade_date, d.captured_at, d.master_id, d.code, d.name, d.sector_name,
		       d.session_phase, d.cycle_stage, d.is_focus, d.is_watchlist, d.data_quality, d.raw_verdict, d.final_verdict,
		       d.guardrail_reason, d.strategy_tag, d.objective_score, d.anchor_price, d.invalid_signal, d.status, d.created_ns,
		       COALESCE(o.horizon_days, ?), COALESCE(o.eval_status, 'unable'), COALESCE(o.unable_reason, 'pending_evaluation'),
		       COALESCE(o.outcome, ''), COALESCE(o.close_return_pct, 0), COALESCE(o.max_favorable_pct, 0),
		       COALESCE(o.max_adverse_pct, 0), COALESCE(o.first_hit, ''), COALESCE(o.first_hit_days, 0), COALESCE(o.end_trade_date, '')
		FROM decision_signals d
		LEFT JOIN signal_outcomes o ON d.signal_id = o.signal_id AND o.horizon_days = ?
		WHERE %s
		ORDER BY d.created_ns DESC
		LIMIT ?
	`, strings.Join(conds, " AND "))

	fullArgs := append([]any{horizon}, args...)
	rows, err := s.db.QueryContext(ctx, query, fullArgs...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []SignalWithOutcome
	for rows.Next() {
		var r SignalWithOutcome
		if err := rows.Scan(
			&r.SignalID, &r.RunID, &r.TraceID, &r.TradeDate, &r.CapturedAt, &r.MasterID, &r.Code, &r.Name, &r.SectorName,
			&r.SessionPhase, &r.CycleStage, &r.IsFocus, &r.IsWatchlist, &r.DataQuality, &r.RawVerdict, &r.FinalVerdict,
			&r.GuardrailReason, &r.StrategyTag, &r.ObjectiveScore, &r.AnchorPrice, &r.InvalidSignal, &r.Status, &r.CreatedNS,
			&r.HorizonDays, &r.EvalStatus, &r.UnableReason, &r.Outcome, &r.CloseReturnPct, &r.MaxFavorablePct,
			&r.MaxAdversePct, &r.FirstHit, &r.FirstHitDays, &r.EndTradeDate,
		); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// QueryOutcomeStats 计算多维后验绩效汇总、最小样本门槛校准建议与高频吃面案例。
func (s *Store) QueryOutcomeStats(ctx context.Context, filter OutcomeFilter) (OutcomeStatsSummary, error) {
	if filter.HorizonDays <= 0 {
		filter.HorizonDays = 3
	}
	if filter.Limit <= 0 {
		filter.Limit = 500
	}
	items, err := s.ListSignalOutcomes(ctx, filter)
	if err != nil {
		return OutcomeStatsSummary{}, err
	}
	summary := OutcomeStatsSummary{
		HorizonDays: filter.HorizonDays,
		Overall:     aggregateOutcomeGroup("overall", items),
		BySession:   aggregateOutcomeBy(items, func(it SignalWithOutcome) string { return nonEmptyLabel(it.SessionPhase, "unknown") }),
		ByCycle:     aggregateOutcomeBy(items, func(it SignalWithOutcome) string { return nonEmptyLabel(it.CycleStage, "未标注周期") }),
		ByStrategy:  aggregateOutcomeBy(items, func(it SignalWithOutcome) string { return nonEmptyLabel(it.StrategyTag, "未标注战法") }),
		ByQuality:   aggregateOutcomeBy(items, func(it SignalWithOutcome) string { return nonEmptyLabel(it.DataQuality, "unknown") }),
	}
	for _, it := range items {
		if it.EvalStatus == "completed" && it.Outcome == "miss" {
			summary.TopMissCases = append(summary.TopMissCases, it)
			if len(summary.TopMissCases) >= 10 {
				break
			}
		}
	}
	return summary, nil
}

func aggregateOutcomeBy(items []SignalWithOutcome, keyFn func(SignalWithOutcome) string) []OutcomeGroupStat {
	buckets := map[string][]SignalWithOutcome{}
	order := []string{}
	for _, it := range items {
		k := keyFn(it)
		if _, ok := buckets[k]; !ok {
			order = append(order, k)
		}
		buckets[k] = append(buckets[k], it)
	}
	out := make([]OutcomeGroupStat, 0, len(order))
	for _, k := range order {
		out = append(out, aggregateOutcomeGroup(k, buckets[k]))
	}
	return out
}

func aggregateOutcomeGroup(key string, items []SignalWithOutcome) OutcomeGroupStat {
	stat := OutcomeGroupStat{
		GroupKey:     key,
		TotalSignals: len(items),
	}
	var sumClose, sumFav, sumAdv float64
	var tpFirst int
	for _, it := range items {
		if it.EvalStatus != "completed" {
			stat.UnableCount++
			continue
		}
		stat.CompletedCount++
		sumClose += it.CloseReturnPct
		sumFav += it.MaxFavorablePct
		sumAdv += it.MaxAdversePct
		if it.FirstHit == "take_profit" {
			tpFirst++
		}
		switch it.Outcome {
		case "hit":
			stat.HitCount++
		case "miss":
			stat.MissCount++
		default:
			stat.NeutralCount++
		}
	}
	if stat.CompletedCount > 0 {
		denom := float64(stat.CompletedCount)
		stat.HitRatePct = math.Round(float64(stat.HitCount)/denom*10000) / 100
		stat.AvgCloseRetPct = math.Round(sumClose/denom*100) / 100
		stat.AvgMaxFavPct = math.Round(sumFav/denom*100) / 100
		stat.AvgMaxAdvPct = math.Round(sumAdv/denom*100) / 100
		stat.FirstHitTPPct = math.Round(float64(tpFirst)/denom*10000) / 100
	}
	switch {
	case stat.CompletedCount < 10:
		stat.CalibrationHint = "insufficient"
	case stat.HitRatePct >= 60:
		stat.CalibrationHint = "upgrade"
	case stat.HitRatePct <= 40:
		stat.CalibrationHint = "downgrade"
	default:
		stat.CalibrationHint = "stable"
	}
	return stat
}

func nonEmptyLabel(val, fallback string) string {
	val = strings.TrimSpace(val)
	if val == "" {
		return fallback
	}
	return val
}
