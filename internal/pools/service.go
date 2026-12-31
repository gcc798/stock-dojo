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
	Store     *store.Store          // 保存名单、留存状态和本地行情的SQLite存储
	Market    MarketSource          // 显式同步和复核时用于补齐行情的来源
	Watchlist market.WatchlistStore // 展示用的只读自选股数据源
	AI        *Evaluator            // 可选的主动形态复核能力
	syncTasks singleflight.Group    // 同一票池实例的在途同步合并器
}
