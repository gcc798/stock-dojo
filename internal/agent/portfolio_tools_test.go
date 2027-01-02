package agent

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"stock-dojo/internal/knowledge"
	"stock-dojo/internal/market"
	"stock-dojo/internal/portfolio"
)

type stubPortfolioStore struct {
	prof   portfolio.AccountProfile  // 测试账户的资金与费率配置
	trades []portfolio.PositionTrade // 用于计算持仓的模拟流水
}

func (s *stubPortfolioStore) GetAccountProfile(context.Context) (portfolio.AccountProfile, error) {
	return s.prof, nil
}
func (s *stubPortfolioStore) SaveAccountProfile(_ context.Context, p portfolio.AccountProfile) (portfolio.AccountProfile, error) {
	s.prof = p
	return p, nil
}
func (s *stubPortfolioStore) ListPositionTrades(_ context.Context, code string) ([]portfolio.PositionTrade, error) {
	if code == "" {
		return s.trades, nil
	}
	var out []portfolio.PositionTrade
	for _, tr := range s.trades {
		if tr.Code == code {
			out = append(out, tr)
		}
	}
	return out, nil
}
func (s *stubPortfolioStore) AddPositionTrade(_ context.Context, tr portfolio.PositionTrade) (portfolio.PositionTrade, error) {
	s.trades = append(s.trades, tr)
	return tr, nil
}
func (s *stubPortfolioStore) UpdatePositionTrade(_ context.Context, tr portfolio.PositionTrade) (portfolio.PositionTrade, error) {
	return tr, nil
}
func (s *stubPortfolioStore) DeletePositionTrade(context.Context, string) error { return nil }

type stubWatchlistStore struct {
	items []market.WatchlistItem // 用于作为自选查询结果的记录
}

func (s *stubWatchlistStore) ListWatchlist(context.Context) ([]market.WatchlistItem, error) {
	return s.items, nil
}
func (s *stubWatchlistStore) UpsertWatchlist(_ context.Context, it market.WatchlistItem) (market.WatchlistItem, error) {
	return it, nil
}
func (s *stubWatchlistStore) DeleteWatchlist(context.Context, string) error { return nil }

type stubRadarStore struct {
	rec knowledge.RadarReportRecord // 用于模拟最新报告的持久化记录
}

func (s *stubRadarStore) SaveRadarReport(context.Context, knowledge.RadarReportRecord) error {
	return nil
}
func (s *stubRadarStore) LatestRadarReport(context.Context, string) (knowledge.RadarReportRecord, error) {
	return s.rec, nil
}
func (s *stubRadarStore) ListRadarReports(context.Context, string, int) ([]knowledge.RadarReportRecord, error) {
	return []knowledge.RadarReportRecord{s.rec}, nil
}

func TestPortfolioAndRadarSnapshotTools(t *testing.T) {
	ctx := t.Context()
	pTool := &PortfolioTool{
		portfolio: &stubPortfolioStore{
			prof: portfolio.AccountProfile{
				TotalCapital:   21801.44,
				CommissionRate: 0.00025,
				MinCommission:  5,
				StampDutyRate:  0.0005,
			},
			trades: []portfolio.PositionTrade{
				{
					ID:        "tr-1",
					Code:      "002439",
					Name:      "启明星辰",
					Side:      "buy",
					Lots:      2,
					Shares:    200,
					Price:     17.5,
					Amount:    3500,
					Fee:       5,
					TradeTime: "2026-12-28 10:44:34",
					TradeDate: "2026-12-28",
					Tag:       "低吸",
				},
			},
		},
		watchlist: &stubWatchlistStore{
			items: []market.WatchlistItem{
				{Code: "002439", Name: "启明星辰", Status: "holding", CostPrice: 17.5},
				{Code: "000795", Name: "英洛华", Status: "watching"},
			},
		},
	}

	state := NewRunState(Request{MasterID: "laiquyouxin", Question: "复盘我的持仓"})
	res, err := pTool.Execute(ctx, json.RawMessage(`{}`), state)
	if err != nil {
		t.Fatalf("get_my_portfolio 执行失败: %v", err)
	}
	for _, want := range []string{"21801.44", "启明星辰(002439)", "英洛华(000795)", "2026-12-28 10:44:34", "低吸"} {
		if !strings.Contains(res.Content, want) {
			t.Fatalf("持仓工具输出缺少关键事实 %q:\n%s", want, res.Content)
		}
	}

	rTool := &RadarSnapshotTool{
		store: &stubRadarStore{
			rec: knowledge.RadarReportRecord{
				MasterID:   "laiquyouxin",
				TradeDate:  "2026-12-30",
				ReportJSON: `{"trade_date":"2026-12-30","captured_at":"2026-12-30 14:00:00","session_state":"盘中实时","breadth":{"limit_up_count":52,"broken_board_count":15,"broken_rate_pct":22.4,"limit_down_count":4,"max_consecutive":4,"total_amount_yi":14500},"market_view":{"cycle_stage":"震荡分化","stance":"聚焦主线前排","suggested_max_pct":40,"action_boundary":"不追高脉冲"}}`,
			},
		},
	}
	rRes, err := rTool.Execute(ctx, json.RawMessage(`{}`), state)
	if err != nil {
		t.Fatalf("get_radar_snapshot 执行失败: %v", err)
	}
	for _, want := range []string{"2026-12-30", "震荡分化", "涨停 52 家", "建议仓位上限 ≤40%"} {
		if !strings.Contains(rRes.Content, want) {
			t.Fatalf("看板快照工具输出缺少关键事实 %q:\n%s", want, rRes.Content)
		}
	}
}

