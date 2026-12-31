package pools

import (
	"context"
	"log/slog"
	"slices"
	"strings"
	"time"

	"stock-dojo/internal/market"
	"stock-dojo/internal/store"
	"stock-dojo/internal/utils"
)

// Badge 提供看板直接展示的轻量留存信息。
type Badge struct {
	Status        string `json:"status"`
	RetentionDays int    `json:"retention_days"`
	LastPoolTypes string `json:"last_pool_types"`
	FirstSeenDate string `json:"first_seen_date"`
	LastPoolDate  string `json:"last_pool_date"`
}

// RetentionDays 以已确认交易日计数，入池当日计一天。
func RetentionDays(dates []string, first string) int {
	count := 0
	for _, date := range dates {
		if date >= first {
			count++
		}
	}
	return count
}

// PoolHit 表示单只股票在某个交易日命中的池类型。
type PoolHit struct {
	Date string `json:"date"`
	Type string `json:"type"`
}

// Shape 表示均线相对位置和最近三日表现，空字段表示历史长度不足。
type Shape struct {
	MA5Pct      *float64 `json:"ma5_pct,omitempty"`
	MA10Pct     *float64 `json:"ma10_pct,omitempty"`
	MA20Pct     *float64 `json:"ma20_pct,omitempty"`
	BelowMA5    bool     `json:"below_ma5"`
	BelowMA10   bool     `json:"below_ma10"`
	ThreeDayPct *float64 `json:"three_day_pct,omitempty"`
	Warnings    []string `json:"warnings,omitempty"`
}

// RollingView 组合人工留存资料、行情及近三日轨迹。
type RollingView struct {
	store.RollingPoolItem
	ListingBoard  string            `json:"listing_board"`
	RetentionDays int               `json:"retention_days"`
	IsWatchlist   bool              `json:"is_watchlist"`
	Quote         *market.PoolStock `json:"quote,omitempty"`
	Shape         Shape             `json:"shape"`
	Trajectory    []PoolHit         `json:"trajectory"`
}

// Overview 是三日工作台简报。日期倒序，数量按三日合并去重。
type Overview struct {
	BoardScope   BoardScope    `json:"board_scope"`
	Dates        []string      `json:"dates"`
	Counts       PoolCounts    `json:"counts"`
	Rolling      []RollingView `json:"rolling"`
	LastSyncedAt *time.Time    `json:"last_synced_at"`
}

// PoolCounts 表示四个工作台汇总数。
type PoolCounts struct {
	Active int `json:"active"`
	ZT     int `json:"zt"`
	ZB     int `json:"zb"`
	DB     int `json:"db"`
}

// DailyView 是单日名单或近三日按代码合并的名单，指标取同一标的最近入池日。
type DailyView struct {
	store.DailyTopicItem
	ListingBoard  string                 `json:"listing_board"`
	PoolTypes     []string               `json:"pool_types"`
	TradeDates    []string               `json:"trade_dates"`
	Trajectory    []PoolHit              `json:"trajectory"`
	Rolling       *store.RollingPoolItem `json:"rolling,omitempty"`
	RetentionDays int                    `json:"retention_days"`
	IsWatchlist   bool                   `json:"is_watchlist"`
}

// Overview 按上市板块返回最近一次成功同步的数据，可选补齐范围内留存标的的行情和形态。
func (s *Service) Overview(ctx context.Context, summary bool, scope BoardScope) (Overview, error) {
	dates, synced, err := s.Store.PoolDates(ctx)
	if err != nil {
		return Overview{}, err
	}
	overview := Overview{BoardScope: scope, Dates: dates[:min(windowDays, len(dates))], Rolling: []RollingView{}}
	if synced > 0 {
		at := time.Unix(0, synced).In(market.ShanghaiNow().Location())
		overview.LastSyncedAt = &at
	}
	items, err := s.Store.ListRollingPoolItems(ctx, "")
	if err != nil {
		return Overview{}, err
	}
	hits, err := s.Store.ListDailyTopicPool(ctx, overview.Dates, "")
	if err != nil {
		return Overview{}, err
	}
	items = slices.DeleteFunc(items, func(item store.RollingPoolItem) bool {
		return item.RiskWarning || !scope.includes(item.Code)
	})
	hits = slices.DeleteFunc(eligiblePoolHits(hits), func(hit store.DailyTopicItem) bool {
		return !scope.includes(hit.Code)
	})
	overview.Counts = countPools(items, hits)
	if summary || len(items) == 0 {
		return overview, nil
	}
	watching, err := s.watchCodes(ctx)
	if err != nil {
		return Overview{}, err
	}
	calendar, err := s.Store.PoolTradingDates(ctx)
	if err != nil {
		return Overview{}, err
	}
	marketCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	quotes, bars := s.enrichRolling(marketCtx, items)
	cancel()
	traces := buildTrajectory(hits)
	for _, item := range items {
		view := RollingView{
			RollingPoolItem: item, ListingBoard: listingBoard(item.Code), RetentionDays: RetentionDays(calendar, item.FirstSeenDate),
			IsWatchlist: watching[item.Code], Trajectory: traces[item.Code],
		}
		quote := quotes[item.Code]
		if quote.Price > 0 {
			view.Quote = &quote
		}
		view.Shape = computeShape(bars[item.Code], view.Quote, item.LastPoolDate, calendar)
		overview.Rolling = append(overview.Rolling, view)
	}
	return overview, ctx.Err()
}

