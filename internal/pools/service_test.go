package pools

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"

	"stock-dojo/internal/market"
	"stock-dojo/internal/store"
)

type mockMarket struct {
	mu      sync.Mutex                    // 保护并行同步期间的调用计数
	fetched map[string]int                // 以交易日和类型索引的请求次数
	list    map[string][]market.PoolStock // 用于模拟供应商的入池名单
	fail    string                        // 指定失败的交易日与票池类型组合
}

func (*mockMarket) FetchIndicesWithDate(context.Context) ([]market.IndexQuote, string, error) {
	return nil, "2026-06-08", nil
}

func (m *mockMarket) FetchTopicPoolByDate(_ context.Context, date, kind string) ([]market.PoolStock, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	key := date + ":" + kind
	m.fetched[key]++
	if m.fail == key {
		return nil, errors.New("行情源不可用")
	}
	return m.list[key], nil
}

func (m *mockMarket) FetchBatchQuotes(_ context.Context, codes []string) (map[string]market.PoolStock, error) {
	out := map[string]market.PoolStock{}
	for _, code := range codes {
		out[code] = market.PoolStock{Code: code, Price: 17, PctChg: -3, Turnover: 7, VolumeRatio: 1.5}
	}
	return out, nil
}

func (*mockMarket) FetchDailyBarsBatchFuyao(_ context.Context, stocks []market.StockInfo, _ market.RegistryStore, _ string, _ bool) map[string][]market.DailyBar {
	out := map[string][]market.DailyBar{}
	for _, stock := range stocks {
		out[stock.Code] = []market.DailyBar{
			{TradeDate: "2026-06-03", Close: 9, PctChg: -2, Turnover: 3},
			{TradeDate: "2026-06-05", Close: 10, PctChg: 1, Turnover: 4},
			{TradeDate: "2026-06-08", Close: 16, PctChg: -2, Turnover: 5},
		}
	}
	return out
}

func (*mockMarket) FetchDailyBarsCached(context.Context, market.StockInfo, market.RegistryStore, string, bool) ([]market.DailyBar, bool, error) {
	return nil, false, nil
}

