package tsstore

import (
	"testing"

	"stock-dojo/internal/market"
	"stock-dojo/internal/utils"
)

func TestDuckDBIntradayAndRadarSnapshots(t *testing.T) {
	ts, err := Open(t.Context(), ":memory:")
	if err != nil {
		t.Fatalf("打开内存 DuckDB 失败: %v", err)
	}
	defer ts.Close()

	points := map[string][]market.IntradayPoint{
		"300750": {
			{Minute: "09:30", Price: 250.0, AvgPrice: 250.0, Volume: 1200, Amount: 3e7, PctChg: 1.2},
			{Minute: "09:31", Price: 252.5, AvgPrice: 251.1, Volume: 1800, Amount: 4.5e7, PctChg: 2.2},
		},
	}
	rows, _, err := ts.SaveIntradayBatch(t.Context(), "2026-12-29", points)
	if err != nil || rows != 2 {
		t.Fatalf("写入分时点失败: rows=%d err=%v", rows, err)
	}

	older := map[string][]market.IntradayPoint{"300750": points["300750"][:1]}
	if rows, _, err := ts.SaveIntradayBatch(t.Context(), "2026-12-29", older); err != nil || rows != 0 {
		t.Fatalf("旧版分时应跳过写入: rows=%d err=%v", rows, err)
	}

	got, err := ts.QueryIntradayPoints(t.Context(), "2026-12-29", "300750")
	if err != nil || len(got) != 2 || got[1].AvgPrice != 251.1 {
		t.Fatalf("读取分时点异常: got=%+v err=%v", got, err)
	}

	snap := MarketSnapshotRow{
		RunID:         "run-001",
		TradeDate:     "2026-12-29",
		CapturedAt:    "2026-12-29 10:15:00",
		SessionState:  "盘中实时",
		MasterID:      "laiquyouxin",
		Mode:          "fast",
		SHPct:         0.65,
		TotalAmountYi: 11800,
		LimitUpCount:  68,
		MaxLBC:        5,
		TotalMS:       920,
	}
	cands := []CandidateSnapshotRow{
		{
			RunID:       "run-001",
			TradeDate:   "2026-12-29",
			CapturedAt:  snap.CapturedAt,
			MasterID:    "laiquyouxin",
			Code:        "300750",
			Name:        "宁德时代",
			TrackID:     "mainline_leader",
			IsWatchlist: true,
			Price:       252.5,
			PctChg:      2.2,
			Score:       84.5,
			Verdict:     "watch",
		},
	}
	metrics := []utils.EndpointMetric{
		{Provider: "eastmoney", Endpoint: "zt_pool", Calls: 3, Failures: 0, CacheHits: 1, AvgMS: 145.2, P95MS: 220.0, MaxMS: 220.0},
	}
	if _, err := ts.SaveRadarRun(t.Context(), snap, cands, metrics); err != nil {
		t.Fatalf("写入看板快照失败: %v", err)
	}
	if err := ts.UpdateCandidateVerdicts(t.Context(), "run-001", map[string]string{"300750": "focus"}); err != nil {
		t.Fatalf("回写大师结论失败: %v", err)
	}

	recent, err := ts.QueryRecentSnapshots(t.Context(), "laiquyouxin", 5)
	if err != nil || len(recent) != 1 || recent[0].LimitUpCount != 68 {
		t.Fatalf("查询历史快照异常: %+v err=%v", recent, err)
	}
	summary, err := ts.QueryAPIMetricsSummary(t.Context())
	if err != nil || len(summary) != 1 || summary[0].Endpoint != "zt_pool" {
		t.Fatalf("查询接口耗时聚合异常: %+v err=%v", summary, err)
	}
}
