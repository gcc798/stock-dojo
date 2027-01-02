package portfolio

import (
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
