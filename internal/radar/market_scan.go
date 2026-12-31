package radar

import (
	"context"
	"slices"
	"strings"
	"sync"
	"unicode/utf8"

	"stock-dojo/internal/market"
	"stock-dojo/internal/pools"
	"stock-dojo/internal/utils"
)

type wave1Result struct {
	tradeDate  string                                // 行情源确认的最新交易日
	indices    []market.IndexQuote                   // 宽基指数快照
	breadth    *market.MarketBreadth                 // 大盘情绪与涨跌停统计
	ladder     *market.LimitUpLadder                 // 当日连板天梯
	monitors   map[string]market.AbnormalMonitorItem // 按证券代码映射的交易所监控提示
	hotSectors []market.HotSector                    // 板块热度排名
	ztBySector map[string]int                        // 按板块汇总的涨停证券数
	seeds      map[string]market.PoolStock           // 初筛待排序的证券种子
	poolBadges map[string]*pools.Badge               // 按证券代码索引的三日票池徽标
}

func (s *Service) runWave1(ctx context.Context, tradeDate string, sources []string, watchItems []market.WatchlistItem) (wave1Result, []string) {
	hasSource := func(name string) bool { return slices.Contains(sources, name) }
	useFuyao := s.MarketClient.HasFuyao()
	rollingSeeds, poolBadges := s.readThreeDayPool(ctx)
	watchCodes := make([]string, 0, len(watchItems))
	for _, w := range watchItems {
		watchCodes = append(watchCodes, w.Code)
	}

	// 优先以 1 次极快指数请求确定交易所真实最新交易日，避免周末/节假日或本机时钟偏差导致涨停池按错误日期查空。
	var (
		mu         sync.Mutex
		indices    []market.IndexQuote
		pools      *market.TopicPoolBundle
		ladder     *market.LimitUpLadder
		monitors   map[string]market.AbnormalMonitorItem
		concepts   []market.HotSector
		industries []market.HotSector
		rankings   = map[string][]market.PoolStock{}
		watchQuote = map[string]market.PoolStock{}
		missing    []string
	)
	if idxList, realDate, idxErr := s.MarketClient.FetchIndicesWithDate(ctx); idxErr == nil {
		indices = idxList
		if realDate != "" {
			tradeDate = realDate
		}
	} else {
		missing = append(missing, "大盘指数")
	}

	type feedKind struct {
		id    string // 行情任务的内部标识
		label string // 日志和缺失提示使用的名称
	}
	feeds := []feedKind{
		{id: "topic_pools", label: "涨停情绪池"},
	}
	if useFuyao {
		// 启用同花顺扶摇主源时，全量改用官方行业榜、热股/飙升榜、龙虎榜、连板天梯与重点监控，彻底绕开东财 push2。
		feeds = append(feeds,
			feedKind{id: "fuyao_industries", label: "同花顺行业榜"},
			feedKind{id: "fuyao_hot", label: "同花顺热股/飙升榜"},
			feedKind{id: "fuyao_lhb", label: "同花顺龙虎榜"},
			feedKind{id: "fuyao_ladder", label: "连板天梯"},
			feedKind{id: "fuyao_monitors", label: "监管重点监控"},
		)
	} else {
		feeds = append(feeds,
			feedKind{id: "sectors_concept", label: "热门概念板块"},
			feedKind{id: "sectors_industry", label: "热门行业板块"},
		)
		for _, rk := range []string{"amount_top", "main_flow_top", "momentum_top", "turnover_top", "value_top"} {
			if hasSource(rk) {
				feeds = append(feeds, feedKind{id: rk, label: rk})
			}
		}
	}
	if len(watchCodes) > 0 {
		feeds = append(feeds, feedKind{id: "watchlist_quotes", label: "自选批量报价"})
	}

	_, _ = utils.RunBatch(
		ctx,
		utils.BatchOptions{Name: "radar_wave1", Workers: wave1Workers},
		feeds,
		func(f feedKind, _ int) string { return f.id },
		func(taskCtx context.Context, f feedKind) (struct{}, error) {
			var err error
			switch f.id {
			case "topic_pools":
				var bundle *market.TopicPoolBundle
				bundle, err = s.MarketClient.FetchTopicPools(taskCtx, tradeDate, indices)
				if err == nil {
					mu.Lock()
					pools = bundle
					if bundle.Breadth == nil {
						missing = append(missing, "涨停池统计")
					}
					mu.Unlock()
				}
			case "fuyao_industries":
				var list []market.HotSector
				list, err = s.MarketClient.FetchFuyaoHotIndustries(taskCtx, 10)
				if err == nil {
					mu.Lock()
					industries = list
					mu.Unlock()
				}
			case "sectors_concept":
				var list []market.HotSector
				list, err = s.MarketClient.FetchHotSectors(taskCtx, "concept", 8)
				if err == nil {
					mu.Lock()
					concepts = list
					mu.Unlock()
				}
			case "sectors_industry":
				var list []market.HotSector
				list, err = s.MarketClient.FetchHotSectors(taskCtx, "industry", 6)
				if err == nil {
					mu.Lock()
					industries = list
					mu.Unlock()
				}
			case "fuyao_hot":
				var list []market.PoolStock
				list, err = s.MarketClient.FetchFuyaoHotStocks(taskCtx, 35)
				if err == nil && len(list) > 0 {
					mu.Lock()
					rankings["fuyao_hot"] = list
					mu.Unlock()
				}
			case "fuyao_lhb":
				var list []market.PoolStock
				list, err = s.MarketClient.FetchFuyaoDragonTigerSeeds(taskCtx)
				if err == nil && len(list) > 0 {
					mu.Lock()
					rankings["fuyao_lhb"] = list
					mu.Unlock()
				}
			case "fuyao_ladder":
				var lad *market.LimitUpLadder
				lad, err = s.MarketClient.FetchFuyaoLimitUpLadder(taskCtx)
				if err == nil && lad != nil {
					mu.Lock()
					ladder = lad
					mu.Unlock()
				}
			case "fuyao_monitors":
				var mm map[string]market.AbnormalMonitorItem
				mm, err = s.MarketClient.FetchFuyaoAbnormalMonitors(taskCtx)
				if err == nil {
					mu.Lock()
					monitors = mm
					mu.Unlock()
				}
			case "watchlist_quotes":
				var qm map[string]market.PoolStock
				qm, err = s.MarketClient.FetchBatchQuotes(taskCtx, watchCodes)
				if err == nil {
					mu.Lock()
					watchQuote = qm
					mu.Unlock()
				}
			default:
				var list []market.PoolStock
				list, err = s.MarketClient.FetchMarketRanking(taskCtx, f.id, 35)
				if err == nil {
					mu.Lock()
					rankings[f.id] = list
					mu.Unlock()
				}
			}
			if err != nil {
				mu.Lock()
				missing = append(missing, f.label)
				mu.Unlock()
			}
			return struct{}{}, err
		},
	)

	// 补齐两市合计成交额到 Breadth。
	if pools != nil && pools.Breadth != nil && pools.Breadth.TotalAmountYi == 0 {
		var totalYi float64
		for _, idx := range indices {
			if idx.Code == "000001" || idx.Code == "399001" {
				totalYi += idx.AmountYi
			}
		}
		pools.Breadth.TotalAmountYi = round2(totalYi)
	}

	// 统计涨停池各主线题材/原因聚集度，并派生当日涨停题材榜（即使无东财概念接口也能准确反映真实主线）。
	ztBySector := map[string]int{}
	var derivedThemes []market.HotSector
	if pools != nil {
		derivedThemes = buildLimitUpThemeSectors(pools.LimitUpStocks, ztBySector)
	}
	if len(concepts) == 0 && len(derivedThemes) > 0 {
		concepts = derivedThemes
	}

	// Wave 1.5：非扶摇模式下并行抓取东财前 4 个主线板块的领涨前排股。
	var sectorStocks []market.PoolStock
	if !useFuyao && hasSource("hot_sectors") && len(concepts)+len(industries) > 0 {
		preSecs := mergeHotSectors(concepts, industries, ztBySector)
		topSecs := preSecs[:min(maxHotSectorFetch, len(preSecs))]
		res, _ := utils.RunBatch(
			ctx,
			utils.BatchOptions{Name: "radar_hot_sector_stocks", Workers: len(topSecs)},
			topSecs,
			func(sec market.HotSector, _ int) string { return sec.Name },
			func(taskCtx context.Context, sec market.HotSector) ([]market.PoolStock, error) {
				return s.MarketClient.FetchSectorTopStocks(taskCtx, sec.Code, sec.Name, 8)
			},
		)
		for _, r := range res {
			if r.Err == nil {
				sectorStocks = append(sectorStocks, r.Value...)
			}
		}
	}

	// 归并全部来源的种子股票，保留最全的实时字段与所有命中的来源标签。
	seeds := map[string]market.PoolStock{}
	mergeStock := func(st market.PoolStock) {
		if st.Code == "" {
			return
		}
		cur, exists := seeds[st.Code]
		if !exists {
			seeds[st.Code] = st
			return
		}
		if !isCleanUTF8Name(cur.Name) && isCleanUTF8Name(st.Name) {
			cur.Name = st.Name
		}
		if cur.Price == 0 && st.Price > 0 {
			cur.Price = st.Price
		}
		if cur.PrevClose == 0 && st.PrevClose > 0 {
			cur.PrevClose = st.PrevClose
		}
		if cur.Open == 0 && st.Open > 0 {
			cur.Open = st.Open
			cur.OpenPct = st.OpenPct
		}
		if cur.High == 0 && st.High > 0 {
			cur.High = st.High
			cur.Low = st.Low
		}
		if cur.PctChg == 0 && st.PctChg != 0 {
			cur.PctChg = st.PctChg
		}
		if cur.Turnover == 0 && st.Turnover > 0 {
			cur.Turnover = st.Turnover
		}
		if cur.VolumeRatio == 0 && st.VolumeRatio > 0 {
			cur.VolumeRatio = st.VolumeRatio
		}
		if cur.AmountYi == 0 && st.AmountYi > 0 {
			cur.AmountYi = st.AmountYi
		}
		if cur.MarketCapYi == 0 && st.MarketCapYi > 0 {
			cur.MarketCapYi = st.MarketCapYi
		}
		if cur.PE == 0 && st.PE != 0 {
			cur.PE = st.PE
		}
		if cur.MainFlowWan == 0 && st.MainFlowWan != 0 {
			cur.MainFlowWan = st.MainFlowWan
		}
		if cur.Industry == "" {
			cur.Industry = st.Industry
		}
		if st.SectorName != "" && (cur.SectorName == "" || slices.Contains(st.Sources, "hot_sectors")) {
			cur.SectorName = st.SectorName
		}
		if st.ConsecutiveBoards > cur.ConsecutiveBoards {
			cur.ConsecutiveBoards = st.ConsecutiveBoards
		}
		if st.SealAmountYi > cur.SealAmountYi {
			cur.SealAmountYi = st.SealAmountYi
		}
		if cur.FirstSealTime == "" {
			cur.FirstSealTime = st.FirstSealTime
		}
		if st.BrokenCount > cur.BrokenCount {
			cur.BrokenCount = st.BrokenCount
		}
		cur.IsST = cur.IsST || st.IsST
		cur.IsLimitUp = cur.IsLimitUp || st.IsLimitUp
		cur.IsBrokenBoard = cur.IsBrokenBoard || st.IsBrokenBoard
		cur.YesterdayLimitUp = cur.YesterdayLimitUp || st.YesterdayLimitUp
		for _, src := range st.Sources {
			if src != "" && !slices.Contains(cur.Sources, src) {
				cur.Sources = append(cur.Sources, src)
			}
		}
		seeds[st.Code] = cur
	}

	if pools != nil {
		if hasSource("zt_pool") {
			for _, st := range pools.LimitUpStocks {
				mergeStock(st)
			}
		}
		if hasSource("zb_pool") {
			for _, st := range pools.BrokenStocks {
				mergeStock(st)
			}
		}
		if hasSource("strong_pool") {
			for _, st := range pools.StrongStocks {
				mergeStock(st)
			}
		}
	}
	for _, st := range sectorStocks {
		mergeStock(st)
	}
	for _, list := range rankings {
		for _, st := range list {
			mergeStock(st)
		}
	}
	for _, st := range watchQuote {
		st.Sources = append(st.Sources, "watchlist")
		mergeStock(st)
	}

	for _, item := range rollingSeeds {
		mergeStock(market.PoolStock{Code: item.Code, Market: item.Market, Name: item.Name, SectorName: item.SectorName, Sources: []string{"three_day_pool"}})
	}

	// 批量补齐种子股票缺失的换手率/量比/开盘价/成交额（扶摇+腾讯并行互补），同时反查同花顺标准行业名。
	var needQuoteCodes []string
	var needIndustryCodes []string
	priorityQuote := map[string]bool{}
	for _, item := range rollingSeeds[:min(40, len(rollingSeeds))] {
		st := seeds[item.Code]
		if st.Turnover == 0 || st.AmountYi == 0 || st.Open == 0 {
			needQuoteCodes = append(needQuoteCodes, item.Code)
			priorityQuote[item.Code] = true
		}
	}
	for _, st := range seeds {
		if !priorityQuote[st.Code] && (st.Turnover == 0 || st.AmountYi == 0 || st.Open == 0) && len(needQuoteCodes) < 120 {
			needQuoteCodes = append(needQuoteCodes, st.Code)
		}
		if useFuyao && len(needIndustryCodes) < 100 {
			needIndustryCodes = append(needIndustryCodes, st.Code)
		}
	}
	var wgEnrich sync.WaitGroup
	var extraQuotes map[string]market.PoolStock
	var stockIndustries map[string]string
	if len(needQuoteCodes) > 0 {
		wgEnrich.Add(1)
		go func() {
			defer wgEnrich.Done()
			if qm, err := s.MarketClient.FetchBatchQuotes(ctx, needQuoteCodes); err == nil {
				extraQuotes = qm
			}
		}()
	}
	if useFuyao && len(needIndustryCodes) > 0 {
		wgEnrich.Add(1)
		go func() {
			defer wgEnrich.Done()
			if im, err := s.MarketClient.FetchFuyaoStockIndustries(ctx, needIndustryCodes); err == nil {
				stockIndustries = im
			}
		}()
	}
	wgEnrich.Wait()

	for _, st := range extraQuotes {
		mergeStock(st)
	}
	for code, ind := range stockIndustries {
		if cur, ok := seeds[code]; ok && ind != "" {
			cur.Industry = ind
			if cur.SectorName == "" {
				cur.SectorName = ind
			}
			if cur.IsLimitUp {
				ztBySector[ind]++
			}
			seeds[code] = cur
		}
	}

	hotSectors := mergeHotSectors(concepts, industries, ztBySector)

	if indices == nil {
		indices = make([]market.IndexQuote, 0)
	}
	if hotSectors == nil {
		hotSectors = make([]market.HotSector, 0)
	}
	out := wave1Result{
		tradeDate:  tradeDate,
		indices:    indices,
		ladder:     ladder,
		monitors:   monitors,
		hotSectors: hotSectors,
		ztBySector: ztBySector,
		seeds:      seeds,
		poolBadges: poolBadges,
	}
	if pools != nil {
		out.breadth = pools.Breadth
	}
	return out, missing
}