func countPools(items []store.RollingPoolItem, hits []store.DailyTopicItem) PoolCounts {
	var counts PoolCounts
	unique := map[string]map[string]bool{"zt": {}, "zb": {}, "db": {}}
	for _, row := range hits {
		unique[row.PoolType][row.Code] = true
	}
	for _, item := range items {
		if item.Status == store.PoolActive {
			counts.Active++
		}
	}
	counts.ZT, counts.ZB, counts.DB = len(unique["zt"]), len(unique["zb"]), len(unique["db"])
	return counts
}

func buildTrajectory(items []store.DailyTopicItem) map[string][]PoolHit {
	traces := make(map[string][]PoolHit)
	for _, item := range items {
		traces[item.Code] = append(traces[item.Code], PoolHit{Date: item.TradeDate, Type: item.PoolType})
	}
	return traces
}

// Daily 按上市板块查询单日或近三日合并明细，并标注同日断板与炸板重叠。
func (s *Service) Daily(ctx context.Context, date, kind string, scope BoardScope) ([]DailyView, error) {
	dates, _, err := s.Store.PoolDates(ctx)
	if err != nil {
		return nil, err
	}
	window := dates[:min(windowDays, len(dates))]
	tradeDates := window
	if date != "all" {
		tradeDates = []string{date}
		if !slices.Contains(window, date) {
			window = append(slices.Clone(window), date)
		}
	}
	hits, err := s.Store.ListDailyTopicPool(ctx, window, "")
	if err != nil {
		return nil, err
	}
	rolling, err := s.Store.ListRollingPoolItems(ctx, "")
	if err != nil {
		return nil, err
	}
	watching, err := s.watchCodes(ctx)
	if err != nil {
		return nil, err
	}
	calendar, err := s.Store.PoolTradingDates(ctx)
	if err != nil {
		return nil, err
	}
	hits = eligiblePoolHits(hits)
	byCode := make(map[string]store.RollingPoolItem, len(rolling))
	for _, item := range rolling {
		byCode[item.Code] = item
	}

	indices := map[string]int{}
	traces := buildTrajectory(hits)
	out := []DailyView{}
	for _, hit := range hits {
		if hit.PoolType != kind || !scope.includes(hit.Code) || byCode[hit.Code].RiskWarning || !slices.Contains(tradeDates, hit.TradeDate) {
			continue
		}
		if idx, exists := indices[hit.Code]; exists {
			out[idx].TradeDates = append(out[idx].TradeDates, hit.TradeDate)
			continue
		}
		item := DailyView{
			DailyTopicItem: hit, ListingBoard: listingBoard(hit.Code), Trajectory: traces[hit.Code], TradeDates: []string{hit.TradeDate},
			IsWatchlist: watching[hit.Code],
		}
		for _, poolKind := range []string{"zt", "zb", "db"} {
			if slices.Contains(traces[hit.Code], PoolHit{Date: hit.TradeDate, Type: poolKind}) {
				item.PoolTypes = append(item.PoolTypes, poolKind)
			}
		}
		// 交集在两个 Tab 下都可辨认，断板标签由实际差集决定。
		if slices.Contains(item.PoolTypes, "zb") {
			item.IsBrokenBoard = true
		}
		if saved, ok := byCode[hit.Code]; ok {
			item.Rolling = &saved
			item.RetentionDays = RetentionDays(calendar, saved.FirstSeenDate)
		}
		indices[hit.Code] = len(out)
		out = append(out, item)
	}
	return out, nil
}

