package radar

import (
	"context"
	"sync"

	"stock-dojo/internal/market"
	"stock-dojo/internal/tsstore"
	"stock-dojo/internal/infra"
)

type enrichedStock struct {
	bars        []market.DailyBar        // 可用于因子计算的近期日K
	intraday    *market.IntradaySummary  // 校验过交易日的盘中分时摘要
	sparkline   []SparkPoint             // 前端缩略图所需的采样点
	dragonTiger []market.DragonTigerItem // 近期龙虎榜记录
	news        []market.NewsItem        // 与标的有关的新闻与公告
	dailyCached bool                     // 本轮日K是否命中本地缓存
}

func (s *Service) runWave2Enrich(
	ctx context.Context,
	tradeDate string,
	isClosed bool,
	fetchIntraday bool,
	fetchAux bool,
	candidates []market.PoolStock,
	watchSeeds map[string]market.PoolStock,
) (map[string]enrichedStock, map[string]tsstore.IntradaySeries, map[string]market.StockAnomaly, int) {
	type enrichTarget struct {
		stock    market.PoolStock // 等待补全数据的标的
		needAux  bool             // 是否需要额外获取龙虎榜及资讯
		priority int              // 该标的在补全批次中的优先级
	}
	seen := map[string]bool{}
	targets := make([]enrichTarget, 0, len(candidates)+len(watchSeeds))
	allCodes := make([]string, 0, len(candidates)+len(watchSeeds))
	for _, st := range watchSeeds {
		if st.Code == "" || seen[st.Code] {
			continue
		}
		seen[st.Code] = true
		allCodes = append(allCodes, st.Code)
		targets = append(targets, enrichTarget{stock: st, needAux: fetchAux, priority: 0})
	}
	for i, st := range candidates {
		if st.Code == "" || seen[st.Code] {
			continue
		}
		seen[st.Code] = true
		allCodes = append(allCodes, st.Code)
		targets = append(targets, enrichTarget{stock: st, needAux: fetchAux && i < maxAuxFetchExternal, priority: 1})
	}

	type singleResult struct {
		code   string                 // 当前补全结果对应的证券代码
		data   enrichedStock          // 补全后的各类行情与证据
		points []market.IntradayPoint // 可写入后台时序库的分时采样点
	}

	// 若启用扶摇，先并发执行 1 次批量个股异动原因查询 + 1~2 次批量历史日 K 补齐，几乎零额外耗时。
	var (
		wgPre     sync.WaitGroup
		fuyaoBars = map[string][]market.DailyBar{}
		anomalies map[string]market.StockAnomaly
	)
	if s.MarketClient.HasFuyao() {
		var needRemote []market.StockInfo
		for _, t := range targets {
			info := market.StockInfo{Code: t.stock.Code, Market: t.stock.Market, Name: t.stock.Name}
			if s.Registry != nil {
				if cached, err := s.Registry.GetRecentBars(ctx, info.Code, 20); err == nil && market.HasFreshDailyCache(cached, tradeDate, isClosed) {
					continue
				}
			}
			needRemote = append(needRemote, info)
		}
		if len(needRemote) > 0 {
			wgPre.Add(1)
			go func() {
				defer wgPre.Done()
				fuyaoBars = s.MarketClient.FetchDailyBarsBatchFuyao(ctx, needRemote, s.Registry, tradeDate, isClosed)
			}()
		}
		if len(allCodes) > 0 {
			wgPre.Add(1)
			go func() {
				defer wgPre.Done()
				if am, err := s.MarketClient.FetchFuyaoAnomalies(ctx, allCodes); err == nil {
					anomalies = am
				}
			}()
		}
		wgPre.Wait()
	}

	results, _ := infra.RunBatch(
		ctx,
		infra.BatchOptions{Name: "radar_wave2_enrich", Workers: wave2Workers},
		targets,
		func(t enrichTarget, _ int) string { return t.stock.Code },
		func(taskCtx context.Context, t enrichTarget) (singleResult, error) {
			info := market.StockInfo{
				Code:     t.stock.Code,
				Market:   t.stock.Market,
				Name:     t.stock.Name,
				Industry: t.stock.Industry,
			}
			var (
				wg        sync.WaitGroup
				bars      []market.DailyBar
				cached    bool
				intraday  *market.IntradaySummary
				sparkline []SparkPoint
				points    []market.IntradayPoint
				lhb       []market.DragonTigerItem
				news      []market.NewsItem
			)
			wg.Add(2)
			go func() {
				defer wg.Done()
				if pre, ok := fuyaoBars[info.Code]; ok && len(pre) > 0 {
					bars = pre
					return
				}
				b, hit, err := s.MarketClient.FetchDailyBarsCached(taskCtx, info, s.Registry, tradeDate, isClosed)
				if err == nil {
					bars = b
					cached = hit
				}
			}()
			go func() {
				defer wg.Done()
				if !fetchIntraday {
					return
				}
				// 旧 DuckDB 分时按看板日期写入，无法证明行情源日期；实时路径使用带源日期的行情缓存。
				intra, pts, err := s.MarketClient.FetchIntradaySeriesForDate(taskCtx, info, t.stock.PrevClose, t.stock.OpenPct, tradeDate)
				if err == nil {
					intraday = intra
					points = pts
					sparkline = SampleSparkline(pts, defaultSparkMaxPoints)
				}
			}()
			if t.needAux {
				wg.Add(1)
				go func() {
					defer wg.Done()
					lhb, news = s.MarketClient.FetchAuxContext(taskCtx, info)
				}()
			}
			wg.Wait()

			return singleResult{
				code: t.stock.Code,
				data: enrichedStock{
					bars:        bars,
					intraday:    intraday,
					sparkline:   sparkline,
					dragonTiger: lhb,
					news:        news,
					dailyCached: cached,
				},
				points: points,
			}, nil
		},
	)

	out := make(map[string]enrichedStock, len(targets))
	intradayBatch := make(map[string]tsstore.IntradaySeries, len(targets))
	cacheHits := 0
	for _, r := range results {
		if r.Err != nil {
			continue
		}
		out[r.Value.code] = r.Value.data
		if r.Value.data.dailyCached {
			cacheHits++
		}
		if summary := r.Value.data.intraday; len(r.Value.points) > 0 && summary != nil {
			intradayBatch[r.Value.code] = tsstore.IntradaySeries{Source: summary.Source, IntervalMinutes: summary.IntervalMinutes, Points: r.Value.points}
		}
	}
	return out, intradayBatch, anomalies, cacheHits
}