// buildLimitUpThemeSectors 按涨停池中的涨停原因聚合当日最强主线题材，同时回填各题材涨停家数映射。
func buildLimitUpThemeSectors(limitUps []market.PoolStock, ztBySector map[string]int) []market.HotSector {
	type themeAgg struct {
		name      string  // 涨停题材名称
		count     int     // 对应的涨停证券数量
		leader    string  // 该题材的代表性标的
		leaderPct float64 // 代表性标的的涨跌百分比
		maxLBC    int     // 该题材的最高连板数
	}
	agg := map[string]*themeAgg{}
	for _, st := range limitUps {
		name := strings.TrimSpace(st.SectorName)
		if name == "" {
			name = strings.TrimSpace(st.Industry)
		}
		if name == "" {
			continue
		}
		ztBySector[name]++
		item, ok := agg[name]
		if !ok {
			item = &themeAgg{name: name}
			agg[name] = item
		}
		item.count++
		if st.ConsecutiveBoards > item.maxLBC || (st.ConsecutiveBoards == item.maxLBC && st.PctChg > item.leaderPct) {
			item.maxLBC = st.ConsecutiveBoards
			item.leader = st.Name
			item.leaderPct = st.PctChg
		}
	}
	out := make([]market.HotSector, 0, len(agg))
	for _, item := range agg {
		if item.count < 2 && len(agg) > 6 {
			continue
		}
		out = append(out, hotSectorFromTheme(item.name, item.count, item.leader, item.leaderPct))
	}
	slices.SortFunc(out, func(a, b market.HotSector) int {
		if a.LimitUpCount != b.LimitUpCount {
			if a.LimitUpCount > b.LimitUpCount {
				return -1
			}
			return 1
		}
		return strings.Compare(a.Name, b.Name)
	})
	if len(out) > 8 {
		out = out[:8]
	}
	return out
}

