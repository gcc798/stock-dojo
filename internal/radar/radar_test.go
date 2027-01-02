package radar

import (
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"stock-dojo/internal/knowledge"
	"stock-dojo/internal/market"
	"stock-dojo/internal/retrieval"
	"stock-dojo/internal/store"
	"stock-dojo/internal/tsstore"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func okJSON(body string) *http.Response {
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     make(http.Header),
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

func TestTradingDayProgressAndDynamicProfileSwitching(t *testing.T) {
	tz := time.FixedZone("Asia/Shanghai", 8*3600)
	// 上午 10:30 已交易 60 分钟，应占全天 240 分钟的 0.25。
	t1030 := time.Date(2026, 12, 29, 10, 30, 0, 0, tz)
	if p := TradingDayProgress(t1030); p != 0.25 {
		t.Fatalf("10:30 交易进度期望 0.25，实际 %.4f", p)
	}
	if est := EstimateDailyAmountYi(5.0, 0.25); est != 20.0 {
		t.Fatalf("折算全天预估成交额期望 20.0，实际 %.2f", est)
	}

	// 验证两套完全不同的大师配置（短线情绪派 vs 价值低波派）对同一组股票给出不同排序结果。
	fctx := FactorContext{
		SectorRankScore:   map[string]float64{"机器人": 96, "银行": 30},
		SectorPctChg:      map[string]float64{"机器人": 4.2, "银行": 0.4},
		SectorLimitUpCnt:  map[string]int{"机器人": 6, "银行": 0},
		IndexAvgPctChg:    0.5,
		TradingProgress:   1.0,
		MaxSectorLimitUps: 6,
	}
	hotLeader := market.PoolStock{
		Code: "002896", Name: "中大力德", Price: 42.0, PctChg: 10.0, Turnover: 14.0, AmountYi: 12.0,
		MarketCapYi: 65, PE: 95, MainFlowWan: 18000, SectorName: "机器人", IsLimitUp: true, ConsecutiveBoards: 3, SealAmountYi: 1.8,
	}
	valueBank := market.PoolStock{
		Code: "600036", Name: "招商银行", Price: 38.0, PctChg: 1.2, Turnover: 1.8, AmountYi: 35.0,
		MarketCapYi: 8500, PE: 6.5, MainFlowWan: 12000, SectorName: "银行",
	}

	shortTrack := TrackConfig{
		ID: "leader", IdealTurnoverMin: 5, IdealTurnoverMax: 25, IdealPctMin: 4, IdealPctMax: 20,
		Weights: map[string]float64{"sector_limit_up_density": 0.4, "board_height_and_seal": 0.4, "relative_strength_vs_sector": 0.2},
	}
	valueTrack := TrackConfig{
		ID: "value", IdealTurnoverMin: 0.5, IdealTurnoverMax: 5, IdealPctMin: -2, IdealPctMax: 5,
		Weights: map[string]float64{"valuation_score": 0.6, "turnover_health": 0.4},
	}

	fsHot := ComputeAtomicFactors(hotLeader, nil, nil, fctx)
	fsVal := ComputeAtomicFactors(valueBank, nil, nil, fctx)

	hotShortScore, _ := ScoreForTrack(fsHot, hotLeader, shortTrack)
	valShortScore, _ := ScoreForTrack(fsVal, valueBank, shortTrack)
	if hotShortScore <= valShortScore {
		t.Fatalf("短线赛道应偏好主线连板龙头，实际 hot=%.1f val=%.1f", hotShortScore, valShortScore)
	}

	hotValScore, _ := ScoreForTrack(fsHot, hotLeader, valueTrack)
	valValScore, _ := ScoreForTrack(fsVal, valueBank, valueTrack)
	if valValScore <= hotValScore {
		t.Fatalf("价值赛道应偏好低估稳健大盘股，实际 val=%.1f hot=%.1f", valValScore, hotValScore)
	}
}

func TestRadarRefreshTwoStageAndWatchlistWithDuckDB(t *testing.T) {
	tmpDir := t.TempDir()
	masterDir := filepath.Join(tmpDir, "laiquyouxin")
	if err := os.MkdirAll(masterDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(masterDir, "radar.json"), []byte(`{
		"version": "1.0",
		"style_summary": "测试短线配置",
		"sources": ["zt_pool", "hot_sectors", "amount_top"],
		"hard_filters": {"exclude_st": true, "min_est_daily_amount_yi": 1.0, "min_turnover_pct": 1.0},
		"tracks": [
			{"id": "leader", "name": "主线前排", "quota": 5, "ideal_turnover_min": 4, "ideal_turnover_max": 25, "weights": {"sector_limit_up_density": 0.5, "intraday_vwap_strength": 0.5}}
		]
	}`), 0o644); err != nil {
		t.Fatal(err)
	}

	db, err := store.Open(t.Context(), ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	// 写入一只已持仓自选股，验证其强制进入自选跟踪区并计算盈亏。
	if _, err := db.UpsertWatchlist(t.Context(), market.WatchlistItem{
		Code:      "300059",
		Market:    "sz",
		Name:      "东方财富",
		Status:    "holding",
		CostPrice: 20.0,
		EntryNote: "券商中军观察",
	}); err != nil {
		t.Fatal(err)
	}

	ts, err := tsstore.Open(t.Context(), ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer ts.Close()

	mc := market.NewClient()
	mc.SetFuyaoAPIKey("test-fuyao-key")
	var scanCalls atomic.Int32
	restore := mc.SetHTTPClientForTest(&http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			u := req.URL.String()
			switch {
			case strings.Contains(u, "/api/a-share-index/prices/snapshot"):
				return okJSON(`{"code":0,"data":{"item":[{"thscode":"000001.SH","ticker":"000001","name":"上证指数","last_price":3400,"prev_price":3380,"change_rate":0.59,"amount":520000000000,"time":"2026-12-29 14:00:00"}]}}`), nil
			case strings.Contains(u, "/api/a-share/special-data/limit-up-statistics"):
				return okJSON(`{"code":0,"data":{"trade_date":"2026-12-29","limit_up_stock_count":48,"open_stock_count":8,"seal_rate":0.85,"exact_boards":[{"board_num":3,"stock_count":2}]}}`), nil
			case strings.Contains(u, "/api/a-share/special-data/limit-up-pool"):
				scanCalls.Add(1)
				return okJSON(`{"code":0,"data":{"pagination":{"total":1},"item":[{"ticker":"002896","name":"中大力德","last_price":42.0,"price_change_ratio_pct":10.0,"continue_day_cnt":3,"limit_up_time":"2026-12-29 09:35:12","limit_up_reason":"机器人"}]}}`), nil
			case strings.Contains(u, "/api/a-share/special-data/limit-break-pool"), strings.Contains(u, "/api/a-share/special-data/limit-down-pool"):
				return okJSON(`{"code":0,"data":{"pagination":{"total":0},"item":[]}}`), nil
			case strings.Contains(u, "/api/a-share/prices/snapshot"):
				return okJSON(`{"code":0,"data":{"timestamp":1766988000,"item":[{"ticker":"300059","name":"东方财富","last_price":22.0,"prev_price":21.32,"open_price":21.4,"high_price":22.4,"low_price":21.2,"price_change_ratio_pct":3.2,"turnover":4200000000},{"ticker":"002896","name":"中大力德","last_price":42.0,"prev_price":38.18,"open_price":39.8,"high_price":42.0,"low_price":39.5,"price_change_ratio_pct":10.0,"turnover":950000000}]}}`), nil
			case strings.Contains(u, "/api/a-share/prices/historical-batch"):
				return okJSON(`{"code":0,"data":{"item":[{"ticker":"300059","bar":[{"time":"2026-12-22 15:00:00","open":19.0,"close":19.5,"high":19.6,"low":18.9,"volume":100000,"amount":2000000000},{"time":"2026-12-23 15:00:00","open":19.5,"close":20.0,"high":20.2,"low":19.4,"volume":110000,"amount":2200000000},{"time":"2026-12-24 15:00:00","open":20.0,"close":20.5,"high":20.6,"low":19.9,"volume":120000,"amount":2400000000},{"time":"2026-12-25 15:00:00","open":20.5,"close":21.0,"high":21.2,"low":20.4,"volume":130000,"amount":2600000000},{"time":"2026-12-26 15:00:00","open":21.0,"close":21.32,"high":21.5,"low":20.9,"volume":140000,"amount":2800000000}]},{"ticker":"002896","bar":[{"time":"2026-12-26 15:00:00","open":36.0,"close":38.18,"high":38.5,"low":35.8,"volume":90000,"amount":800000000}]}]}}`), nil
			case strings.Contains(u, "qt.gtimg.cn/q="):
				return okJSON(`v_sz300059="51~东方财富~300059~22.0~21.32~21.4~0~0~0~0~0~0~0~0~0~0~0~0~0~0~0~0~0~0~0~0~0~0~0~0~20261229140000~0~3.2~22.4~21.2~0~0~420000~4.5~32.0~0~0~0~0~300.0~0~0~0~0~1.4";v_sz002896="51~中大力德~002896~42.0~38.18~39.8~0~0~0~0~0~0~0~0~0~0~0~0~0~0~0~0~0~0~0~0~0~0~0~0~20261229140000~0~10.0~42.0~39.5~0~0~95000~12.5~65.0~0~0~0~0~60.0~0~0~0~0~2.1";`), nil
			case strings.Contains(u, "web.ifzq.gtimg.cn/appstock/app/minute/query"):
				if strings.Contains(u, "002896") {
					return okJSON(`{"code":0,"data":{"sz002896":{"data":{"date":"20261229","data":["0930 39.80 1000 3980000.00","0931 42.00 2500 10280000.00"]},"qt":{"sz002896":["51","中大力德","002896","42.00","38.18"]}}}}`), nil
				}
				return okJSON(`{"code":0,"data":{"sz300059":{"data":{"date":"20261229","data":["0930 21.50 1000 2145000.00","0931 22.00 2500 5345000.00"]},"qt":{"sz300059":["51","东方财富","300059","22.00","21.32"]}}}}`), nil
			default:
				return okJSON(`{"code":0,"data":{"item":[]}}`), nil
			}
		}),
	})
	defer restore()

	svc := &Service{
		Masters:      knowledge.NewMasterRegistry(knowledge.DefaultMaster()),
		MarketClient: mc,
		Registry:     db,
		Watchlist:    db,
		RadarStore:   db,
		TSStore:      ts,
		Inference:    retrieval.Inference{Provider: "deepseek"},
		Profiles:     NewProfileLoader(tmpDir),
		now: func() time.Time {
			return time.Date(2026, time.December, 29, 14, 0, 0, 0, market.ShanghaiNow().Location())
		},
	}

	var events []string
	report, err := svc.Refresh(t.Context(), RefreshRequest{
		RequestID: "r-radar-test",
		MasterID:  "laiquyouxin",
		Mode:      "fast",
	}, func(ev StreamEvent) {
		events = append(events, ev.Kind)
		if ev.Kind == "objective" {
			snapshots, err := ts.QueryRecentSnapshots(t.Context(), ev.Report.MasterID, 5)
			if err != nil || len(snapshots) != 1 || snapshots[0].RunID != ev.Report.RunID {
				t.Fatalf("客观事件应在 DuckDB 轨迹写入后发出: snapshots=%+v err=%v", snapshots, err)
			}
			if _, err := db.LatestRadarReport(t.Context(), ev.Report.MasterID); !errors.Is(err, knowledge.ErrMissing) {
				t.Fatalf("客观事件发出时 SQLite 报告应尚未发布: %v", err)
			}
		}
		if ev.Kind == "done" {
			saved, err := svc.LatestReport(t.Context(), ev.Report.MasterID)
			if err != nil || saved.RunID != ev.Report.RunID {
				t.Fatalf("完成事件应在 SQLite 报告发布后发出: report=%+v err=%v", saved, err)
			}
		}
	})
	if err != nil {
		t.Fatalf("看板刷新失败: %v", err)
	}
	if len(report.Watchlist) != 1 || report.Watchlist[0].Code != "300059" || report.Watchlist[0].ProfitPct != 10.0 {
		t.Fatalf("自选跟踪区或持仓盈亏计算异常: %+v", report.Watchlist)
	}
	if len(report.Candidates) != 1 || report.Candidates[0].Code != "002896" {
		t.Fatalf("候选初筛结果异常: %+v", report.Candidates)
	}
	if report.Timing.IntradayPoints == 0 {
		t.Fatalf("分时分钟点未写入 DuckDB: %+v", report.Timing)
	}
	if report.Watchlist[0].Intraday == nil || report.Watchlist[0].Intraday.TradeDate != "2026-12-29" {
		t.Fatalf("盘中快照缺少行情源交易日: %+v", report.Watchlist[0].Intraday)
	}
	if !slices.Equal(events, []string{"status", "status", "objective", "done"}) {
		t.Fatalf("SSE 阶段事件流异常: %v", events)
	}

	savedRec, err := db.LatestRadarReport(t.Context(), "laiquyouxin")
	if err != nil || savedRec.ID != report.RunID {
		t.Fatalf("SQLite 看板历史未持久化: rec=%+v err=%v", savedRec, err)
	}
	snaps, err := ts.QueryRecentSnapshots(t.Context(), "laiquyouxin", 5)
	if err != nil || len(snaps) != 1 {
		t.Fatalf("DuckDB 刷新轨迹未写入: snaps=%+v err=%v", snaps, err)
	}

	callsBeforeReview := scanCalls.Load()
	if callsBeforeReview == 0 {
		t.Fatal("未执行模拟行情采集")
	}
	if err := svc.Review(t.Context(), report, func(StreamEvent) {}); err != nil {
		t.Fatal(err)
	}
	if scanCalls.Load() != callsBeforeReview {
		t.Fatal("重评重复采集了市场行情")
	}
	reviewed, err := svc.LatestReport(t.Context(), report.MasterID)
	if err != nil || reviewed.Mode != "ai" || reviewed.RunID != savedRec.ID ||
		reviewed.TradeDate != savedRec.TradeDate || reviewed.CapturedAt != savedRec.CapturedAt {
		t.Fatalf("重评应在同一采集版本上发布: report=%+v err=%v", reviewed, err)
	}
	snaps, err = ts.QueryRecentSnapshots(t.Context(), report.MasterID, 5)
	if err != nil || len(snaps) != 1 || snaps[0].RunID != savedRec.ID || snaps[0].Mode != "fast" {
		t.Fatalf("重评应保留原客观采集轨迹: snaps=%+v err=%v", snaps, err)
	}
	// 模拟竞价期恢复含完整分时的旧快照，极速刷新必须清除曲线与开盘涨幅。
	svc.now = func() time.Time {
		return time.Date(2026, time.December, 29, 9, 16, 0, 0, market.ShanghaiNow().Location())
	}
	preopen, err := svc.Tick(t.Context(), RefreshRequest{MasterID: report.MasterID})
	if err != nil {
		t.Fatal(err)
	}
	if !preopen.IntradayPending || len(preopen.Watchlist) == 0 {
		t.Fatalf("竞价状态未标记: %+v", preopen)
	}
	for _, card := range append(preopen.Watchlist, preopen.Candidates...) {
		if card.Intraday != nil || len(card.Sparkline) != 0 || card.OpenPct != 0 || card.OpenPrice != 0 {
			t.Fatalf("竞价时报价混入开盘或分时数据: %+v", card)
		}
	}
}