func TestSyncRecentPoolsDiscontinuedAndRolling(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	const (
		// latest 当前测试窗口的最新有效交易日
		latest = "2026-06-08"
		// yesterday 测试窗口的前一交易日
		yesterday = "2026-06-05"
		// twoAgo 测试窗口的前两个交易日
		twoAgo = "2026-06-03"
		// buffer 用于计算断板差集的前置交易日
		buffer = "2026-06-02"
	)
	stock := func(code string, boards int) market.PoolStock {
		return market.PoolStock{Code: code, Market: "sz", Name: code, ConsecutiveBoards: boards}
	}
	first := stock("000001", 1)
	multi := stock("000002", 3)
	stillUp := stock("000003", 2)
	earlier := stock("000004", 1)
	baseline := stock("000005", 1)
	marketData := &mockMarket{
		fetched: map[string]int{},
		list: map[string][]market.PoolStock{
			latest + ":zt":    {stillUp},
			latest + ":zb":    {{Code: multi.Code, Market: "sz", Name: multi.Name, Price: 15, PctChg: -4, BrokenCount: 2}},
			yesterday + ":zt": {first, multi, stillUp},
			twoAgo + ":zt":    {earlier},
			buffer + ":zt":    {baseline},
		},
	}
	svc := &Service{Store: db, Market: marketData, Watchlist: db}
	if err := svc.SyncRecentPools(ctx); err != nil {
		t.Fatal(err)
	}
	// 在不提供行情依赖时读取完整概览，验证浏览只读已保存的数据。
	readOnly := &Service{Store: db}
	full, err := readOnly.Overview(ctx, false, AllBoards)
	if err != nil || len(full.Rolling) == 0 {
		t.Fatalf("完整概览不能依赖上游行情: rows=%d err=%v", len(full.Rolling), err)
	}

	overview, err := svc.Overview(ctx, true, AllBoards)
	if err != nil || !slices.Equal(overview.Dates, []string{latest, yesterday, twoAgo}) {
		t.Fatalf("周末及无名单交易日应跳过: %+v %v", overview.Dates, err)
	}
	if overview.Counts != (PoolCounts{Active: 5, ZT: 4, ZB: 1, DB: 4}) {
		t.Fatalf("三日合并应按代码去重: %+v", overview.Counts)
	}
	rows, err := svc.Daily(ctx, latest, "db", AllBoards)
	if err != nil || len(rows) != 2 {
		t.Fatalf("断板集合：%+v %v", rows, err)
	}
	for _, item := range rows {
		switch item.Code {
		case first.Code:
			if item.PrevBoards != 1 || item.IsBrokenBoard || item.Price != 17 || item.VolumeRatio != 1.5 {
				t.Fatalf("首板断板与批量行情: %+v", item)
			}
		case multi.Code:
			if item.PrevBoards != 3 || !item.IsBrokenBoard || !slices.Equal(item.PoolTypes, []string{"zb", "db"}) ||
				item.Price != 15 || item.BrokenCount != 2 || item.Rolling == nil || item.Rolling.HitCount != 3 {
				t.Fatalf("连板断板与炸板重叠: %+v", item)
			}
		default:
			t.Fatalf("延续涨停误入断板池: %+v", item)
		}
	}
	rows, err = svc.Daily(ctx, twoAgo, "db", AllBoards)
	if err != nil || len(rows) != 1 || rows[0].Code != baseline.Code || rows[0].Price != 9 || rows[0].VolumeRatio != 0 {
		t.Fatalf("历史断板应使用发生当日行情和前置涨停池: %+v %v", rows, err)
	}
	if err := db.UpdateRollingPoolStatus(ctx, multi.Code, store.PoolEliminated, "破位走弱", "观察备注"); err != nil {
		t.Fatal(err)
	}
	if err := svc.SyncRecentPools(ctx); err != nil {
		t.Fatal(err)
	}
	if marketData.fetched[latest+":zt"] != 2 || marketData.fetched[yesterday+":zt"] != 1 ||
		marketData.fetched[yesterday+":zb"] != 1 || marketData.fetched[buffer+":zb"] != 0 {
		t.Fatalf("历史空池应缓存，前置日只需要涨停池: %+v", marketData.fetched)
	}
	archived, err := db.ListRollingPoolItems(ctx, store.PoolEliminated)
	if err != nil || len(archived) != 1 || archived[0].UserNote != "观察备注" || archived[0].HitCount != 3 {
		t.Fatalf("重复同步重复计数或覆盖人工状态: %+v %v", archived, err)
	}
	// 当日炸板接口故障时，旧三池和留存摘要应维持上一轮完整结果。
	marketData.fail = latest + ":zb"
	marketData.list[latest+":zt"] = []market.PoolStock{first}
	if err := svc.SyncRecentPools(ctx); err == nil {
		t.Fatal("不完整同步应报错")
	}
	rows, err = svc.Daily(ctx, latest, "zt", AllBoards)
	if err != nil || len(rows) != 1 || rows[0].Code != stillUp.Code {
		t.Fatalf("失败同步改写了旧名单: %+v %v", rows, err)
	}
}

