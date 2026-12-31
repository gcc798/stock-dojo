package store

import (
	"context"
	"testing"
	"time"

	"stock-dojo/internal/market"
)

func TestDailyTopicPoolSnapshots(t *testing.T) {
	ctx := context.Background()
	db, err := Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	// date 测试使用的固定交易日
	const date = "2026-06-08"
	for _, table := range []string{"daily_topic_pools", "rolling_pool_items"} {
		var count int
		err := db.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name=?", table).Scan(&count)
		if err != nil || count != 1 {
			t.Fatalf("013 迁移缺表 %s: %v", table, err)
		}
	}
	first := DailyTopicItem{PoolStock: market.PoolStock{Code: "000001", Market: "sz", Name: "样本甲", Price: 12}}
	for range 2 {
		if err := db.UpsertDailyTopicPool(ctx, date, "zt", []DailyTopicItem{first}); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.UpsertDailyTopicPool(ctx, date, "zb", nil); err != nil {
		t.Fatal(err)
	}
	if ok, err := db.HasDailyTopicPool(ctx, date, "zb"); err != nil || !ok {
		t.Fatalf("空名单应登记完整: %v %v", ok, err)
	}
	if ok, err := db.HasDailyTopicPool(ctx, date, "db"); err != nil || ok {
		t.Fatalf("缺失名单应可识别: %v %v", ok, err)
	}
	if err := db.UpsertDailyTopicPool(ctx, date, "zt", []DailyTopicItem{first, first}); err == nil {
		t.Fatal("应拒绝重复股票并回滚")
	}
	rows, err := db.ListDailyTopicPool(ctx, []string{date}, "")
	if err != nil || len(rows) != 1 || rows[0].Code != first.Code || rows[0].Price != first.Price || rows[0].PoolType != "zt" {
		t.Fatalf("重复同步或失败回滚改变了名单: %+v %v", rows, err)
	}
	if err := db.UpsertDailyTopicPool(ctx, date, "zt", nil); err != nil {
		t.Fatal(err)
	}
	if rows, err = db.ListDailyTopicPool(ctx, []string{date}, "zt"); err != nil || len(rows) != 0 {
		t.Fatalf("全量替换后仍含旧标的: %+v %v", rows, err)
	}
}

func TestRollingPoolManualStatusAndReentry(t *testing.T) {
	ctx := context.Background()
	db, err := Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	now := market.ShanghaiNow()
	date := now.Format(time.DateOnly)
	next := now.AddDate(0, 0, 1).Format(time.DateOnly)
	later := now.AddDate(0, 0, 2).Format(time.DateOnly)
	item := RollingPoolItem{Code: "000001", Market: "sz", Name: "样本甲", FirstSeenDate: date, LastPoolDate: date, LastPoolTypes: "zt", HitCount: 1}

	upsert := func() {
		t.Helper()
		if err := db.UpsertRollingPoolItems(ctx, []RollingPoolItem{item}); err != nil {
			t.Fatal(err)
		}
	}
	upsert()
	if err := db.UpdateRollingPoolStatus(ctx, item.Code, PoolEliminated, "题材退潮", "观察承接"); err != nil {
		t.Fatal(err)
	}
	get := func(status string) RollingPoolItem {
		t.Helper()
		rows, err := db.ListRollingPoolItems(ctx, status)
		if err != nil || len(rows) != 1 {
			t.Fatalf("留存状态 %s: %+v %v", status, rows, err)
		}
		return rows[0]
	}
	upsert()
	old := get(PoolEliminated)
	if old.EliminateReason != "题材退潮" || old.UserNote != "观察承接" {
		t.Fatalf("重复同步应保留人工字段: %+v", old)
	}
	item.LastPoolDate, item.LastPoolTypes, item.HitCount = next, "db", 2
	upsert()
	get(PoolEliminated)
	item.LastPoolDate, item.LastPoolTypes, item.HitCount = later, "zb,db", 4
	upsert()
	upsert()
	active := get(PoolActive)
	if active.HitCount != 4 || active.EliminateReason != "" || active.UserNote != old.UserNote ||
		active.AddedNS != old.AddedNS || active.FirstSeenDate != date {
		t.Fatalf("新交易日炸板未正确恢复原留存记录: %+v", active)
	}
}

func TestManualAddFromDailyAndCreateOnlyWatchlist(t *testing.T) {
	ctx := t.Context()
	db, err := Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	// date 测试使用的固定交易日，code 固定测试标的代码
	const date, code = "2026-06-05", "000001"
	snapshot := DailyTopicItem{PoolStock: market.PoolStock{Code: code, Market: "sz", Name: "样本甲"}, Reason: "样本题材"}
	for _, kind := range []string{"zb", "db"} {
		if err := db.UpsertDailyTopicPool(ctx, date, kind, []DailyTopicItem{snapshot}); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.AddRollingFromDaily(ctx, code, date); err != nil {
		t.Fatal(err)
	}
	items, err := db.ListRollingPoolItems(ctx, PoolActive)
	if err != nil || len(items) != 1 || items[0].HitCount != 2 || items[0].LastPoolTypes != "zb,db" {
		t.Fatalf("从历史名单新增留存失败: %+v %v", items, err)
	}
	holding := market.WatchlistItem{Code: code, Market: "sz", Name: "样本甲", Status: WatchlistStatusHolding, CostPrice: 11, EntryNote: "原持仓备注"}
	if _, err := db.UpsertWatchlist(ctx, holding); err != nil {
		t.Fatal(err)
	}
	saved, err := db.AddWatchlistIfAbsent(ctx, market.WatchlistItem{Code: code, Name: "重复提交"})
	if err != nil || saved.Status != holding.Status || saved.CostPrice != holding.CostPrice ||
		saved.EntryNote != holding.EntryNote || saved.Name != holding.Name {
		t.Fatalf("一键加自选覆盖了已有持仓: %+v %v", saved, err)
	}
}
