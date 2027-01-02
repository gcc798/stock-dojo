package radar

import (
	"slices"
	"strings"

	"stock-dojo/internal/market"
	"stock-dojo/internal/portfolio"
)

func buildFactorContext(w1 wave1Result, progress float64) FactorContext {
	fctx := FactorContext{
		SectorRankScore:  map[string]float64{},
		SectorPctChg:     map[string]float64{},
		SectorLimitUpCnt: map[string]int{},
		TradingProgress:  progress,
	}
	for name, cnt := range w1.ztBySector {
		fctx.SectorLimitUpCnt[name] = cnt
		if cnt > fctx.MaxSectorLimitUps {
			fctx.MaxSectorLimitUps = cnt
		}
	}
	for i, sec := range w1.hotSectors {
		rankScore := clampScore(96 - float64(i)*7.5)
		fctx.SectorRankScore[sec.Name] = rankScore
		fctx.SectorPctChg[sec.Name] = sec.PctChg
		if sec.LimitUpCount > fctx.SectorLimitUpCnt[sec.Name] {
			fctx.SectorLimitUpCnt[sec.Name] = sec.LimitUpCount
		}
		if sec.LimitUpCount > fctx.MaxSectorLimitUps {
			fctx.MaxSectorLimitUps = sec.LimitUpCount
		}
	}
	if len(w1.indices) > 0 {
		var sum float64
		for _, idx := range w1.indices {
			sum += idx.PctChg
		}
		fctx.IndexAvgPctChg = round2(sum / float64(len(w1.indices)))
	}
	return fctx
}

func (s *Service) preFilterAndSelect(
	seeds map[string]market.PoolStock,
	watchItems []market.WatchlistItem,
	fctx FactorContext,
	profile Profile,
) ([]market.PoolStock, map[string]market.PoolStock) {
	watchSet := map[string]bool{}
	watchSeeds := map[string]market.PoolStock{}
	for _, w := range watchItems {
		watchSet[w.Code] = true
		if st, ok := seeds[w.Code]; ok {
			watchSeeds[w.Code] = st
		} else {
			watchSeeds[w.Code] = market.PoolStock{
				Code:    w.Code,
				Market:  w.Market,
				Name:    w.Name,
				Sources: []string{"watchlist"},
			}
		}
	}

	type preScored struct {
		stock market.PoolStock // 尚未补齐盘口细节的候选证券
		score float64          // 补齐行情之前的预评分
	}
	var pool []preScored
	for code, st := range seeds {
		if watchSet[code] {
			continue // 自选单独全量保留，不占外部候选名额
		}
		estAmt := EstimateDailyAmountYi(st.AmountYi, fctx.TradingProgress)
		if !PassHardFilters(st, estAmt, profile.HardFilters) {
			continue
		}
		fs := ComputeAtomicFactors(st, nil, nil, fctx)
		bestScore := 0.0
		for _, tr := range profile.Tracks {
			sc, _ := ScoreForTrack(fs, st, tr)
			if sc > bestScore {
				bestScore = sc
			}
		}
		pool = append(pool, preScored{stock: st, score: bestScore})
	}

	slices.SortFunc(pool, func(a, b preScored) int {
		if a.score != b.score {
			if a.score > b.score {
				return -1
			}
			return 1
		}
		if a.stock.AmountYi != b.stock.AmountYi {
			if a.stock.AmountYi > b.stock.AmountYi {
				return -1
			}
			return 1
		}
		return strings.Compare(a.stock.Code, b.stock.Code)
	})

	limit := min(maxPreEnrichCount, len(pool))
	selected := make([]market.PoolStock, 0, limit)
	// 预留少量补全席位给通过硬过滤的滚动池标的，最终赛道排名仍按原评分。
	const poolPrioritySeats = 4
	priority := map[string]bool{}
	for _, candidate := range pool {
		if len(priority) >= min(poolPrioritySeats, limit) {
			break
		}
		if slices.Contains(candidate.stock.Sources, "three_day_pool") {
			selected = append(selected, candidate.stock)
			priority[candidate.stock.Code] = true
		}
	}
	for _, candidate := range pool {
		if len(selected) == limit {
			break
		}
		if !priority[candidate.stock.Code] {
			selected = append(selected, candidate.stock)
		}
	}
	return selected, watchSeeds
}