func (s *Service) watchCodes(ctx context.Context) (map[string]bool, error) {
	out := map[string]bool{}
	if s.Watchlist == nil {
		return out, nil
	}
	items, err := s.Watchlist.ListWatchlist(ctx)
	for _, item := range items {
		out[item.Code] = true
	}
	return out, err
}

// enrichSnapshots 尽力填充历史发生日行情。实时报价只能补到指数确认的当前交易日。
func (s *Service) enrichSnapshots(ctx context.Context, latest, anchor string, snapshots []store.DailyTopicSnapshot) {
	ctx, cancel := context.WithTimeout(ctx, 32*time.Second)
	defer cancel()
	targets := map[string]market.StockInfo{}
	liveCodes := map[string]bool{}
	missingSectors := map[string]bool{}
	for _, snapshot := range snapshots {
		for _, item := range snapshot.Items {
			if item.SectorName == "" {
				missingSectors[item.Code] = true
			}
			if snapshot.Type != "db" && item.Turnover > 0 && item.AmountYi > 0 {
				continue
			}
			if snapshot.Date == latest && latest == anchor {
				liveCodes[item.Code] = true
			}
			if snapshot.Type == "db" || snapshot.Date != latest || latest != anchor {
				targets[item.Code] = market.StockInfo{Code: item.Code, Name: item.Name, Market: item.Market}
			}
		}
	}
	codes := make([]string, 0, len(liveCodes))
	for code := range liveCodes {
		codes = append(codes, code)
	}
	quotes, bars := s.loadMarketData(ctx, codes, targets, latest)
	sectors := make(map[string]string, len(missingSectors))
	if provider, ok := s.Market.(interface {
		FetchFuyaoStockIndustries(context.Context, []string) (map[string]string, error)
	}); ok {
		industryCodes := make([]string, 0, len(missingSectors))
		for code := range missingSectors {
			industryCodes = append(industryCodes, code)
		}
		slices.Sort(industryCodes)
		for chunk := range slices.Chunk(industryCodes, 100) {
			result, err := provider.FetchFuyaoStockIndustries(ctx, chunk)
			if err == nil {
				for code, sector := range result {
					sectors[code] = sector
				}
			}
		}
	}
	for _, snapshot := range snapshots {
		for i := range snapshot.Items {
			item := &snapshot.Items[i]
			if item.SectorName == "" {
				item.SectorName = sectors[item.Code]
			}
			if q, ok := quotes[item.Code]; ok && snapshot.Date == latest && latest == anchor {
				if item.Price == 0 {
					item.Price, item.PctChg = q.Price, q.PctChg
				}
				if item.Turnover == 0 {
					item.Turnover = q.Turnover
				}
				if item.AmountYi == 0 {
					item.AmountYi = q.AmountYi
				}
				item.VolumeRatio = q.VolumeRatio
			}
			series := bars[item.Code]
			for index, bar := range series {
				if bar.TradeDate == snapshot.Date {
					if item.Price == 0 {
						item.Price, item.PctChg = bar.Close, bar.PctChg
					}
					if item.Turnover == 0 {
						item.Turnover = bar.Turnover
					}
					if item.AmountYi == 0 {
						item.AmountYi = bar.Amount / 1e8
					}
					if item.VolumeRatio == 0 {
						item.VolumeRatio = historicalVolumeRatio(series, index)
					}
					break
				}
			}
		}
	}
}

func historicalVolumeRatio(series []market.DailyBar, index int) float64 {
	const days = 5
	if index < days {
		return 0
	}
	var prior float64
	for _, bar := range series[index-days : index] {
		prior += bar.Volume
	}
	if prior <= 0 {
		return 0
	}
	return series[index].Volume * days / prior
}

func (s *Service) enrichRolling(ctx context.Context, items []store.RollingPoolItem) (map[string]market.PoolStock, map[string][]market.DailyBar) {
	codes := make([]string, 0, len(items))
	targets := make(map[string]market.StockInfo, len(items))
	for _, item := range items {
		codes = append(codes, item.Code)
		targets[item.Code] = market.StockInfo{Code: item.Code, Name: item.Name, Market: item.Market}
	}
	return s.loadMarketData(ctx, codes, targets, market.ShanghaiNow().Format(time.DateOnly))
}