func hotSectorFromTheme(name string, ztCount int, leader string, leaderPct float64) market.HotSector {
	// 按同题材涨停聚集度估算展示强度，真实行业涨幅由扶摇行业指数接口提供。
	estPct := round2(min(8.5, 1.5+float64(ztCount)*0.9))
	return market.HotSector{
		Code:         "TH-" + name,
		Name:         name,
		Kind:         "concept",
		PctChg:       estPct,
		LimitUpCount: ztCount,
		LeaderName:   leader,
		LeaderPctChg: leaderPct,
	}
}

func mergeHotSectors(concepts, industries []market.HotSector, ztBySector map[string]int) []market.HotSector {
	seen := map[string]bool{}
	merged := make([]market.HotSector, 0, len(concepts)+len(industries))
	for _, list := range [][]market.HotSector{concepts, industries} {
		for _, sec := range list {
			if seen[sec.Name] {
				continue
			}
			seen[sec.Name] = true
			sec.LimitUpCount = ztBySector[sec.Name]
			merged = append(merged, sec)
		}
	}
	slices.SortFunc(merged, func(a, b market.HotSector) int {
		scoreA := a.PctChg*1.4 + float64(a.LimitUpCount)*0.8
		scoreB := b.PctChg*1.4 + float64(b.LimitUpCount)*0.8
		if scoreA != scoreB {
			if scoreA > scoreB {
				return -1
			}
			return 1
		}
		return strings.Compare(a.Name, b.Name)
	})
	if len(merged) > 10 {
		merged = merged[:10]
	}
	return merged
}

func isCleanUTF8Name(name string) bool {
	name = strings.TrimSpace(name)
	return name != "" && utf8.ValidString(name) && !strings.ContainsRune(name, '\uFFFD')
}
