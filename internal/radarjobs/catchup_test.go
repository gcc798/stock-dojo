package radarjobs

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"stock-dojo/internal/knowledge"
	"stock-dojo/internal/market"
	"stock-dojo/internal/radar"
	"stock-dojo/internal/store"
)

type stubCatchupMarket struct {
	fuyaoConfigured bool
	hasFuyao        bool
	latestDate      string
	indexCalls      atomic.Int32
}

func (s *stubCatchupMarket) FuyaoConfigured() bool { return s.fuyaoConfigured }
func (s *stubCatchupMarket) HasFuyao() bool        { return s.hasFuyao }
func (s *stubCatchupMarket) FetchIndicesWithDate(context.Context) ([]market.IndexQuote, string, error) {
	s.indexCalls.Add(1)
	return []market.IndexQuote{{Code: "000001", Name: "上证指数", Price: 3400}}, s.latestDate, nil
}

func TestRunCatchupBoundedGapUpToDatePeakAndFuyaoStop(t *testing.T) {
	loc := time.FixedZone("Asia/Shanghai", 8*3600)
	afterClose := time.Date(2027, 1, 2, 20, 0, 0, 0, loc) // 非盘中时段（周六晚）
	intraday := time.Date(2027, 1, 4, 10, 30, 0, 0, loc)  // 工作日盘中高峰

	db, err := store.Open(t.Context(), ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	cfg := Config{MasterID: knowledge.DefaultMasterID, CatchupOnStart: true}
	svc := &radar.Service{Masters: knowledge.NewMasterRegistry(knowledge.DefaultMaster()), MarketClient: market.NewClient(), RadarStore: db}

	// 1：盘中高峰期直接跳过，零外呼。
	m := New(t.Context(), svc, cfg)
	defer m.Close()
	peakClient := &stubCatchupMarket{fuyaoConfigured: true, hasFuyao: true, latestDate: "2027-01-04"}
	var poolCalls atomic.Int32
	if got := m.runCatchup(t.Context(), cfg, peakClient, CatchupDeps{
		LatestPoolDate: func(context.Context) string { return "2026-12-01" },
		SyncPools:      func(context.Context) error { poolCalls.Add(1); return nil },
	}, intraday); got != "" || peakClient.indexCalls.Load() != 0 || poolCalls.Load() != 0 {
		t.Fatalf("盘中高峰应跳过补录: got=%q idx=%d pool=%d", got, peakClient.indexCalls.Load(), poolCalls.Load())
	}

	// 2：扶摇不可用（熔断或日额度用尽）直接止损，零外呼。
	downClient := &stubCatchupMarket{fuyaoConfigured: true, hasFuyao: false, latestDate: "2026-12-31"}
	if got := m.runCatchup(t.Context(), cfg, downClient, CatchupDeps{
		LatestPoolDate: func(context.Context) string { return "2026-12-01" },
		SyncPools:      func(context.Context) error { poolCalls.Add(1); return nil },
	}, afterClose); got != "" || downClient.indexCalls.Load() != 0 || poolCalls.Load() != 0 {
		t.Fatalf("扶摇不可用时应直接跳过补录: got=%q idx=%d pool=%d", got, downClient.indexCalls.Load(), poolCalls.Load())
	}

	// 3：本地已是最新交易日，仅 1 次锚点检查，不触发票池同步与看板采集。
	freshClient := &stubCatchupMarket{fuyaoConfigured: true, hasFuyao: true, latestDate: "2026-12-31"}
	if got := m.runCatchup(t.Context(), cfg, freshClient, CatchupDeps{
		LatestPoolDate:  func(context.Context) string { return "2026-12-31" },
		LatestRadarDate: func(context.Context, string) string { return "2026-12-31" },
		SyncPools:       func(context.Context) error { poolCalls.Add(1); return nil },
	}, afterClose); got != "2026-12-31" || freshClient.indexCalls.Load() != 1 || poolCalls.Load() != 0 {
		t.Fatalf("本地已最新时不应重复补录: got=%q idx=%d pool=%d", got, freshClient.indexCalls.Load(), poolCalls.Load())
	}
	if status := m.Status(cfg.MasterID, nil); status.LastCatchupDate != "2026-12-31" || status.CatchupRunning {
		t.Fatalf("补录状态未正确更新: %+v", status)
	}

	// 4：离线 30 天落后时，仅触发 1 次有界三日票池同步（看板传入 nil 回调以隔离外部网络）。
	staleClient := &stubCatchupMarket{fuyaoConfigured: true, hasFuyao: true, latestDate: "2026-12-31"}
	if got := m.runCatchup(t.Context(), cfg, staleClient, CatchupDeps{
		LatestPoolDate: func(context.Context) string { return "2026-12-01" },
		SyncPools:      func(context.Context) error { poolCalls.Add(1); return nil },
	}, afterClose); got != "2026-12-31" || poolCalls.Load() != 1 {
		t.Fatalf("离线 30 天应仅触发 1 次有界票池补录: got=%q pool=%d", got, poolCalls.Load())
	}
}
