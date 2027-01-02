package radar

import (
	"strings"
	"testing"

	"stock-dojo/internal/market"
	"stock-dojo/internal/portfolio"
)

func TestApplyDecisionGuardrailsAndExplanations(t *testing.T) {
	// 1：集合竞价阶段应收敛 focus 为 watch 并拦截激进即时买入文案。
	preReport := &Report{
		SessionState: "集合竞价",
		SessionGuide: &SessionGuide{EffectivePhase: "auction"},
		Indices:      []market.IndexQuote{{Code: "000001", Price: 3400}},
		Candidates: []CandidateCard{
			{
				Code:     "300750",
				Name:     "宁德时代",
				Price:    220.0,
				PctChg:   2.5,
				Turnover: 1.8,
				Factors:  []FactorScore{{Key: "trend", Label: "趋势结构", Score: 18, Weight: 0.25, Detail: "多头排列"}},
				Verdict: &MasterVerdict{
					Verdict:       "focus",
					VerdictLabel:  "重点观察",
					Thesis:        "电池龙头走强",
					ConfirmSignal: "开盘立即买入",
				},
			},
		},
	}
	ApplyDecisionGuardrails(preReport)
	c := preReport.Candidates[0]
	if c.Verdict.RawVerdict != "focus" || c.Verdict.Verdict != "watch" || c.Verdict.GuardrailReason == "" {
		t.Fatalf("竞价时段未触发护栏收敛: %+v", c.Verdict)
	}
	if strings.Contains(c.Verdict.ConfirmSignal, "立即买入") {
		t.Fatalf("竞价时段未拦截激进措辞: %q", c.Verdict.ConfirmSignal)
	}
	if c.Explanations == nil || len(c.Explanations.WhySelected) < 2 || len(c.Explanations.WhyNow) == 0 {
		t.Fatalf("选股解释分层缺失: %+v", c.Explanations)
	}

	// 2：盘中时段应拦截“今日收盘后复盘”时空错乱幻觉，且缺价时禁止入精选并返回 awaiting_evidence。
	intraReport := &Report{
		SessionState: "盘中实时",
		SessionGuide: &SessionGuide{EffectivePhase: "morning"},
		Indices:      []market.IndexQuote{{Code: "000001", Price: 3400}},
		Candidates: []CandidateCard{
			{
				Code:  "600519",
				Price: 0,
				Verdict: &MasterVerdict{
					Verdict: "focus",
					Thesis:  "今日收盘后复盘显示承接良好",
				},
			},
		},
	}
	ApplyDecisionGuardrails(intraReport)
	ic := intraReport.Candidates[0]
	if ic.Verdict.Verdict != "watch" || strings.Contains(ic.Verdict.Thesis, "今日收盘后") {
		t.Fatalf("盘中缺价或幻觉护栏未生效: %+v", ic.Verdict)
	}
	if ic.Explanations.WhyNow[0].Code != "awaiting_evidence" {
		t.Fatalf("缺价时 WhyNow 应诚实返回 awaiting_evidence: %+v", ic.Explanations.WhyNow)
	}
}

func TestComputePortfolioRiskFlagsHonestDegradation(t *testing.T) {
	// 1：多票同属同一板块触发板块红灯，单票 25% 正常。
	flags := ComputePortfolioRiskFlags(100000, []CandidateCard{
		{Code: "000001", Name: "票A", SectorName: "半导体", Price: 10, Position: &portfolio.PositionSummary{TotalShares: 2500, MarketValue: 25000}},
		{Code: "000002", Name: "票B", SectorName: "半导体", Price: 20, Position: &portfolio.PositionSummary{TotalShares: 2000, MarketValue: 40000}},
	})
	if flags.SingleStock.Status != "alert" || flags.SingleSector.Status != "alert" || flags.SingleSector.TopWeightPct != 65.0 {
		t.Fatalf("单票或板块集中度红灯判定异常: %+v", flags)
	}

	// 2：任一持仓缺价必须整体降级为 unavailable，绝不伪装正常。
	missingFlags := ComputePortfolioRiskFlags(100000, []CandidateCard{
		{Code: "000001", Name: "票A", SectorName: "半导体", Price: 10, Position: &portfolio.PositionSummary{TotalShares: 1000, MarketValue: 10000}},
		{Code: "000002", Name: "票B", SectorName: "半导体", Price: 0, Position: &portfolio.PositionSummary{TotalShares: 1000}},
	})
	if missingFlags.SingleStock.Status != "unavailable" || missingFlags.SingleSector.Status != "unavailable" || missingFlags.MissingPriceCount != 1 {
		t.Fatalf("缺价持仓未诚实降级: %+v", missingFlags)
	}

	// 3：任一持仓未分类时，单票正常但板块集中度必须降级为 unavailable。
	unclassFlags := ComputePortfolioRiskFlags(100000, []CandidateCard{
		{Code: "000001", Name: "票A", SectorName: "半导体", Price: 10, Position: &portfolio.PositionSummary{TotalShares: 1000, MarketValue: 10000}},
		{Code: "000002", Name: "票B", SectorName: "", Price: 10, Position: &portfolio.PositionSummary{TotalShares: 1000, MarketValue: 10000}},
	})
	if unclassFlags.SingleStock.Status != "ok" || unclassFlags.SingleSector.Status != "unavailable" || unclassFlags.UnclassifiedCount != 1 {
		t.Fatalf("未分类持仓板块集中度未诚实降级: %+v", unclassFlags)
	}
}
