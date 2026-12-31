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
	quotes, bars := s.fetchMarketData(ctx, codes, targets, latest)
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

// fetchMarketData 供显式同步和复核补齐行情。复用 SQLite 日 K，缺口走扶摇批量和有界单股回补。
func (s *Service) fetchMarketData(ctx context.Context, codes []string, targets map[string]market.StockInfo, asOf string) (map[string]market.PoolStock, map[string][]market.DailyBar) {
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

	// barCount 补齐日K时复用和读取的目标根数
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