func TestSnapshotStaleGuardrail(t *testing.T) {
	loc := time.FixedZone("Asia/Shanghai", 8*3600)
	// 1：周六看周五快照不应误报过期。
	if warn := snapshotStaleWarning("2027-01-01", time.Date(2027, 1, 2, 11, 0, 0, 0, loc)); warn != "" {
		t.Fatalf("周末查看最近交易日快照不应报警: %q", warn)
	}
	// 2：工作日盘中查看昨日快照应提示过期。
	if warn := snapshotStaleWarning("2027-01-04", time.Date(2027, 1, 5, 10, 0, 0, 0, loc)); !strings.Contains(warn, "get_stock_quote") {
		t.Fatalf("工作日盘中旧快照应给出时效提示: %q", warn)
	}
	// 3：离线超过 3 个自然日的旧快照应提示过期。
	rTool := &RadarSnapshotTool{
		store: &stubRadarStore{
			rec: knowledge.RadarReportRecord{
				MasterID:   "laiquyouxin",
				TradeDate:  "2026-12-20",
				ReportJSON: `{"trade_date":"2026-12-20","captured_at":"2026-12-20 15:00:00","session_state":"盘后收盘"}`,
			},
		},
		now: func() time.Time { return time.Date(2027, 1, 2, 11, 0, 0, 0, loc) },
	}
	res, err := rTool.Execute(t.Context(), json.RawMessage(`{}`), NewRunState(Request{MasterID: "laiquyouxin"}))
	if err != nil || !strings.Contains(res.Content, "时效提示") {
		t.Fatalf("陈旧看板快照应包含时效提示: err=%v content=%s", err, res.Content)
	}
	// 4：三日票池结果在数据滞后时应包含 latest_trade_date 与 stale_warning。
	poolRes, err := poolResult([]string{"sample"}, 1, "2026-12-20", time.Date(2027, 1, 2, 11, 0, 0, 0, loc))
	if err != nil || !strings.Contains(poolRes.Content, `"latest_trade_date":"2026-12-20"`) || !strings.Contains(poolRes.Content, `"stale_warning"`) {
		t.Fatalf("陈旧三日票池结果应包含时效元字段: err=%v content=%s", err, poolRes.Content)
	}
	// 5：周六读取到错误标注为周六交易日的旧看板快照时，应自动校准并注入时间校准提示。
	weekendTool := &RadarSnapshotTool{
		store: &stubRadarStore{
			rec: knowledge.RadarReportRecord{
				MasterID:   "laiquyouxin",
				TradeDate:  "2027-01-02",
				ReportJSON: `{"trade_date":"2027-01-02","captured_at":"2027-01-02 11:03:00","session_state":"盘后收盘"}`,
			},
		},
		now: func() time.Time { return time.Date(2027, 1, 2, 13, 18, 0, 0, loc) },
	}
	weekendRes, err := weekendTool.Execute(t.Context(), json.RawMessage(`{}`), NewRunState(Request{MasterID: "laiquyouxin"}))
	if err != nil || !strings.Contains(weekendRes.Content, "时间校准提示") || !strings.Contains(weekendRes.Content, "非交易日休市") {
		t.Fatalf("周六错标交易日的旧快照未触发校准提示: err=%v content=%s", err, weekendRes.Content)
	}
	// 6：Agent 系统提示词应注入权威市场时钟与非交易日约束。
	clock := market.ResolveMarketClock(time.Date(2027, 1, 2, 13, 18, 0, 0, loc), []string{"2026-12-31", "2027-01-04"})
	prompt := buildAgentSystemPrompt(knowledge.DefaultMind(), clock, nil, nil, nil)
	if !strings.Contains(prompt, "2027-01-02 13:18（周六）") || !strings.Contains(prompt, "2026-12-31") || !strings.Contains(prompt, "非交易日休市") {
		t.Fatalf("系统提示词缺少权威时间与交易日历锚点: %s", prompt)
	}
}
