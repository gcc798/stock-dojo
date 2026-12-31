// Package pools 编排三日票池同步、留存状态与盘后形态复核。
package pools

import (
	"context"

	"golang.org/x/sync/singleflight"

	"stock-dojo/internal/market"
	"stock-dojo/internal/store"
)

// MarketSource 提供同步所需的日期、专题池和同步与形态复核共用的行情。
type MarketSource interface {
	FetchIndicesWithDate(context.Context) ([]market.IndexQuote, string, error)
	FetchTopicPoolByDate(context.Context, string, string) ([]market.PoolStock, error)
	FetchBatchQuotes(context.Context, []string) (map[string]market.PoolStock, error)
	FetchDailyBarsBatchFuyao(context.Context, []market.StockInfo, market.RegistryStore, string, bool) map[string][]market.DailyBar
	FetchDailyBarsCached(context.Context, market.StockInfo, market.RegistryStore, string, bool) ([]market.DailyBar, bool, error)
}

// Service 持有独立票池与行情依赖。同一实例只允许一次写入快照的同步任务。
type Service struct {
	Store     *store.Store
	Market    MarketSource
	Watchlist market.WatchlistStore
	AI        *Evaluator
	syncTasks singleflight.Group
}
