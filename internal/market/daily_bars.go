package market

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"stock-dojo/internal/utils"
)

const (
	defaultRecentBarDays  = 20 // 默认拉取并展示的近期日 K 线交易日数
	minCachedBarThreshold = 15 // 本地已缓存日 K 达到该天数后改为增量拉取
	incrementalBarDays    = 5  // 增量拉取最近交易日的 K 线天数
)

// HasFreshDailyCache 判断本地已收盘日 K 缓存是否已满足当前交易日与盘中/盘后新鲜度要求。
func HasFreshDailyCache(cached []DailyBar, todayStr string, isClosed bool) bool {
	if len(cached) < minCachedBarThreshold {
		return false
	}
	lastDate := cached[len(cached)-1].TradeDate
	if !isClosed {
		return lastDate >= previousWeekdayDate(todayStr)
	}
	return lastDate >= todayStr
}

// fetchDailyBars 结合本地 SQLite 历史收盘缓存增量拉取近期日 K 线；已配置扶摇时仅走扶摇且不回退东财，远端失败时退回本地已有缓存。
func (c *Client) fetchDailyBars(ctx context.Context, stock StockInfo, store RegistryStore, todayStr string, isClosed bool) ([]DailyBar, error) {
	var cached []DailyBar
	if store != nil {
		var cacheErr error
		cached, cacheErr = store.GetRecentBars(ctx, stock.Code, defaultRecentBarDays)
		if cacheErr != nil {
			slog.Debug("读取本地日K缓存失败", "code", stock.Code, "error", cacheErr)
		}
	}
	var (
		fresh []DailyBar
		err   error
	)
	if c.FuyaoConfigured() {
		if c.HasFuyao() {
			now := ShanghaiNow()
			series, fuyaoErr := c.fuyaoHistoricalBars(ctx, []StockInfo{stock}, now.AddDate(0, 0, -fuyaoRecentCalendarDays).UnixMilli(), now.UnixMilli())
			if fuyaoErr != nil {
				err = fuyaoErr
			} else if len(series) > 0 {
				fresh = series[0].bars
			}
		} else {
			err = fmt.Errorf("扶摇日 K 暂不可用，跳过东财回退")
		}
	} else {
		limit := defaultRecentBarDays
		// 本地已缓存足够历史收盘日 K 时，只增量拉取最近 5 天，减少网络负载。
		if len(cached) >= minCachedBarThreshold {
			limit = incrementalBarDays
		}
		fresh, err = c.FetchTencentKlines(ctx, stock, PeriodDay, limit)
		if err != nil || len(fresh) == 0 {
			fresh, err = c.FetchTDXKlines(ctx, stock, PeriodDay, limit)
		}
	}
	if err != nil || len(fresh) == 0 {
		if len(cached) > 0 {
			return cached, nil
		}
		return nil, err
	}
	// 仅把已收盘的历史交易日持久化到本地 SQLite；盘中未收盘的当日 K 线暂不作为定稿写库。
	if store != nil {
		if toSave := closedDailyBars(fresh, todayStr, isClosed); len(toSave) > 0 {
			if err := store.SaveDailyBars(ctx, stock.Code, toSave); err != nil {
				slog.Warn("历史日K落库失败", "code", stock.Code, "error", err)
			} else {
				slog.Debug("历史日K已落库", "code", stock.Code, "count", len(toSave))
			}
		}
	}
	// 合并本地历史缓存与最新拉取数据，按交易日升序去重。
	merged := map[string]DailyBar{}
	for _, b := range cached {
		merged[b.TradeDate] = b
	}
	for _, b := range fresh {
		merged[b.TradeDate] = b
	}
	dates := make([]string, 0, len(merged))
	for d := range merged {
		dates = append(dates, d)
	}
	sortStrings(dates)
	if len(dates) > defaultRecentBarDays {
		dates = dates[len(dates)-defaultRecentBarDays:]
	}
	out := make([]DailyBar, 0, len(dates))
	for _, d := range dates {
		out = append(out, merged[d])
	}
	return out, nil
}

