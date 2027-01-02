package radar

import (
	"testing"

	"stock-dojo/internal/market"
	"stock-dojo/internal/tsstore"
)

func TestEvaluateSignalOutcomeNeutralBandFirstHitAndUnable(t *testing.T) {
	cfg := DefaultOutcomeEvalConfig()
	sig := tsstore.DecisionSignalRow{
		SignalID:     "run1:300750",
		TradeDate:    "2026-12-25",
		Code:         "300750",
		FinalVerdict: "focus",
		AnchorPrice:  100.0,
	}

	// 1：不足 3 个后续交易日时必须标为 unable，绝不污染胜率分母。
	barsShort := []market.DailyBar{
		{TradeDate: "2026-12-25", Close: 100.0},
		{TradeDate: "2026-12-26", High: 106.0, Low: 99.0, Close: 104.0},
	}
	outUnable := EvaluateSignalOutcome(sig, barsShort, 3, cfg, "2026-12-26 15:20:00")
	if outUnable.EvalStatus != "unable" || outUnable.UnableReason != "insufficient_forward_bars" {
		t.Fatalf("窗口不足时应返回 unable: %+v", outUnable)
	}

	// 2：先跌 -6% 触发止损、第 3 天反抽收 +3% 的路径，必须记录 first_hit=stop_loss 防止假胜率。
	barsWhip := []market.DailyBar{
		{TradeDate: "2026-12-26", High: 101.0, Low: 94.0, Close: 96.0},
		{TradeDate: "2026-12-29", High: 103.0, Low: 95.0, Close: 101.0},
		{TradeDate: "2026-12-30", High: 107.0, Low: 100.0, Close: 103.0},
	}
	outWhip := EvaluateSignalOutcome(sig, barsWhip, 3, cfg, "2026-12-30 15:20:00")
	if outWhip.EvalStatus != "completed" || outWhip.Outcome != "hit" || outWhip.CloseReturnPct != 3.0 ||
		outWhip.MaxFavorablePct != 7.0 || outWhip.MaxAdversePct != -6.0 ||
		outWhip.FirstHit != "stop_loss" || outWhip.FirstHitDays != 1 {
		t.Fatalf("路径先触达或收益指标错误: %+v", outWhip)
	}

	// 3：中性带（±2%）内判定为 neutral。
	barsFlat := []market.DailyBar{
		{TradeDate: "2026-12-26", High: 101.5, Low: 99.0, Close: 101.2},
	}
	outFlat := EvaluateSignalOutcome(sig, barsFlat, 1, cfg, "2026-12-26 15:20:00")
	if outFlat.Outcome != "neutral" {
		t.Fatalf("中性带内应判为 neutral: %+v", outFlat)
	}

	// 4：avoid 信号跌超 -2% 应判为 hit（成功避坑）。
	avoidSig := sig
	avoidSig.FinalVerdict = "avoid"
	barsDrop := []market.DailyBar{
		{TradeDate: "2026-12-26", High: 100.5, Low: 94.0, Close: 95.0},
	}
	outAvoid := EvaluateSignalOutcome(avoidSig, barsDrop, 1, cfg, "2026-12-26 15:20:00")
	if outAvoid.Outcome != "hit" || outAvoid.CloseReturnPct != -5.0 {
		t.Fatalf("回避信号下跌应判为 hit: %+v", outAvoid)
	}
}