// loadMarketData 使用 SQLite 日 K、扶摇批量和有界单股回补。数据不足时保留空字段。
func (s *Service) loadMarketData(ctx context.Context, codes []string, targets map[string]market.StockInfo, asOf string) (map[string]market.PoolStock, map[string][]market.DailyBar) {
	var quotes map[string]market.PoolStock
	done := make(chan struct{})
	go func() {
		defer close(done)
		if len(codes) > 0 {
			var err error
			quotes, err = s.Market.FetchBatchQuotes(ctx, codes)
			if err != nil {
				slog.Warn("三日票池实时行情暂不可用", "req_id", utils.RequestID(ctx), "stocks", len(codes))
			}
		}
	}()

	const barCount = 20
	bars := make(map[string][]market.DailyBar, len(targets))
	missing := make([]market.StockInfo, 0, len(targets))
	now := market.ShanghaiNow()
	closed := asOf < now.Format(time.DateOnly) || market.SessionState(now) == "盘后收盘"
	for _, stock := range targets {
		if cached, err := s.Store.GetRecentBars(ctx, stock.Code, barCount); err == nil && len(cached) >= barCount &&
			cached[len(cached)-1].TradeDate >= asOf {
			bars[stock.Code] = cached
			continue
		}
		missing = append(missing, stock)
	}
	slices.SortFunc(missing, func(a, b market.StockInfo) int { return strings.Compare(a.Code, b.Code) })
	for code, series := range s.Market.FetchDailyBarsBatchFuyao(ctx, missing, s.Store, asOf, closed) {
		bars[code] = series
	}
	missing = slices.DeleteFunc(missing, func(stock market.StockInfo) bool { return len(bars[stock.Code]) > 0 })
	results, _ := utils.RunBatch(ctx, utils.BatchOptions{Name: "three_day_pool_bars", Workers: 6, Quiet: true},
		missing, func(stock market.StockInfo, _ int) string { return stock.Code },
		func(ctx context.Context, stock market.StockInfo) ([]market.DailyBar, error) {
			bars, _, err := s.Market.FetchDailyBarsCached(ctx, stock, s.Store, asOf, closed)
			return bars, err
		})
	for i, result := range results {
		if result.Err == nil && len(result.Value) > 0 {
			bars[missing[i].Code] = result.Value
		}
	}
	<-done
	return quotes, bars
}

// computeShape 用近 20 根日 K 计算均线位置，以最近两根收盘 K 判断破位软预警。
func computeShape(bars []market.DailyBar, quote *market.PoolStock, lastHit string, dates []string) Shape {
	var out Shape
	if len(bars) > 0 {
		n := len(bars)
		price := bars[n-1].Close
		if quote != nil {
			price = quote.Price
		}
		out.MA5Pct = relativeToMA(bars, price, 5)
		out.MA10Pct = relativeToMA(bars, price, 10)
		out.MA20Pct = relativeToMA(bars, price, 20)
		out.BelowMA5 = out.MA5Pct != nil && *out.MA5Pct < 0
		out.BelowMA10 = out.MA10Pct != nil && *out.MA10Pct < 0
		if n >= 4 && bars[n-4].Close > 0 {
			pct := (bars[n-1].Close/bars[n-4].Close - 1) * 100
			out.ThreeDayPct = &pct
		}
		if n >= 11 {
			latest, prev := bars[n-1], bars[n-2]
			currentMA := relativeToMA(bars, latest.Close, 10)
			prevMA := relativeToMA(bars[:n-1], prev.Close, 10)
			if currentMA != nil && prevMA != nil && *currentMA < 0 && *prevMA < 0 &&
				latest.Close < latest.Open && historicalVolumeRatio(bars, n-1) >= 1.3 {
				out.Warnings = append(out.Warnings, "连续两日跌破10日线 · 放量收阴")
			}
		}
	}
	knownDates := make(map[string]bool)
	for _, date := range dates {
		if date > lastHit {
			knownDates[date] = true
		}
	}
	for _, bar := range bars {
		if bar.TradeDate > lastHit {
			knownDates[bar.TradeDate] = true
		}
	}
	if len(knownDates) > 15 {
		out.Warnings = append(out.Warnings, "超过15个交易日未再入池")
	}
	return out
}

func relativeToMA(bars []market.DailyBar, price float64, days int) *float64 {
	if len(bars) < days || price <= 0 {
		return nil
	}
	var sum float64
	for _, bar := range bars[len(bars)-days:] {
		if bar.Close <= 0 {
			return nil
		}
		sum += bar.Close
	}
	pct := (price*float64(days)/sum - 1) * 100
	return &pct
}