// FetchDailyBarsCached 优先 0ms 读本地 SQLite 收盘日 K 缓存，仅对缺少足够历史数据的股票通过网络补齐。
func (c *Client) FetchDailyBarsCached(ctx context.Context, stock StockInfo, store RegistryStore, todayStr string, isClosed bool) ([]DailyBar, bool, error) {
	if store != nil {
		cached, err := store.GetRecentBars(ctx, stock.Code, defaultRecentBarDays)
		if err == nil && HasFreshDailyCache(cached, todayStr, isClosed) {
			c.metrics.Observe(ctx, utils.CallObservation{
				Provider: "sqlite",
				Endpoint: "daily_kline_cache",
				Target:   stock.Code,
				Cached:   true,
			})
			return cached, true, nil
		}
	}
	bars, err := c.fetchDailyBars(ctx, stock, store, todayStr, isClosed)
	return bars, false, err
}

func previousWeekdayDate(todayStr string) string {
	t, err := time.Parse("2006-01-02", todayStr)
	if err != nil {
		return todayStr
	}
	for range 4 {
		t = t.AddDate(0, 0, -1)
		if t.Weekday() != time.Saturday && t.Weekday() != time.Sunday {
			return t.Format("2006-01-02")
		}
	}
	return t.Format("2006-01-02")
}

// FetchDailyBarsBatchFuyao 使用扶摇原生 historical-batch 接口每批 10 只并行拉取近 20 日前复权 K 线并回写本地 SQLite 缓存。
func (c *Client) FetchDailyBarsBatchFuyao(ctx context.Context, stocks []StockInfo, store RegistryStore, todayStr string, isClosed bool) map[string][]DailyBar {
	if !c.HasFuyao() || len(stocks) == 0 {
		return nil
	}
	now := ShanghaiNow()
	endMS := now.UnixMilli()
	startMS := now.AddDate(0, 0, -fuyaoRecentCalendarDays).UnixMilli()

	chunks := make([][]StockInfo, 0, (len(stocks)+fuyaoHistoricalBatchSize-1)/fuyaoHistoricalBatchSize)
	for i := 0; i < len(stocks); i += fuyaoHistoricalBatchSize {
		chunks = append(chunks, stocks[i:min(i+fuyaoHistoricalBatchSize, len(stocks))])
	}

	results, _ := utils.RunBatch(
		ctx,
		utils.BatchOptions{Name: "fuyao_daily_bars_batch", Workers: min(4, len(chunks)), Quiet: true},
		chunks,
		func(chunk []StockInfo, idx int) string { return fmt.Sprintf("kline_batch_%d(%d)", idx, len(chunk)) },
		func(taskCtx context.Context, chunk []StockInfo) (map[string][]DailyBar, error) {
			series, err := c.fuyaoHistoricalBars(taskCtx, chunk, startMS, endMS)
			if err != nil {
				return nil, err
			}
			barsByCode := make(map[string][]DailyBar, len(series))
			for _, item := range series {
				barsByCode[item.code] = item.bars
				if store != nil {
					if toSave := closedDailyBars(item.bars, todayStr, isClosed); len(toSave) > 0 {
						_ = store.SaveDailyBars(taskCtx, item.code, toSave)
					}
				}
			}
			return barsByCode, nil
		},
	)

	merged := make(map[string][]DailyBar, len(stocks))
	for _, r := range results {
		if r.Err != nil {
			continue
		}
		for code, bars := range r.Value {
			merged[code] = bars
		}
	}
	return merged
}

// closedDailyBars 只保留可以作为收盘定稿写入的日 K。
func closedDailyBars(bars []DailyBar, todayStr string, isClosed bool) []DailyBar {
	var closed []DailyBar
	for _, bar := range bars {
		if bar.TradeDate < todayStr || isClosed {
			closed = append(closed, bar)
		}
	}
	return closed
}
