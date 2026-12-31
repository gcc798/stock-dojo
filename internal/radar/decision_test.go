package radar

import (
	"testing"
	"time"

	"stock-dojo/internal/market"
)

func TestSelectFocusCandidatesZeroForcePolicy(t *testing.T) {
	// 场景 1：退潮期即使存在高分标的也绝不硬推荐。
	retreatReport := &Report{
		MarketView: &MasterMarketView{CycleStage: "退潮防守", Fallback: true},
		Candidates: []CandidateCard{
			{Code: "300059", Name: "东方财富", Score: 85.0},
		},
	}
	codes, noBuy, reason := SelectFocusCandidates(retreatReport)
	if !noBuy || len(codes) != 0 || reason == "" {
		t.Fatalf("退潮期应严格不推荐新股: codes=%v noBuy=%v reason=%q", codes, noBuy, reason)
	}

	// 场景 2：正常分化期过滤监管红牌、炸板与低分股，仅保留真正达标的焦点（最多 3 只）。
	normalReport := &Report{
		MarketView: &MasterMarketView{CycleStage: "情绪发酵", Fallback: true},
		Breadth:    &market.MarketBreadth{LimitUpCount: 65, BrokenRatePct: 18, LimitDownCount: 3},
		Candidates: []CandidateCard{
			{Code: "600001", Name: "监管标的", Score: 92.0, Monitor: &market.AbnormalMonitorItem{Label: "严重异动"}},
			{Code: "600002", Name: "炸板标的", Score: 88.0, Intraday: &market.IntradaySummary{BrokenLimitUp: true}},
			{Code: "600003", Name: "合格核心A", Score: 82.0, Intraday: &market.IntradaySummary{AboveVWAPPct: 1.5}},
			{Code: "600004", Name: "合格核心B", Score: 75.0, Intraday: &market.IntradaySummary{AboveVWAPPct: 0.4}},
			{Code: "600005", Name: "普通偏低", Score: 61.0},
		},
	}
	codes, noBuy, _ = SelectFocusCandidates(normalReport)
	if noBuy || len(codes) != 2 || codes[0] != "600003" || codes[1] != "600004" {
		t.Fatalf("焦点筛选结果不符合宁缺毋滥预期: codes=%v noBuy=%v", codes, noBuy)
	}
}

func TestBuildSessionGuideAutoAndManual(t *testing.T) {
	tz := time.FixedZone("Asia/Shanghai", 8*3600)
	morningTime := time.Date(2026, 12, 29, 9, 45, 0, 0, tz) // 周二 09:45
	autoGuide := BuildSessionGuide("auto", morningTime)
	if autoGuide.EffectivePhase != "morning" {
		t.Fatalf("09:45 自动模式应识别为 morning，实际 %s", autoGuide.EffectivePhase)
	}

	manualGuide := BuildSessionGuide("auction", morningTime)
	if manualGuide.Mode != "auction" || manualGuide.EffectivePhase != "auction" {
		t.Fatalf("手动切换为 auction 失败: %+v", manualGuide)
	}
}