func TestRiskWarningsExcludedFromPoolViewsAndAdmission(t *testing.T) {
	ctx := t.Context()
	db, err := store.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	// latest 当前测试窗口的最新有效交易日，previous 前一交易日测试夹具
	const latest, previous = "2026-06-08", "2026-06-05"
	legacyST := market.PoolStock{Code: "000001", Market: "sz", Name: "*ST样本"}
	flagged := market.PoolStock{Code: "000002", Market: "sz", Name: "风险样本", IsST: true}
	normal := market.PoolStock{Code: "000003", Market: "sz", Name: "样本ST组件"}
	marketData := &mockMarket{
		fetched: map[string]int{},
		list: map[string][]market.PoolStock{
			latest + ":zt":   {flagged, normal},
			latest + ":zb":   {legacyST},
			previous + ":zt": {legacyST},
			"2026-06-04:zt":  {normal},
			"2026-06-03:zt":  {normal},
		},
	}
	if err := db.UpsertRollingPoolItems(ctx, []store.RollingPoolItem{
		{Code: legacyST.Code, Market: "sz", Name: "原简称", FirstSeenDate: previous, LastPoolDate: previous, LastPoolTypes: "zt", HitCount: 1},
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.UpdateRollingPoolStatus(ctx, legacyST.Code, store.PoolActive, "", "历史备注"); err != nil {
		t.Fatal(err)
	}
	svc := &Service{Store: db, Market: marketData}
	if err := svc.SyncRecentPools(ctx); err != nil {
		t.Fatal(err)
	}

	overview, err := svc.Overview(ctx, true, AllBoards)
	if err != nil || overview.Counts.Active != 1 || overview.Counts.ZT != 1 || overview.Counts.ZB != 0 {
		t.Fatalf("风险标的混入概览或误过滤普通股票: %+v %v", overview, err)
	}
	for _, kind := range []string{"zt", "zb", "db"} {
		rows, err := svc.Daily(ctx, "all", kind, AllBoards)
		if err != nil || slices.ContainsFunc(rows, func(row DailyView) bool { return row.Code != normal.Code }) {
			t.Fatalf("风险标的混入 %s 明细: %+v %v", kind, rows, err)
		}
	}
	explicit, err := svc.ReadDaily(ctx, latest, "zt", ReadOptions{Board: MainBoards, IncludeST: true})
	if err != nil || !slices.ContainsFunc(explicit, func(item DailyView) bool { return item.Code == flagged.Code }) {
		t.Fatalf("显式只读查询没有返回原始风险警示记录: %+v %v", explicit, err)
	}
	explicitOverview, err := svc.ReadOverview(ctx, true, ReadOptions{Board: MainBoards, IncludeST: true})
	if err != nil || explicitOverview.Counts.ZT <= overview.Counts.ZT {
		t.Fatalf("显式风险查询的统计应与明细一致: %+v %v", explicitOverview, err)
	}
	for _, code := range []string{legacyST.Code, flagged.Code} {
		if err := svc.UpdateStatus(ctx, code, store.PoolActive, "", nil, latest); !errors.Is(err, ErrRiskWarning) {
			t.Fatalf("风险标的 %s 可手动纳入: %v", code, err)
		}
	}
	raw, err := db.ListDailyTopicPool(ctx, []string{latest}, "db")
	if err != nil || len(raw) != 1 || raw[0].Code != legacyST.Code || !raw[0].IsBrokenBoard {
		t.Fatalf("风险过滤改变了断板差集或炸板交集: %+v %v", raw, err)
	}
	saved, err := db.ListRollingPoolItems(ctx, store.PoolActive)
	if err != nil || len(saved) != 2 || !slices.ContainsFunc(saved, func(item store.RollingPoolItem) bool {
		return item.Code == legacyST.Code && item.RiskWarning && item.UserNote == "历史备注"
	}) {
		t.Fatalf("旧记录应保留人工备注并标记风险，新 ST 不应写入留存: %+v %v", saved, err)
	}
}

func TestBoardScopeFiltersPoolRowsAndCounts(t *testing.T) {
	ctx := t.Context()
	db, err := store.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	// date 测试使用的固定交易日
	const date = "2026-06-08"
	boards := map[string]string{
		"600519": "sh_main", "000001": "sz_main", "002594": "sz_main",
		"688981": "star", "689009": "star", "300750": "chinext", "301002": "chinext",
		"920001": "bse", "830799": "bse",
	}
	var entries []store.DailyTopicItem
	var rolling []store.RollingPoolItem
	for code := range boards {
		exchange := market.MarketPrefix(code)
		entries = append(entries, store.DailyTopicItem{
			PoolStock: market.PoolStock{Code: code, Name: "样本" + code, Market: exchange},
		})
		rolling = append(rolling, store.RollingPoolItem{
			Code: code, Name: "样本" + code, Market: exchange, FirstSeenDate: date,
			LastPoolDate: date, LastPoolTypes: "zt", HitCount: 1,
		})
	}
	if err := db.SavePoolSync(ctx, []store.DailyTopicSnapshot{
		{Date: date, Type: "zt", Items: entries},
		{Date: date, Type: "db"},
	}, rolling); err != nil {
		t.Fatal(err)
	}
	svc := &Service{Store: db}
	for _, tc := range []struct {
		scope BoardScope // 该用例的板块范围
		count int        // 该用例的预期标的数
	}{{MainBoards, 3}, {AllBoards, len(boards)}} {
		overview, err := svc.Overview(ctx, true, tc.scope)
		if err != nil || overview.BoardScope != tc.scope || overview.Counts.Active != tc.count || overview.Counts.ZT != tc.count {
			t.Fatalf("%s 概览统计与筛选范围不一致: %+v %v", tc.scope, overview.Counts, err)
		}
		for _, day := range []string{"all", date} {
			daily, err := svc.Daily(ctx, day, "zt", tc.scope)
			if err != nil || len(daily) != tc.count {
				t.Fatalf("%s %s 涨停明细与筛选范围不一致: %+v %v", tc.scope, day, daily, err)
			}
			for _, row := range daily {
				board := boards[row.Code]
				if row.ListingBoard != board || (tc.scope == MainBoards && board != "sh_main" && board != "sz_main") {
					t.Fatalf("%s 标的 %s 板块错误: %+v", tc.scope, row.Code, row)
				}
			}
		}
	}
}