func (s *Service) buildFinalCards(
	candidates []market.PoolStock,
	watchItems []market.WatchlistItem,
	watchSeeds map[string]market.PoolStock,
	enriched map[string]enrichedStock,
	anomalies map[string]market.StockAnomaly,
	monitors map[string]market.AbnormalMonitorItem,
	tradesByCode map[string][]portfolio.PositionTrade,
	tradeDate string,
	accountProfile portfolio.AccountProfile,
	fctx FactorContext,
	profile Profile,
) ([]CandidateCard, []CandidateCard, []TrackMeta) {
	makeCard := func(st market.PoolStock, track TrackConfig, fs AtomicFactorSet, score float64, factors []FactorScore, en enrichedStock) CandidateCard {
		sec := st.SectorName
		if sec == "" {
			sec = st.Industry
		}
		var anomaly *market.StockAnomaly
		if am, ok := anomalies[st.Code]; ok {
			cp := am
			anomaly = &cp
		}
		var monitor *market.AbnormalMonitorItem
		if mm, ok := monitors[st.Code]; ok {
			cp := mm
			monitor = &cp
		}
		return CandidateCard{
			Code:          st.Code,
			Market:        st.Market,
			Name:          st.Name,
			TrackID:       track.ID,
			TrackName:     track.Name,
			SectorName:    sec,
			Price:         st.Price,
			PrevClose:     st.PrevClose,
			PctChg:        st.PctChg,
			OpenPct:       st.OpenPct,
			OpenPrice:     st.Open,
			Turnover:      st.Turnover,
			AmountYi:      st.AmountYi,
			EstDailyAmtYi: fs.EstDailyAmtYi,
			EstVolRatio5D: fs.EstVolRatio5D,
			FiveDayPctChg: fs.FiveDayPctChg,
			MainFlowWan:   st.MainFlowWan,
			MarketCapYi:   st.MarketCapYi,
			PE:            st.PE,
			Consecutive:   st.ConsecutiveBoards,
			SealAmountYi:  st.SealAmountYi,
			Intraday:      en.intraday,
			Sparkline:     en.sparkline,
			Anomaly:       anomaly,
			Monitor:       monitor,
			DragonTiger:   en.dragonTiger,
			News:          en.news,
			Score:         score,
			Factors:       factors,
			Tags:          fs.FeatureSummary,
			Sources:       st.Sources,
		}
	}

	// 1：构造用户自选与持仓跟踪卡片，基于逐笔流水核算 T+1 可用仓位、双成本与实时盈亏。
	watchCards := make([]CandidateCard, 0, len(watchItems))
	for _, w := range watchItems {
		st := watchSeeds[w.Code]
		// 始终优先采用本地自选库里已核验的合法 UTF-8 简称，防止备源编码异常造成乱码。
		if isCleanUTF8Name(w.Name) {
			st.Name = w.Name
		} else if !isCleanUTF8Name(st.Name) {
			st.Name = w.Code
		}
		en := enriched[w.Code]
		fs := ComputeAtomicFactors(st, en.bars, en.intraday, fctx)
		bestTrack := profile.Tracks[0]
		bestScore := -1.0
		var bestFactors []FactorScore
		for _, tr := range profile.Tracks {
			sc, bd := ScoreForTrack(fs, st, tr)
			if sc > bestScore {
				bestScore = sc
				bestTrack = tr
				bestFactors = bd
			}
		}
		card := makeCard(st, bestTrack, fs, bestScore, bestFactors, en)
		card.IsWatchlist = true
		card.WatchStatus = w.Status
		card.CostPrice = w.CostPrice
		card.EntryNote = w.EntryNote
		prevClose := st.PrevClose
		if prevClose <= 0 && st.Price > 0 && st.PctChg != -100 {
			prevClose = round2(st.Price / (1 + st.PctChg/100))
		}
		if pos := portfolio.ComputePositionSummary(w.Code, tradesByCode[w.Code], tradeDate, st.Price, prevClose, accountProfile); pos != nil {
			card.Position = pos
			if pos.TotalShares > 0 {
				card.WatchStatus = "holding"
				card.CostPrice = pos.DilutedCost
				card.ProfitPct = pos.TotalPnLPct
			} else {
				card.WatchStatus = "watching"
				card.CostPrice = 0
				card.ProfitPct = 0
			}
		} else if w.Status == "holding" && w.CostPrice > 0 && st.Price > 0 {
			card.ProfitPct = round2((st.Price - w.CostPrice) / w.CostPrice * 100)
		}
		watchCards = append(watchCards, card)
	}
	slices.SortFunc(watchCards, func(a, b CandidateCard) int {
		if a.Score != b.Score {
			if a.Score > b.Score {
				return -1
			}
			return 1
		}
		return strings.Compare(a.Code, b.Code)
	})

	// 2：为每只外部候选计算其在全部赛道上的得分，按大师各赛道配额均衡挑出 15~20 只去重标的。
	type trackCand struct {
		card CandidateCard // 已计算赛道评分的个股卡片
	}
	byTrack := make(map[string][]trackCand, len(profile.Tracks))
	for _, st := range candidates {
		en := enriched[st.Code]
		fs := ComputeAtomicFactors(st, en.bars, en.intraday, fctx)
		for _, tr := range profile.Tracks {
			sc, bd := ScoreForTrack(fs, st, tr)
			byTrack[tr.ID] = append(byTrack[tr.ID], trackCand{
				card: makeCard(st, tr, fs, sc, bd, en),
			})
		}
	}

	picked := map[string]bool{}
	finalCandidates := make([]CandidateCard, 0)
	trackMetas := make([]TrackMeta, 0, len(profile.Tracks))
	for _, tr := range profile.Tracks {
		list := byTrack[tr.ID]
		slices.SortFunc(list, func(a, b trackCand) int {
			if a.card.Score != b.card.Score {
				if a.card.Score > b.card.Score {
					return -1
				}
				return 1
			}
			return strings.Compare(a.card.Code, b.card.Code)
		})
		added := 0
		for _, item := range list {
			if picked[item.card.Code] {
				continue
			}
			picked[item.card.Code] = true
			finalCandidates = append(finalCandidates, item.card)
			added++
			if added >= tr.Quota {
				break
			}
		}
		trackMetas = append(trackMetas, TrackMeta{
			ID:          tr.ID,
			Name:        tr.Name,
			Description: tr.Description,
			Count:       added,
		})
	}
	slices.SortFunc(finalCandidates, func(a, b CandidateCard) int {
		if a.Score != b.Score {
			if a.Score > b.Score {
				return -1
			}
			return 1
		}
		return strings.Compare(a.Code, b.Code)
	})
	return watchCards, finalCandidates, trackMetas
}
