package market

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestComputePositionSummaryTPlus1AndDilutedCost(t *testing.T) {
	prof := AccountProfile{
		TotalCapital:   100000,
		CommissionRate: DefaultCommissionRate,
		MinCommission:  DefaultMinCommission,
		StampDutyRate:  DefaultStampDutyRate,
	}

	// 验证闽东电力真实费用口径：买入 5040 元收最低 5 元佣金；卖出 2236 元收 5 元佣金 + 1.12 元印花税 = 6.12 元。
	if got := EstimateTradeFee("buy", 5040, prof); got != 5.00 {
		t.Fatalf("买入费用预期 5.00，实际 %.2f", got)
	}
	if got := EstimateTradeFee("sell", 2236, prof); got != 6.12 {
		t.Fatalf("卖出费用预期 6.12，实际 %.2f", got)
	}

	trades := []PositionTrade{
		{
			ID:        "t1",
			Code:      "300059",
			Name:      "东方财富",
			Side:      "buy",
			Lots:      20,
			Shares:    2000,
			Price:     10.00,
			Amount:    20000,
			Fee:       5.00,
			TradeTime: "2026-12-28 09:45:00",
			TradeDate: "2026-12-28",
		},
		{
			ID:        "t2",
			Code:      "300059",
			Name:      "东方财富",
			Side:      "sell",
			Lots:      10,
			Shares:    1000,
			Price:     12.00,
			Amount:    12000,
			Fee:       11.00, // 5元佣金 + 6元印花税
			TradeTime: "2026-12-29 09:38:12",
			TradeDate: "2026-12-29",
		},
		{
			ID:        "t3",
			Code:      "300059",
			Name:      "东方财富",
			Side:      "buy",
			Lots:      10,
			Shares:    1000,
			Price:     11.00,
			Amount:    11000,
			Fee:       5.00,
			TradeTime: "2026-12-29 10:05:30",
			TradeDate: "2026-12-29",
		},
	}

	// 昨收 11.00，现价 11.50：昨日底仓 2000 股，今卖 1000@12(赚1000-11费)，今买 1000@11(赚500-5费)，留存 1000 底仓(赚500) -> 今日盈亏 = 1984 元。
	sum := ComputePositionSummary("300059", trades, "2026-12-29", 11.50, 11.00, prof)
	if sum == nil {
		t.Fatal("预期返回有效持仓汇总，结果为空")
	}
	if sum.TotalLots != 20 || sum.AvailableLots != 10 || sum.LockedLots != 10 {
		t.Fatalf("T+1 仓位核算错误: total=%d avail=%d locked=%d", sum.TotalLots, sum.AvailableLots, sum.LockedLots)
	}
	if sum.AvgCost != 10.5 {
		t.Fatalf("持仓均价预期 10.5，实际 %.3f", sum.AvgCost)
	}
	if sum.TotalFees != 21.0 {
		t.Fatalf("累计税费预期 21.0，实际 %.2f", sum.TotalFees)
	}
	// 净投入 = 20000 + 11000 - 12000 + 21 = 19021 -> 摊薄成本 = 9.511，市值 23000 -> 券商持仓盈亏 = 3979。
	if sum.TotalPnL != 3979.0 {
		t.Fatalf("券商同口径摊薄持仓盈亏预期 3979.0，实际 %.2f", sum.TotalPnL)
	}
	if sum.TodayPnL != 1984.0 {
		t.Fatalf("今日盈亏预期 1984.0，实际 %.2f", sum.TodayPnL)
	}
	if sum.PositionPct != 23 {
		t.Fatalf("单票仓位占比预期 23%%，实际 %.2f%%", sum.PositionPct)
	}
	if len(sum.TodayTrades) != 2 {
		t.Fatalf("当日交易流水预期 2 笔，实际 %d 笔", len(sum.TodayTrades))
	}
}

func TestFuyaoAnomaliesLadderAndMonitor(t *testing.T) {
	client := NewClient()
	client.SetFuyaoAPIKey("test-key")
	restore := client.SetHTTPClientForTest(&http.Client{
		Transport: roundTripFuncPortfolio(func(req *http.Request) (*http.Response, error) {
			var body string
			switch {
			case strings.Contains(req.URL.Path, "/anomaly-analysis-stock"):
				body = `{"code":0,"message":"success","data":{"item":[{"thscode":"300059.SZ","tag_name":"大涨","analysis_content":"互联网金融+券商板块共振走强","keyword_list":["券商","金融科技"]}]}}`
			case strings.Contains(req.URL.Path, "/limit-up-ladder"):
				body = `{"code":0,"message":"success","data":{"item":[{"date":"20261229","boards":{"two_board":[{"thscode":"000001.SZ","ticker":"000001","name":"平安银行","board_num":2}],"three_board":[],"four_board":[{"thscode":"600519.SH","ticker":"600519","name":"贵州茅台","board_num":4}],"five_board":[],"six_board":[],"seven_over":[]}}]}}`
			case strings.Contains(req.URL.Path, "/abnormal-monitor-list"):
				body = `{"code":0,"message":"success","data":{"item":[{"thscode":"600825.SH","name":"新华传媒","start_date_ms":1791734400000,"end_date_ms":null,"monitor_type":1,"monitor_label":"严重异动"}],"pagination":{"page":1,"size":30,"total":1,"has_next":false}}}`
			default:
				return &http.Response{StatusCode: http.StatusNotFound, Body: io.NopCloser(strings.NewReader(""))}, nil
			}
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(strings.NewReader(body)),
			}, nil
		}),
	})
	defer restore()

	anoms, err := client.FetchFuyaoAnomalies(context.Background(), []string{"300059"})
	if err != nil || anoms["300059"].Content == "" {
		t.Fatalf("扶摇异动原因解析失败: err=%v map=%+v", err, anoms)
	}
	ladder, err := client.FetchFuyaoLimitUpLadder(context.Background())
	if err != nil || ladder == nil || ladder.MaxBoard != 4 || len(ladder.Tiers) != 2 {
		t.Fatalf("扶摇连板天梯解析失败: err=%v ladder=%+v", err, ladder)
	}
	monitors, err := client.FetchFuyaoAbnormalMonitors(context.Background())
	if err != nil || monitors["600825"].Label != "严重异动" {
		t.Fatalf("扶摇监管监控解析失败: err=%v monitors=%+v", err, monitors)
	}
}

type roundTripFuncPortfolio func(*http.Request) (*http.Response, error)

func (fn roundTripFuncPortfolio) RoundTrip(req *http.Request) (*http.Response, error) {
	return fn(req)
}
