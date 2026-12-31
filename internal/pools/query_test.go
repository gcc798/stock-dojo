package pools

import (
	"fmt"
	"net/http"
	"net/url"
	"path/filepath"
	"testing"
	"time"

	"stock-dojo/internal/market"
	"stock-dojo/internal/store"
)

func TestPoolQueriesUseOnlyPublishedData(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "pools.sqlite")
	db, err := store.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	// date 测试使用的固定交易日
	const date = "2026-06-08"
	// earlier 用于验证早于当前票池的交易日
	const earlier = "2026-06-05"
	first := market.PoolStock{Code: "600000", Name: "主板样本", Price: 10, QuoteSource: "fuyao"}
	second := market.PoolStock{Code: "000001", Name: "旧价样本", Price: 9, QuoteSource: "fuyao"}
	first.SourceAt, err = time.ParseInLocation(time.DateOnly, date, market.ShanghaiNow().Location())
	if err != nil {
		t.Fatal(err)
	}
	second.SourceAt = first.SourceAt.AddDate(0, 0, -3)
	if err := db.SaveQuotes(ctx, map[string]market.PoolStock{first.Code: first, second.Code: second}); err != nil {
		t.Fatal(err)
	}
	if err := db.SaveDailyBars(ctx, first.Code, []market.DailyBar{
		{TradeDate: "2026-06-02", Close: 9}, {TradeDate: "2026-06-03", Close: 9},
		{TradeDate: "2026-06-04", Close: 9}, {TradeDate: earlier, Close: 9}, {TradeDate: date, Close: 9},
	}); err != nil {
		t.Fatal(err)
	}
	var daily []store.DailyTopicItem
	var rolling []store.RollingPoolItem
	for _, quote := range []market.PoolStock{first, second} {
		daily = append(daily, store.DailyTopicItem{PoolStock: quote})
		rolling = append(rolling, store.RollingPoolItem{
			Code: quote.Code, Name: quote.Name, FirstSeenDate: earlier, LastPoolDate: date, LastPoolTypes: "zt",
		})
	}
	if err := db.SavePoolSync(ctx, []store.DailyTopicSnapshot{
		{Date: date, Type: "zt", Items: daily},
		{Date: date, Type: "db", TradingDates: []string{earlier, date}},
	}, rolling); err != nil {
		t.Fatal(err)
	}
	if _, err := db.UpsertWatchlist(ctx, market.WatchlistItem{Code: first.Code, Name: first.Name, Market: "sh", Status: "watching"}); err != nil {
		t.Fatal(err)
	}

	uri := url.URL{Scheme: "file", Path: path, RawQuery: "mode=ro"}
	readDB, err := store.Open(ctx, uri.String())
	if err != nil {
		t.Fatal(err)
	}
	defer readDB.Close()
	mc := market.NewClient()
	mc.SetFuyaoAPIKey("test")
	restore := mc.SetHTTPClientForTest(&http.Client{Transport: poolTestTransport(func(req *http.Request) (*http.Response, error) {
		t.Errorf("只读查询不应请求行情源: %s", req.URL.Host)
		return nil, fmt.Errorf("查询触发行情外呼")
	})})
	defer restore()
	svc := &Service{Store: readDB, Watchlist: readDB, Market: mc}
	overview, err := svc.Overview(ctx, false, MainBoards)
	if err != nil || len(overview.Rolling) != 2 || overview.Counts.Active != 2 || overview.Counts.ZT != 2 {
		t.Fatalf("完整概览应可在只读数据库中运行: %+v %v", overview, err)
	}
	for _, row := range overview.Rolling {
		if row.RetentionDays != 2 {
			t.Fatalf("留存天数应按交易日历计数: %+v", row)
		}
		if row.Code == first.Code {
			if !row.IsWatchlist || row.Quote == nil || row.Quote.Price != first.Price || row.Shape.MA5Pct == nil || *row.Shape.MA5Pct <= 0 {
				t.Fatalf("概览未使用本地已发布报价、日K与自选状态: %+v", row)
			}
		} else if row.Quote != nil {
			t.Fatalf("概览混入前一交易日的报价: %+v", row)
		}
	}
	rows, err := svc.Daily(ctx, "all", "zt", MainBoards)
	if err != nil || len(rows) != 2 {
		t.Fatalf("明细应可在只读数据库中运行: %+v %v", rows, err)
	}
	for _, row := range rows {
		if row.RetentionDays != 2 || len(row.Trajectory) != 1 || row.Trajectory[0] != (PoolHit{Date: date, Type: "zt"}) {
			t.Fatalf("明细缺少已发布轨迹或交易日计数: %+v", row)
		}
	}
}
