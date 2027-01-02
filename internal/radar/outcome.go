package radar

import (
	"context"
	"math"
	"slices"
	"strings"
	"time"

	"stock-dojo/internal/market"
	"stock-dojo/internal/tsstore"
)

// DefaultOutcomeHorizons 为默认盘后自动对账的交易日窗口（T+1 / T+3 / T+5）。
var DefaultOutcomeHorizons = []int{1, 3, 5}

// OutcomeEvalConfig 定义纯逻辑后验对账引擎的判定参数。
type OutcomeEvalConfig struct {
	NeutralBandPct float64 // 中性震荡带阈值（%，默认 2.0%，区间内记为 neutral）
	TakeProfitPct  float64 // 路径先触达参考止盈阈值（%，默认 +5.0%）
	StopLossPct    float64 // 路径先触达参考止损阈值（%，默认 -5.0%）
}

// DefaultOutcomeEvalConfig 返回短线实战默认的后验对账配置。
func DefaultOutcomeEvalConfig() OutcomeEvalConfig {
	return OutcomeEvalConfig{
		NeutralBandPct: 2.0,
		TakeProfitPct:  5.0,
		StopLossPct:    -5.0,
	}
}

// EvaluateSignalOutcome 使用纯逻辑计算单条决策信号在指定交易日窗口（T+N）的后验绩效。
// 窗口内交易日 K 线不足或基准价无效时返回 EvalStatus="unable"，绝不污染胜率分母。
func EvaluateSignalOutcome(sig tsstore.DecisionSignalRow, bars []market.DailyBar, horizonDays int, cfg OutcomeEvalConfig, evaluatedAt string) tsstore.SignalOutcomeRow {
	res := tsstore.SignalOutcomeRow{
		SignalID:    sig.SignalID,
		HorizonDays: horizonDays,
		EvalStatus:  "unable",
		EvaluatedAt: evaluatedAt,
	}
	if horizonDays <= 0 {
		res.UnableReason = "invalid_horizon"
		return res
	}
	if sig.AnchorPrice <= 0 {
		res.UnableReason = "missing_anchor_price"
		return res
	}

	// 1：筛选严格晚于信号交易日的后续已收盘日 K，并按交易日升序排列。
	var forward []market.DailyBar
	for _, b := range bars {
		if b.TradeDate > sig.TradeDate && b.Close > 0 {
			forward = append(forward, b)
		}
	}
	slices.SortFunc(forward, func(a, b market.DailyBar) int { return strings.Compare(a.TradeDate, b.TradeDate) })
	if len(forward) < horizonDays {
		res.UnableReason = "insufficient_forward_bars"
		return res
	}

	window := forward[:horizonDays]
	anchor := sig.AnchorPrice
	endBar := window[horizonDays-1]
	closeRet := round2Outcome((endBar.Close - anchor) / anchor * 100)

	// 2：扫描窗口内最高/最低价计算期间最大浮盈、最大回撤及路径先触达（first_hit）。
	maxFav := math.Inf(-1)
	maxAdv := math.Inf(1)
	firstHit := "none"
	firstHitDays := 0
	for idx, b := range window {
		hi := b.High
		if hi <= 0 {
			hi = b.Close
		}
		lo := b.Low
		if lo <= 0 {
			lo = b.Close
		}
		hiRet := (hi - anchor) / anchor * 100
		loRet := (lo - anchor) / anchor * 100
		if hiRet > maxFav {
			maxFav = hiRet
		}
		if loRet < maxAdv {
			maxAdv = loRet
		}
		if firstHit == "none" {
			hitSL := cfg.StopLossPct < 0 && loRet <= cfg.StopLossPct
			hitTP := cfg.TakeProfitPct > 0 && hiRet >= cfg.TakeProfitPct
			// 同一交易日同时触发止损与止盈时保守按先触及止损记账，防乐观偏差。
			if hitSL {
				firstHit = "stop_loss"
				firstHitDays = idx + 1
			} else if hitTP {
				firstHit = "take_profit"
				firstHitDays = idx + 1
			}
		}
	}

	// 3：按信号方向与中性带判定 hit / miss / neutral。
	band := math.Abs(cfg.NeutralBandPct)
	outcome := "neutral"
	switch sig.FinalVerdict {
	case "avoid", "reduce":
		if closeRet <= -band {
			outcome = "hit"
		} else if closeRet >= band {
			outcome = "miss"
		}
	default:
		if closeRet >= band {
			outcome = "hit"
		} else if closeRet <= -band {
			outcome = "miss"
		}
	}

	res.EvalStatus = "completed"
	res.UnableReason = ""
	res.Outcome = outcome
	res.CloseReturnPct = closeRet
	res.MaxFavorablePct = round2Outcome(maxFav)
	res.MaxAdversePct = round2Outcome(maxAdv)
	res.FirstHit = firstHit
	res.FirstHitDays = firstHitDays
	res.EndTradeDate = endBar.TradeDate
	return res
}

