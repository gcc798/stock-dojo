package store

import (
	"path/filepath"
	"testing"

	"stock-dojo/internal/portfolio"
)

func TestPortfolioAccountAndPositionTradesSync(t *testing.T) {
	ctx := t.Context()
	st, err := Open(ctx, filepath.Join(t.TempDir(), "test.sqlite3"))
	if err != nil {
		t.Fatalf("打开测试库失败: %v", err)
	}
	defer st.Close()

	prof, err := st.SaveAccountProfile(ctx, portfolio.AccountProfile{TotalCapital: 250000})
	if err != nil || prof.TotalCapital != 250000 {
		t.Fatalf("保存账户总资金失败: prof=%+v err=%v", prof, err)
	}
	gotProf, err := st.GetAccountProfile(ctx)
	if err != nil || gotProf.TotalCapital != 250000 {
		t.Fatalf("读取账户总资金失败: prof=%+v err=%v", gotProf, err)
	}

	tr1, err := st.AddPositionTrade(ctx, portfolio.PositionTrade{
		Code:      "300059",
		Name:      "东方财富",
		Side:      "buy",
		Lots:      10,
		Price:     20.00,
		TradeTime: "2026-12-28 09:40:00",
		Tag:       "低吸",
	})
	if err != nil {
		t.Fatalf("写入买入流水失败: %v", err)
	}
	if tr1.Shares != 1000 || tr1.Amount != 20000 || tr1.Fee != 5.0 {
		t.Fatalf("流水的股数、金额或自动估算税费错误: %+v", tr1)
	}

	// 支持编辑单笔流水时间与成交价并自动重算费用。
	updated, err := st.UpdatePositionTrade(ctx, portfolio.PositionTrade{
		ID:        tr1.ID,
		Side:      "buy",
		Lots:      10,
		Price:     20.00,
		TradeTime: "2026-12-27 14:30:00",
		Tag:       "低吸",
	})
	if err != nil || updated.TradeDate != "2026-12-27" {
		t.Fatalf("修改流水时间失败: updated=%+v err=%v", updated, err)
	}

	// 自动加入自选并标记为持仓，成本同步为 20.00。
	watch, err := st.ListWatchlist(ctx)
	if err != nil || len(watch) != 1 || watch[0].Status != WatchlistStatusHolding || watch[0].CostPrice != 20.00 {
		t.Fatalf("买入后未自动同步自选持仓状态: %+v err=%v", watch, err)
	}

	// 全部卖出后自动切回观察中且成本清零。
	tr2, err := st.AddPositionTrade(ctx, portfolio.PositionTrade{
		Code:      "300059",
		Name:      "东方财富",
		Side:      "sell",
		Lots:      10,
		Price:     22.00,
		TradeTime: "2026-12-29 10:02:15",
		Tag:       "止盈",
	})
	if err != nil {
		t.Fatalf("写入卖出流水失败: %v", err)
	}
	watch, err = st.ListWatchlist(ctx)
	if err != nil || len(watch) != 1 || watch[0].Status != WatchlistStatusWatching || watch[0].CostPrice != 0 {
		t.Fatalf("清仓后未切回观察态: %+v err=%v", watch, err)
	}

	// 删除卖出流水后应自动恢复为持仓。
	if err := st.DeletePositionTrade(ctx, tr2.ID); err != nil {
		t.Fatalf("删除流水失败: %v", err)
	}
	watch, err = st.ListWatchlist(ctx)
	if err != nil || watch[0].Status != WatchlistStatusHolding || watch[0].CostPrice != 20.00 {
		t.Fatalf("撤销卖出流水后未恢复持仓状态: %+v err=%v", watch, err)
	}
}
