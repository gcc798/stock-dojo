package radar

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"stock-dojo/internal/knowledge"
	"stock-dojo/internal/market"
	"stock-dojo/internal/portfolio"
	"stock-dojo/internal/tsstore"
)

// objectiveCollection 携带客观看板及发布和重评所需的同轮输入。
type objectiveCollection struct {
	report         *Report                           // 本轮客观采集得到的看板报告
	accountProfile portfolio.AccountProfile             // 同一版本的账户资金和费率
	intraday       map[string]tsstore.IntradaySeries // 本轮确认交易日的分时批次
}

// collectObjective 采集盘面并构造客观报告。可为组合刷新补齐辅助数据，采集阶段不调用模型。
func (s *Service) collectObjective(ctx context.Context, req RefreshRequest, master knowledge.Master, profile Profile, mode string, emit func(StreamEvent)) (objectiveCollection, error) {
	now := s.shanghaiNow()
	var clock market.MarketClock
	if s.MarketClient != nil {
		clock = s.MarketClient.MarketClock(ctx, now)
	} else {
		clock = market.ResolveMarketClock(now, nil)
	}
	tradeDate := clock.LatestTradingDay
	if tradeDate == "" {
		tradeDate = now.Format("2006-01-02")
	}
	capturedAt := now.Format("2006-01-02 15:04:05")
	sessionState := clock.MarketPhase
	sessionGuide := BuildSessionGuide(req.SessionMode, now)
	runID := fmt.Sprintf("rd-%s-%09d", now.Format("20060102-150405"), now.Nanosecond())

	emit(StreamEvent{Kind: "status", Stage: "wave1", Label: "正在并行拉取大盘指数、连板天梯、情绪池、主线板块与自选行情…"})

	// 1：读取自选股、账户总资金与逐笔交易流水，并在 Wave 1 通过协程池并行拉取市场级共享数据源与自选报价。
	wave1Start := time.Now()
	var watchItems []market.WatchlistItem
	if s.Watchlist != nil {
		if list, err := s.Watchlist.ListWatchlist(ctx); err != nil {
			slog.Warn("读取自选股列表失败", "req_id", req.RequestID, "error", err)
		} else {
			watchItems = list
		}
	}
	var accountProfile portfolio.AccountProfile
	tradesByCode := map[string][]portfolio.PositionTrade{}
	if s.Portfolio != nil {
		if ap, err := s.Portfolio.GetAccountProfile(ctx); err != nil {
			slog.Warn("读取账户总资金失败", "req_id", req.RequestID, "error", err)
		} else {
			accountProfile = ap
		}
		if trs, err := s.Portfolio.ListPositionTrades(ctx, ""); err != nil {
			slog.Warn("读取持仓逐笔流水失败", "req_id", req.RequestID, "error", err)
		} else {
			for _, tr := range trs {
				tradesByCode[tr.Code] = append(tradesByCode[tr.Code], tr)
			}
		}
	}
	w1Ctx, w1Cancel := context.WithTimeout(ctx, wave1Timeout)
	wave1Data, missing := s.runWave1(w1Ctx, tradeDate, profile.Sources, watchItems)
	w1Cancel()
	wave1MS := time.Since(wave1Start).Milliseconds()

	if wave1Data.tradeDate != "" {
		tradeDate = clock.NormalizeTradeDate(wave1Data.tradeDate)
	}
	if wave1Data.breadth != nil && wave1Data.breadth.TradeDate != "" {
		wave1Data.breadth.TradeDate = clock.NormalizeTradeDate(wave1Data.breadth.TradeDate)
		if !clock.IsCurrentTradingDayOpen() {
			tradeDate = wave1Data.breadth.TradeDate
		}
	}
	if req.RequireCurrent && (tradeDate != now.Format(time.DateOnly) || len(wave1Data.indices) == 0 ||
		(sessionState == "盘中实时" && (wave1Data.breadth == nil || wave1Data.breadth.TradeDate != tradeDate))) {
		return objectiveCollection{}, errors.New("本轮未取得当日必要行情，继续使用最近一次成功快照")
	}

	// 2：0 Token 确定性硬过滤 + 初轮粗排，选出待补全分时/日K/异动原因的外部候选与全量自选股。
	filterStart := time.Now()
	tradingProgress := TradingDayProgress(now)
	fctx := buildFactorContext(wave1Data, tradingProgress)
	preCandidates, watchSeeds := s.preFilterAndSelect(wave1Data.seeds, watchItems, fctx, profile)
	filterMS := time.Since(filterStart).Milliseconds()

	emit(StreamEvent{
		Kind:  "status",
		Stage: "wave2",
		Label: fmt.Sprintf("已初筛 %d 只候选与 %d 只自选，正在并行补齐分时、异动原因与日 K…", len(preCandidates), len(watchSeeds)),
	})

	// 3：Wave 2 协程池并发补齐历史日 K（优先 SQLite 0ms 缓存）、当日分钟分时（含 VWAP 与迷你图点）、个股异动原因。
	wave2Start := time.Now()
	w2Ctx, w2Cancel := context.WithTimeout(ctx, wave2Timeout)
	enriched, intradayBatch, anomalies, cacheHits := s.runWave2Enrich(w2Ctx, tradeDate, clock.IsClosedPhase(), !beforeRegularTrading(now), mode == "ai", preCandidates, watchSeeds)
	w2Cancel()
	wave2MS := time.Since(wave2Start).Milliseconds()

	// 4：基于完整分时、历史 K 线、逐笔流水与监管预警重算 13 维原子因子，生成阶段 1 完整客观看板与宁缺毋滥焦点。
	watchCards, candidateCards, trackMetas := s.buildFinalCards(
		preCandidates, watchItems, watchSeeds, enriched, anomalies, wave1Data.monitors,
		tradesByCode, tradeDate, accountProfile, fctx, profile,
	)
	applyPoolBadges(watchCards, wave1Data.poolBadges)
	applyPoolBadges(candidateCards, wave1Data.poolBadges)
	report := &Report{
		RunID:        runID,
		MasterID:     master.ID,
		MasterName:   master.Name,
		StyleSummary: profile.StyleSummary,
		Mode:         mode,
		TradeDate:    tradeDate,
		CapturedAt:   capturedAt,
		SessionState: sessionState,
		SessionGuide: sessionGuide,
		Indices:      wave1Data.indices,
		Breadth:      wave1Data.breadth,
		Ladder:       wave1Data.ladder,
		HotSectors:   wave1Data.hotSectors,
		Tracks:       trackMetas,
		Watchlist:    watchCards,
		Candidates:   candidateCards,
		Missing:      missing,
		Disclaimer:   disclaimerText,
	}
	report.PrepareLiveIntraday(now)
	report.MarketView = buildHeuristicMarketView(master, report)
	if mode == "fast" {
		// 快刷模式下自动继承同交易日最近一次大师重评的定调与个股剧本，缺失标的使用离线剧本兜底，避免价格刷新刷掉点评。
		s.applyCachedOrHeuristicEval(ctx, master, report)
	}
	focusCodes, noBuy, noBuyReason := SelectFocusCandidates(report)
	report.FocusCodes = focusCodes
	report.MarketView.NoBuyMode = noBuy
	if noBuy && strings.TrimSpace(report.MarketView.NoBuyReason) == "" {
		report.MarketView.NoBuyReason = noBuyReason
	}
	report.Account = ComputeAccountOverview(accountProfile, report.Watchlist, report.MarketView.SuggestedMaxPct)

	report.Timing = RefreshTiming{
		Wave1MS:        wave1MS,
		FilterMS:       filterMS,
		Wave2MS:        wave2MS,
		SeedCount:      len(wave1Data.seeds),
		CandidateCount: len(report.Candidates),
		WatchlistCount: len(report.Watchlist),
		DailyCacheHits: cacheHits,
	}
	return objectiveCollection{report: report, accountProfile: accountProfile, intraday: intradayBatch}, nil
}