// BuildDecisionSignals 从一次正式大师重评报告提取可后验追踪的结构化决策信号。
func BuildDecisionSignals(report *Report, traceID string) []tsstore.DecisionSignalRow {
	if report == nil || report.Mode != "ai" || report.TradeDate == "" {
		return nil
	}
	if report.MarketView != nil && report.MarketView.Fallback {
		return nil
	}
	focusSet := map[string]bool{}
	for _, code := range report.FocusCodes {
		focusSet[code] = true
	}
	cycleStage := ""
	if report.MarketView != nil {
		cycleStage = report.MarketView.CycleStage
	}
	phase := ""
	if report.SessionGuide != nil {
		phase = report.SessionGuide.EffectivePhase
	}
	if phase == "" {
		phase = report.SessionState
	}

	nowNS := time.Now().UnixNano()
	var out []tsstore.DecisionSignalRow
	seen := map[string]bool{}
	appendCard := func(c CandidateCard) {
		if c.Code == "" || seen[c.Code] || c.Verdict == nil || c.Price <= 0 {
			return
		}
		seen[c.Code] = true
		rawVerdict := c.Verdict.RawVerdict
		if rawVerdict == "" {
			rawVerdict = c.Verdict.Verdict
		}
		dataQuality := c.DataQuality
		if dataQuality == "" {
			dataQuality = string(market.QualityOK)
		}
		out = append(out, tsstore.DecisionSignalRow{
			SignalID:        report.RunID + ":" + c.Code,
			RunID:           report.RunID,
			TraceID:         traceID,
			TradeDate:       report.TradeDate,
			CapturedAt:      report.CapturedAt,
			MasterID:        report.MasterID,
			Code:            c.Code,
			Name:            c.Name,
			SectorName:      c.SectorName,
			SessionPhase:    phase,
			CycleStage:      cycleStage,
			IsFocus:         focusSet[c.Code],
			IsWatchlist:     c.IsWatchlist,
			DataQuality:     dataQuality,
			RawVerdict:      rawVerdict,
			FinalVerdict:    c.Verdict.Verdict,
			GuardrailReason: c.Verdict.GuardrailReason,
			StrategyTag:     c.Verdict.StrategyTag,
			ObjectiveScore:  c.Score,
			AnchorPrice:     c.Price,
			InvalidSignal:   c.Verdict.InvalidSignal,
			Status:          "active",
			CreatedNS:       nowNS,
		})
	}
	for _, c := range report.Candidates {
		appendCard(c)
	}
	for _, c := range report.Watchlist {
		appendCard(c)
	}
	return out
}

// EvaluatePendingOutcomes 扫描 DuckDB 中待结清的决策信号，复用 SQLite 本地日 K 批量结算 T+1/T+3/T+5 绩效（0 额外外呼）。
func (s *Service) EvaluatePendingOutcomes(ctx context.Context) (completed int, unable int, err error) {
	if s == nil || s.TSStore == nil || s.Registry == nil {
		return 0, 0, nil
	}
	signals, err := s.TSStore.ListPendingDecisionSignals(ctx, 200)
	if err != nil || len(signals) == 0 {
		return 0, 0, err
	}
	cfg := DefaultOutcomeEvalConfig()
	evaluatedAt := s.shanghaiNow().Format("2006-01-02 15:04:05")
	barCache := map[string][]market.DailyBar{}
	var outcomes []tsstore.SignalOutcomeRow

	for _, sig := range signals {
		bars, ok := barCache[sig.Code]
		if !ok {
			bars, _ = s.Registry.GetRecentBars(ctx, sig.Code, 30)
			barCache[sig.Code] = bars
		}
		for _, h := range DefaultOutcomeHorizons {
			row := EvaluateSignalOutcome(sig, bars, h, cfg, evaluatedAt)
			outcomes = append(outcomes, row)
			if row.EvalStatus == "completed" {
				completed++
			} else {
				unable++
			}
		}
	}
	if err := s.TSStore.SaveSignalOutcomes(ctx, outcomes); err != nil {
		return 0, 0, err
	}
	return completed, unable, nil
}

func round2Outcome(v float64) float64 {
	return math.Round(v*100) / 100
}
