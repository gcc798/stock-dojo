package tsstore

import (
	"fmt"
	"testing"
	"time"

	"stock-dojo/internal/market"
	"stock-dojo/internal/infra"
)

func BenchmarkIntradayWithTraceWrites(b *testing.B) {
	for _, traceCount := range []int{0, 1, 4} {
		b.Run(fmt.Sprintf("traces_%d", traceCount), func(b *testing.B) {
			db, err := Open(b.Context(), ":memory:")
			if err != nil {
				b.Fatal(err)
			}
			// day 固定测试交易日
			const day = "2026-12-29"
			points := []market.IntradayPoint{{Minute: "09:30", Price: 10}, {Minute: "09:31", Price: 11}}
			series := map[string]IntradaySeries{"600000": {Source: "tencent", IntervalMinutes: 1, Points: points}}
			seq := 0
			for b.Loop() {
				for range traceCount {
					seq++
					db.SaveLLMTraceAsync(LLMTrace{TraceID: fmt.Sprintf("bench-%d", seq), Scene: "chat", CreatedNS: time.Now().UnixNano()}, nil)
				}
				if _, _, err := db.SaveIntradaySeries(b.Context(), day, series); err != nil {
					b.Fatal(err)
				}
			}
			if err := db.Close(); err != nil {
				b.Fatal(err)
			}
		})
	}
}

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
	metrics := []infra.EndpointMetric{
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

func TestIntradayLowerResolutionDoesNotReplaceFinerSeries(t *testing.T) {
	db, err := Open(t.Context(), ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	// day 固定测试交易日，code 固定测试标的代码
	const day, code = "2026-12-29", "600000"
	fine := IntradaySeries{Source: "tencent", IntervalMinutes: 1, Points: []market.IntradayPoint{
		{Minute: "09:30", Price: 10}, {Minute: "09:31", Price: 11},
	}}
	if n, _, err := db.SaveIntradaySeries(t.Context(), day, map[string]IntradaySeries{code: fine}); err != nil || n != 2 {
		t.Fatalf("写入细粒度分时失败: %d %v", n, err)
	}
	coarse := IntradaySeries{Source: "sina", IntervalMinutes: 5, Points: []market.IntradayPoint{{Minute: "09:35", Price: 12}}}
	if n, _, err := db.SaveIntradaySeries(t.Context(), day, map[string]IntradaySeries{code: coarse}); err != nil || n != 0 {
		t.Fatalf("粗粒度不应覆盖细粒度: %d %v", n, err)
	}
	if err := db.SaveOnDemandIntraday(t.Context(), day, code, coarse.Source, coarse.Points); err != nil {
		t.Fatal(err)
	}
	got, err := db.QueryIntradayPoints(t.Context(), day, code)
	if err != nil || len(got) != 2 || got[1].Minute != "09:31" {
		t.Fatalf("后台分时混入了按需粗粒度数据: %+v %v", got, err)
	}
}
