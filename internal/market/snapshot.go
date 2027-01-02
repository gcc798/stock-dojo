package market

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"time"
)

const (
	intradaySnapshotTTL = 45 * time.Second // 盘中或午休阶段的个股快照内存缓存时长
	closedSnapshotTTL   = 8 * time.Minute  // 盘后收盘阶段的个股快照内存缓存时长
	maxStoredConcepts   = 6                // 回写本地码表时最多保留的核心概念数量
)

type cachedSnapshot struct {
	snap      *StockSnapshot // 已缓存的个股盘面快照
	expiresAt time.Time      // 缓存过期时间
}

// FetchSnapshot 并发拉取个股实时行情、分时、近 20 日 K 线、大盘指数、情绪池、所属板块、龙虎榜与新闻催化。
func (c *Client) FetchSnapshot(ctx context.Context, stock StockInfo, store RegistryStore) (*StockSnapshot, error) {
	now := ShanghaiNow()
	clock := c.MarketClock(ctx, now)
	state := clock.MarketPhase
	cacheTTL := intradaySnapshotTTL
	if clock.IsClosedPhase() {
		cacheTTL = closedSnapshotTTL
	}
	cacheKey := stock.Code + ":" + state
	c.mu.Lock()
	if cached, ok := c.snapCache[cacheKey]; ok && now.Before(cached.expiresAt) {
		snap := *cached.snap
		c.mu.Unlock()
		slog.Debug("命中行情内存缓存", "code", stock.Code, "session", state)
		return &snap, nil
	}
	c.mu.Unlock()

	if stock.Market == "" {
		stock.Market = MarketPrefix(stock.Code)
	}
	todayStr := clock.LatestTradingDay
	if todayStr == "" {
		todayStr = now.Format("2006-01-02")
	}

	var (
		wg       sync.WaitGroup
		mu       sync.Mutex
		quote    LiveQuote
		industry string
		quoteErr error
		indices  []IndexQuote
		intraday *IntradaySummary
		bars     []DailyBar
		sectors  []SectorQuote
		lhb      []DragonTigerItem
		news     []NewsItem
		missing  []string
	)
	recordMissing := func(label string) {
		mu.Lock()
		missing = append(missing, label)
		mu.Unlock()
	}

	// 1：复用共享报价链路，指数独立取值。
	wg.Add(1)
	go func() {
		defer wg.Done()
		var err error
		quote, industry, err = c.fetchSnapshotQuote(ctx, stock)
		if quote.Price <= 0 {
			quoteErr = fmt.Errorf("实时行情不可用: %v", err)
		}
		indices, _, _ = c.FetchIndicesWithDate(ctx)
		if len(indices) == 0 {
			recordMissing("大盘指数")
		}
	}()

	// 2：拉取近期日 K 线，并持久化已收盘交易日到本地 SQLite。
	wg.Add(1)
	go func() {
		defer wg.Done()
		list, err := c.fetchDailyBars(ctx, stock, store, todayStr, clock.IsClosedPhase())
		if err != nil || len(list) == 0 {
			slog.Debug("行情子项拉取失败", "code", stock.Code, "item", "近期日K线", "error", err)
			recordMissing("近期日K线")
			return
		}
		bars = list
	}()

	// 3：拉取所属行业/概念板块实时表现。
	wg.Add(1)
	go func() {
		defer wg.Done()
		list, err := c.fetchConcepts(ctx, stock)
		if err != nil || len(list) == 0 {
			slog.Debug("行情子项拉取失败", "code", stock.Code, "item", "所属概念板块", "error", err)
			recordMissing("所属概念板块")
			return
		}
		sectors = list
	}()

	// 4：拉取近期龙虎榜。
	wg.Add(1)
	go func() {
		defer wg.Done()
		list, err := c.fetchDragonTiger(ctx, stock.Code)
		if err == nil {
			lhb = list
		} else {
			slog.Debug("行情子项拉取失败", "code", stock.Code, "item", "龙虎榜", "error", err)
		}
	}()

	// 5：拉取近期个股公告与财经资讯。
	wg.Add(1)
	go func() {
		defer wg.Done()
		list, err := c.fetchNews(ctx, stock)
		if err != nil {
			slog.Debug("行情子项拉取失败", "code", stock.Code, "item", "近期新闻公告", "error", err)
			recordMissing("近期新闻公告")
			return
		}
		news = list
	}()

	// 6：提前与第 1 波并发拉取当日分时走势，避免等待新闻/龙虎榜造成的额外 RTT 阻塞。
	wg.Add(1)
	go func() {
		defer wg.Done()
		if now.Hour()*100+now.Minute() < 930 || now.Weekday() == time.Saturday || now.Weekday() == time.Sunday {
			return
		}
		intra, points, err := c.FetchIntradaySeriesForDate(ctx, stock, 0, 0, todayStr)
		if err != nil {
			slog.Debug("行情子项拉取失败", "code", stock.Code, "item", "当日分时", "error", err)
			recordMissing("当日分时")
			return
		}
		intraday = intra
		if c.intradayRecorder != nil {
			if err := c.intradayRecorder(ctx, todayStr, stock.Code, intra.Source, points); err != nil {
				slog.Warn("保存按需分时失败", "code", stock.Code, "error", err)
			}
		}
	}()

	wg.Wait()

	if quoteErr != nil {
		return nil, quoteErr
	}

	// 7：依赖最新交易日与指数成交额拉取全市场情绪池（命中 60s 内存缓存时 0ms 返回）。
	latestDate := todayStr
	if len(bars) > 0 && bars[len(bars)-1].TradeDate != "" {
		latestDate = bars[len(bars)-1].TradeDate
	}
	var breadth *MarketBreadth
	if b, err := c.fetchMarketBreadth(ctx, latestDate, indices); err != nil {
		slog.Debug("行情子项拉取失败", "code", stock.Code, "item", "涨停情绪池", "error", err)
		recordMissing("全市场涨停情绪池")
	} else {
		breadth = b
	}

	// 7：将新获取到的静态行业与概念回写到本地码表，避免日后重复拉取或询问 AI。
	if industry != "" {
		stock.Industry = industry
	}
	if len(sectors) > 0 {
		names := make([]string, 0, min(maxStoredConcepts, len(sectors)))
		for _, sec := range sectors[:min(maxStoredConcepts, len(sectors))] {
			names = append(names, sec.Name)
		}
		stock.Concepts = names
	}
	if store != nil && stock.Code != "" && stock.Name != "" {
		if err := store.UpsertStock(ctx, stock); err != nil {
			slog.Warn("回写股票行业概念失败", "code", stock.Code, "error", err)
		}
	}

	provenance := map[string]DataProvenance{
		"quote": {
			Source:       quote.Source,
			Quality:      QualityOK,
			AsOf:         quote.SourceAt,
			ReceivedAt:   quote.ReceivedAt,
			TradeDate:    quote.TradeDate,
			SessionPhase: state,
		},
	}
	if intraday != nil {
		provenance["intraday"] = DataProvenance{
			Source:       intraday.Source,
			Quality:      QualityOK,
			ReceivedAt:   now,
			TradeDate:    intraday.TradeDate,
			SessionPhase: state,
			Granularity:  fmt.Sprintf("%dm", intraday.IntervalMinutes),
		}
	}
	if len(bars) > 0 {
		barSource := "tencent"
		if c.FuyaoConfigured() {
			barSource = "fuyao"
		}
		provenance["daily_bars"] = DataProvenance{
			Source:       barSource,
			Quality:      QualityOK,
			ReceivedAt:   now,
			TradeDate:    bars[len(bars)-1].TradeDate,
			SessionPhase: state,
			Granularity:  "1d",
		}
	}

	snap := &StockSnapshot{
		CapturedAt:   now.Format("2006-01-02 15:04"),
		SessionState: state,
		Stock:        stock,
		Quote:        quote,
		Intraday:     intraday,
		RecentBars:   bars,
		Indices:      indices,
		Breadth:      breadth,
		Sectors:      sectors,
		DragonTiger:  lhb,
		News:         news,
		Missing:      missing,
		Provenance:   provenance,
		SourceNote:   "多源实时/公开行情（扶摇/通达信/腾讯/新浪/巨潮，本地短缓存，不构成投资建议）",
	}
	snap.Features = ExtractFeatures(snap)

	c.mu.Lock()
	c.snapCache[cacheKey] = cachedSnapshot{snap: snap, expiresAt: now.Add(cacheTTL)}
	c.mu.Unlock()
	return snap, nil
}
