package market

import (
	"strings"
	"testing"
)

func TestExtractCode(t *testing.T) {
	cases := []struct {
		text string
		want string
	}{
		{text: "帮我看看 300059 今天为什么冲高回落", want: "300059"},
		{text: "688256 寒武纪趋势走坏了吗？", want: "688256"},
		{text: "920001 北交所首日表现", want: "920001"},
		{text: "2026年12月29日竞价三一战法怎么用", want: ""},
		{text: "订单号 12345678 不应被误识别", want: ""},
	}
	for _, tc := range cases {
		if got := ExtractCode(tc.text); got != tc.want {
			t.Fatalf("ExtractCode(%q) = %q，期望 %q", tc.text, got, tc.want)
		}
	}
}

func TestExtractFeaturesAndBuildKnowledgeQuery(t *testing.T) {
	snap := &StockSnapshot{
		CapturedAt:   "2026-12-29 14:30",
		SessionState: "盘中实时",
		Stock:        StockInfo{Code: "300059", Market: "sz", Name: "东方财富", Industry: "证券"},
		Quote:        LiveQuote{Price: 18.2, OpenPct: 3.5, PctChg: 4.1, AmountYi: 85.2},
		Intraday:     &IntradaySummary{HitLimitUp: true, BrokenLimitUp: true, PullbackFromHighPct: 5.8, Summary: "冲高炸板回落"},
		Breadth:      &MarketBreadth{TradeDate: "2026-12-29", LimitUpCount: 51, BrokenBoardCount: 9, LimitDownCount: 16, BrokenRatePct: 15.0, MaxConsecutive: 4},
	}
	features := ExtractFeatures(snap)
	if len(features) < 3 {
		t.Fatalf("未能提炼足够的盘面特征：%v", features)
	}
	query := BuildKnowledgeQuery("东方财富今天为什么冲高回落？", snap)
	if !strings.Contains(query, "炸板六原则") || !strings.Contains(query, "证券") {
		t.Fatalf("知识库联动检索词未包含炸板或证券逻辑：%q", query)
	}
}
