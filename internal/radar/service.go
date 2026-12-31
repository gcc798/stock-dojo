package radar

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"stock-dojo/internal/knowledge"
	"stock-dojo/internal/market"
	"stock-dojo/internal/pools"
	"stock-dojo/internal/retrieval"
	"stock-dojo/internal/store"
	"stock-dojo/internal/tsstore"
	"stock-dojo/internal/utils"
)

// 看板并发度、候选预筛规模与单阶段超时预算常量。
const (
	wave1Workers        = 6
	wave2Workers        = 8
	maxHotSectorFetch   = 4
	maxPreEnrichCount   = 22
	maxAuxFetchExternal = 10
	wave1Timeout        = 12 * time.Second
	wave2Timeout        = 15 * time.Second
	aiJudgeTimeout      = 75 * time.Second
	aiJudgeTokenBudget  = 3500
	disclaimerText      = "以上看板基于公开实时行情与大师思想模型做客观筛选与实战推演，仅供学习与个人复盘参考，不构成任何投资建议，买卖操作请自主决策。"
)

// Service 编排全市场并行扫描、动态按大师配置的多维初筛、DuckDB 时序落库与大师结构化研判。
type Service struct {
	SaveReviewedReport func(context.Context, knowledge.RadarReportRecord, *Report) error // 原子保存研判报告及待发通知

	ModelBreaker  *utils.Breaker            // 看板大师重评独立熔断器
	Masters       *knowledge.MasterRegistry // 多大师只读注册表
	MarketClient  *market.Client            // 带协程池与耗时观测的免费行情客户端
	Registry      market.RegistryStore      // 本地股票静态码表与已收盘日 K 缓存
	ThreeDayPools ThreeDayPoolReader        // 三日留存资料和交易日只读来源（可选）
	Watchlist     market.WatchlistStore     // 用户自选股与持仓状态持久化仓库
	Portfolio     market.PortfolioStore     // 账户总资金与逐笔持仓交易流水持久化仓库（可选）
	RadarStore    knowledge.RadarStore      // 看板研判历史持久化（SQLite）
	Repo          knowledge.Repository      // 大师知识库只读检索仓库
	Encoder       *retrieval.Encoder        // 本机语义向量编码器（可选）
	TSStore       *tsstore.Store            // DuckDB 分时与刷新轨迹时序库（可选）
	Inference     retrieval.Inference       // 大模型推理配置
	Profiles      *ProfileLoader            // masters/<id>/radar.json 热加载器
	knowMu        sync.Mutex                // 保护大师核心战法检索缓存的并发读写
	knowCache     map[string][]string       // 键为 masterID|queries，避免重复并发撞单进程向量编码器
	aiMu          sync.Mutex                // 保护同交易日最近一次大师重评结论缓存，供高频快刷继承剧本
	aiCache       map[string]cachedAIEval   // 键为 masterID|tradeDate
	now           func() time.Time          // 测试中固定上海时点，线上默认使用当前时间
}

func (s *Service) shanghaiNow() time.Time {
	if s.now != nil {
		return s.now()
	}
	return market.ShanghaiNow()
}

type cachedAIEval struct {
	marketView *MasterMarketView
	verdicts   map[string]*MasterVerdict
}

// ProfileSummary 返回指定大师当前生效的选股配置摘要，供前端展示维度侧重。
func (s *Service) ProfileSummary(masterID string) Profile {
	if s.Profiles == nil {
		return DefaultProfile()
	}
	return s.Profiles.Load(masterID)
}

// Refresh 执行两阶段实战看板刷新：阶段 1 通过协程池极速输出 0 Token 客观看板并写入 DuckDB；阶段 2（mode=ai）联动知识库生成大师研判。
func (s *Service) Refresh(ctx context.Context, req RefreshRequest, onEvent func(StreamEvent)) (*Report, error) {
	totalStart := time.Now()
	if req.RequestID != "" {
		ctx = utils.WithRequestID(ctx, req.RequestID)
	}
	mode := "fast"
	if strings.EqualFold(strings.TrimSpace(req.Mode), "ai") {
		mode = "ai"
	}
	master := s.Masters.Resolve(req.MasterID)
	profile := s.ProfileSummary(master.ID)
	now := s.shanghaiNow()
	tradeDate := now.Format("2006-01-02")
	capturedAt := now.Format("2006-01-02 15:04:05")
	sessionState := market.SessionState(now)
	sessionGuide := BuildSessionGuide(req.SessionMode, now)
	runID := fmt.Sprintf("rd-%s-%09d", now.Format("20060102-150405"), now.Nanosecond())

	emit := func(ev StreamEvent) {
		if onEvent != nil {
			onEvent(ev)
		}
	}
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
	var accountProfile market.AccountProfile
	tradesByCode := map[string][]market.PositionTrade{}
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
		tradeDate = wave1Data.tradeDate
	}
	if req.RequireCurrent && (tradeDate != now.Format(time.DateOnly) || len(wave1Data.indices) == 0 ||
		(sessionState == "盘中实时" && (wave1Data.breadth == nil || wave1Data.breadth.TradeDate != tradeDate))) {
		return nil, errors.New("本轮未取得当日必要行情，继续使用最近一次成功快照")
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
	enriched, intradayBatch, anomalies, cacheHits := s.runWave2Enrich(w2Ctx, tradeDate, sessionState == "盘后收盘", !beforeRegularTrading(now), mode == "ai", preCandidates, watchSeeds)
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

	// 5：批量落库 DuckDB（分时分钟点 + 市场快照 + 候选快照 + 第三方接口指标），并立刻推送阶段 1 客观看板给前端秒渲染。
	var duckdbMS int64
	var savedPoints int
	if s.TSStore != nil {
		pts, d1, err := s.TSStore.SaveIntradayBatch(ctx, tradeDate, intradayBatch)
		if err != nil {
			slog.Warn("DuckDB 写入分时失败", "req_id", req.RequestID, "error", err)
		} else {
			savedPoints = pts
			duckdbMS += d1.Milliseconds()
		}
		if d2, err := s.TSStore.SaveRadarRun(ctx, buildMarketSnapshotRow(report, time.Since(totalStart).Milliseconds()), buildCandidateRows(report), s.MarketClient.Metrics().Snapshot()); err != nil {
			slog.Warn("DuckDB 写入看板轨迹失败", "req_id", req.RequestID, "error", err)
		} else {
			duckdbMS += d2.Milliseconds()
		}
	}

	report.Timing = RefreshTiming{
		Wave1MS:        wave1MS,
		FilterMS:       filterMS,
		Wave2MS:        wave2MS,
		DuckDBMS:       duckdbMS,
		TotalMS:        time.Since(totalStart).Milliseconds(),
		SeedCount:      len(wave1Data.seeds),
		CandidateCount: len(report.Candidates),
		WatchlistCount: len(report.Watchlist),
		DailyCacheHits: cacheHits,
		IntradayPoints: savedPoints,
	}
	report.APIMetrics = s.MarketClient.Metrics().Snapshot()

	emit(StreamEvent{Kind: "objective", Stage: "objective", Label: "客观盘面与多维打分已就绪", Report: report})

	// 6：按请求研判并发布报告。客观采集和大师重评都使用同一版本。
	if mode == "ai" {
		s.reviewReport(ctx, master, profile, report, accountProfile, emit)
	}
	if err := s.persistReport(ctx, report); err != nil {
		return nil, err
	}

	slog.Info("看板刷新完成",
		"req_id", req.RequestID,
		"master", master.ID,
		"mode", mode,
		"seeds", report.Timing.SeedCount,
		"candidates", report.Timing.CandidateCount,
		"watchlist", report.Timing.WatchlistCount,
		"wave1_ms", report.Timing.Wave1MS,
		"filter_ms", report.Timing.FilterMS,
		"wave2_ms", report.Timing.Wave2MS,
		"duckdb_ms", report.Timing.DuckDBMS,
		"ai_ms", report.Timing.AIMS,
		"total_ms", report.Timing.TotalMS,
		"daily_cache_hits", report.Timing.DailyCacheHits,
		"intraday_points", report.Timing.IntradayPoints,
	)

	emit(StreamEvent{Kind: "done", Stage: "done", Label: "刷新完成", Report: report})
	return report, nil
}

// Review 根据已有客观快照执行研判，不重复采集行情。调用方独占传入的报告。
func (s *Service) Review(ctx context.Context, report *Report, emit func(StreamEvent)) error {
	master := s.Masters.Resolve(report.MasterID)
	report.Mode = "ai"
	if s.ModelBreaker == nil || !time.Now().Before(s.ModelBreaker.OpenUntil()) {
		s.enrichReviewContext(ctx, report)
	}
	var account market.AccountProfile
	if report.Account != nil {
		account.TotalCapital = report.Account.TotalCapital
	}
	s.reviewReport(ctx, master, s.ProfileSummary(master.ID), report, account, emit)
	if err := ctx.Err(); err != nil {
		return err
	}
	return s.persistReport(ctx, report)
}

// enrichReviewContext 补齐重评需要的龙虎榜和资讯，不重复采集价格或分时。
func (s *Service) enrichReviewContext(ctx context.Context, report *Report) {
	auxCtx, cancel := context.WithTimeout(ctx, wave2Timeout)
	defer cancel()
	targets := append(slices.Clone(report.Watchlist), report.Candidates[:min(maxAuxFetchExternal, len(report.Candidates))]...)
	results, _ := utils.RunBatch(auxCtx, utils.BatchOptions{Name: "radar_review_context", Workers: wave2Workers}, targets,
		func(card CandidateCard, _ int) string { return card.Code },
		func(ctx context.Context, card CandidateCard) (CandidateCard, error) {
			if len(card.DragonTiger) == 0 && len(card.News) == 0 {
				card.DragonTiger, card.News = s.MarketClient.FetchAuxContext(ctx, market.StockInfo{Code: card.Code, Market: card.Market, Name: card.Name})
			}
			return card, nil
		})
	byCode := make(map[string]CandidateCard, len(results))
	for _, result := range results {
		if result.Err == nil {
			byCode[result.Value.Code] = result.Value
		}
	}
	for _, cards := range [][]CandidateCard{report.Watchlist, report.Candidates} {
		for i := range cards {
			if source, ok := byCode[cards[i].Code]; ok {
				cards[i].DragonTiger, cards[i].News = source.DragonTiger, source.News
			}
		}
	}
}

// reviewReport 研判一个已有版本并回写对应的 DuckDB 候选结论。
func (s *Service) reviewReport(ctx context.Context, master knowledge.Master, profile Profile, report *Report, accountProfile market.AccountProfile, emit func(StreamEvent)) {
	emit(StreamEvent{Kind: "status", Stage: "ai", Label: fmt.Sprintf("「%s」正在结合思想体系研判大盘、持仓剧本与新机会…", master.Name)})
	aiStart := time.Now()
	aiCtx, aiCancel := context.WithTimeout(ctx, aiJudgeTimeout)
	s.runMasterEvaluation(aiCtx, master, profile, report)
	aiCancel()
	// 统一复核宁缺毋滥焦点集合、避坑预警与账户建议仓位红绿灯。
	focusCodes, noBuy, noBuyReason := SelectFocusCandidates(report)
	report.FocusCodes = focusCodes
	if report.MarketView != nil {
		report.MarketView.NoBuyMode = noBuy
		if noBuy && strings.TrimSpace(report.MarketView.NoBuyReason) == "" {
			report.MarketView.NoBuyReason = noBuyReason
		}
		if len(report.MarketView.AvoidWarnings) == 0 {
			report.MarketView.AvoidWarnings = BuildAvoidWarnings(report)
		}
		if !report.MarketView.Fallback {
			report.MarketView.EvaluatedAt = s.shanghaiNow().Format("2006-01-02 15:04:05")
			s.saveMasterEvalCache(master.ID, report)
		}
		report.Account = ComputeAccountOverview(accountProfile, report.Watchlist, report.MarketView.SuggestedMaxPct)
	}
	report.Timing.AIMS = time.Since(aiStart).Milliseconds()
	report.Timing.TotalMS = report.Timing.TotalMS + report.Timing.AIMS
	report.APIMetrics = s.MarketClient.Metrics().Snapshot()

	if s.TSStore != nil {
		verdicts := map[string]string{}
		for _, c := range report.Watchlist {
			if c.Verdict != nil {
				verdicts[c.Code] = c.Verdict.Verdict
			}
		}
		for _, c := range report.Candidates {
			if c.Verdict != nil {
				verdicts[c.Code] = c.Verdict.Verdict
			}
		}
		if err := s.TSStore.UpdateCandidateVerdicts(ctx, report.RunID, verdicts); err != nil {
			slog.Warn("DuckDB 回写大师结论失败", "req_id", utils.RequestID(ctx), "error", err)
		}
	}
}

func (s *Service) persistReport(ctx context.Context, report *Report) error {
	if s.RadarStore == nil {
		return nil
	}
	raw, err := json.Marshal(report)
	if err != nil {
		return fmt.Errorf("序列化看板快照: %w", err)
	}
	rec := knowledge.RadarReportRecord{
		ID: report.RunID, MasterID: report.MasterID, TradeDate: report.TradeDate,
		SessionState: report.SessionState, Mode: report.Mode, CapturedAt: report.CapturedAt,
		ReportJSON: string(raw), CreatedNS: time.Now().UnixNano(),
	}
	if report.Mode == "ai" && s.SaveReviewedReport != nil {
		return s.SaveReviewedReport(ctx, rec, report)
	}
	if err := s.RadarStore.SaveRadarReport(ctx, rec); err != nil {
		return fmt.Errorf("保存看板快照: %w", err)
	}
	return nil
}

// ThreeDayPoolReader 是看板使用的三日票池只读接口。
type ThreeDayPoolReader interface {
	ListRollingPoolItems(context.Context, string) ([]store.RollingPoolItem, error)
	PoolTradingDates(context.Context) ([]string, error)
}

// PoolBadges 为轻量快刷和已保存的看板报告补入最新留存状态。
func (s *Service) PoolBadges(ctx context.Context) map[string]*pools.Badge {
	_, badges := s.readThreeDayPool(ctx)
	return badges
}

// readThreeDayPool 一次读取观察与归档信息，数据库不可用时保持看板正常扫描。
func (s *Service) readThreeDayPool(ctx context.Context) ([]store.RollingPoolItem, map[string]*pools.Badge) {
	if s.ThreeDayPools == nil {
		return nil, nil
	}
	items, err := s.ThreeDayPools.ListRollingPoolItems(ctx, "")
	if err != nil {
		slog.Warn("看板读取三日票池失败", "req_id", utils.RequestID(ctx))
		return nil, nil
	}
	dates, err := s.ThreeDayPools.PoolTradingDates(ctx)
	if err != nil {
		slog.Warn("看板读取三日票池交易日失败", "req_id", utils.RequestID(ctx))
		return nil, nil
	}
	badges := make(map[string]*pools.Badge, len(items))
	var active []store.RollingPoolItem
	for _, item := range items {
		if item.RiskWarning {
			continue
		}
		badges[item.Code] = &pools.Badge{
			Status: item.Status, RetentionDays: pools.RetentionDays(dates, item.FirstSeenDate),
			FirstSeenDate: item.FirstSeenDate, LastPoolDate: item.LastPoolDate, LastPoolTypes: item.LastPoolTypes,
		}
		if item.Status == store.PoolActive {
			active = append(active, item)
		}
	}
	slices.SortStableFunc(active, func(a, b store.RollingPoolItem) int {
		return strings.Compare(b.LastPoolDate, a.LastPoolDate)
	})
	return active, badges
}

func applyPoolBadges(cards []CandidateCard, badges map[string]*pools.Badge) {
	if badges == nil {
		return
	}
	for i := range cards {
		cards[i].ThreeDayPool = badges[cards[i].Code]
	}
}

type wave1Result struct {
	tradeDate  string
	indices    []market.IndexQuote
	breadth    *market.MarketBreadth
	ladder     *market.LimitUpLadder
	monitors   map[string]market.AbnormalMonitorItem
	hotSectors []market.HotSector
	ztBySector map[string]int
	seeds      map[string]market.PoolStock
	poolBadges map[string]*pools.Badge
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
		id    string
		label string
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
		name      string
		count     int
		leader    string
		leaderPct float64
		maxLBC    int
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
		stock market.PoolStock
		score float64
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

type enrichedStock struct {
	bars        []market.DailyBar
	intraday    *market.IntradaySummary
	sparkline   []SparkPoint
	dragonTiger []market.DragonTigerItem
	news        []market.NewsItem
	dailyCached bool
}

func (s *Service) runWave2Enrich(
	ctx context.Context,
	tradeDate string,
	isClosed bool,
	fetchIntraday bool,
	fetchAux bool,
	candidates []market.PoolStock,
	watchSeeds map[string]market.PoolStock,
) (map[string]enrichedStock, map[string][]market.IntradayPoint, map[string]market.StockAnomaly, int) {
	type enrichTarget struct {
		stock    market.PoolStock
		needAux  bool
		priority int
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
		code   string
		data   enrichedStock
		points []market.IntradayPoint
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
				if cached, err := s.Registry.GetRecentBars(ctx, info.Code, 20); err == nil && len(cached) >= 15 {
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

	results, _ := utils.RunBatch(
		ctx,
		utils.BatchOptions{Name: "radar_wave2_enrich", Workers: wave2Workers},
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
	intradayBatch := make(map[string][]market.IntradayPoint, len(targets))
	cacheHits := 0
	for _, r := range results {
		if r.Err != nil {
			continue
		}
		out[r.Value.code] = r.Value.data
		if r.Value.data.dailyCached {
			cacheHits++
		}
		if len(r.Value.points) > 0 {
			intradayBatch[r.Value.code] = r.Value.points
		}
	}
	return out, intradayBatch, anomalies, cacheHits
}

func (s *Service) buildFinalCards(
	candidates []market.PoolStock,
	watchItems []market.WatchlistItem,
	watchSeeds map[string]market.PoolStock,
	enriched map[string]enrichedStock,
	anomalies map[string]market.StockAnomaly,
	monitors map[string]market.AbnormalMonitorItem,
	tradesByCode map[string][]market.PositionTrade,
	tradeDate string,
	accountProfile market.AccountProfile,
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
		if pos := market.ComputePositionSummary(w.Code, tradesByCode[w.Code], tradeDate, st.Price, prevClose, accountProfile); pos != nil {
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
		card CandidateCard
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

func (s *Service) runMasterEvaluation(ctx context.Context, master knowledge.Master, profile Profile, report *Report) {
	// 1：按“大师 + 固定战法词”串行检索并缓存知识库要点，避免并发撞单进程 Jina 编码器触发“编码器忙”降级。
	aiTraceStart := time.Now()
	knowStart := time.Now()
	knowCacheHit := false
	var knowledgeSnippets []string
	if s.Repo != nil && len(profile.KnowledgeQueries) > 0 {
		cacheKey := master.ID + "|" + strings.Join(profile.KnowledgeQueries, "||")
		s.knowMu.Lock()
		cached, hit := s.knowCache[cacheKey]
		s.knowMu.Unlock()
		if hit {
			knowCacheHit = true
			knowledgeSnippets = slices.Clone(cached)
		} else {
			res, _ := utils.RunBatch(
				ctx,
				utils.BatchOptions{Name: "radar_knowledge_retrieval", Workers: 1},
				profile.KnowledgeQueries,
				func(q string, _ int) string { return q },
				func(taskCtx context.Context, q string) (string, error) {
					rows, _, err := retrieval.SearchDiverseForMaster(taskCtx, s.Repo, s.Encoder, master.ID, q)
					if err != nil {
						return "", err
					}
					var b strings.Builder
					for _, r := range rows[:min(2, len(rows))] {
						text := strings.TrimSpace(r.Clean)
						if text == "" {
							text = strings.TrimSpace(r.Text)
						}
						runes := []rune(text)
						if len(runes) > 220 {
							text = string(runes[:220]) + "…"
						}
						fmt.Fprintf(&b, "- [%s] %s\n", r.Title, text)
					}
					return b.String(), nil
				},
			)
			for _, r := range res {
				if r.Err == nil && strings.TrimSpace(r.Value) != "" {
					knowledgeSnippets = append(knowledgeSnippets, r.Value)
				}
			}
			if len(knowledgeSnippets) > 0 {
				s.knowMu.Lock()
				if s.knowCache == nil {
					s.knowCache = map[string][]string{}
				}
				s.knowCache[cacheKey] = slices.Clone(knowledgeSnippets)
				s.knowMu.Unlock()
			}
		}
	}

	knowElapsed := time.Since(knowStart).Milliseconds()
	// 2：无云端或本地推理可用时直接优雅降级为规则研判。
	if s.Inference.Provider == "deepseek" && strings.TrimSpace(s.Inference.APIKey) == "" {
		applyFallbackEvaluation(master, report)
		return
	}

	finish, err := s.ModelBreaker.Begin(time.Now())
	if err != nil {
		applyFallbackEvaluation(master, report)
		return
	}

	systemPrompt, userPrompt := buildRadarPrompts(master, profile, report, knowledgeSnippets)
	var llmResp struct {
		MarketView struct {
			CycleStage      string   `json:"cycle_stage"`
			Stance          string   `json:"stance"`
			SuggestedMaxPct float64  `json:"suggested_max_pct"`
			ActionBoundary  string   `json:"action_boundary"`
			Summary         string   `json:"summary"`
			MainlineNote    string   `json:"mainline_note"`
			NoBuyMode       bool     `json:"no_buy_mode"`
			NoBuyReason     string   `json:"no_buy_reason"`
			AvoidWarnings   []string `json:"avoid_warnings"`
		} `json:"market_view"`
		Stocks []struct {
			Code          string `json:"code"`
			Verdict       string `json:"verdict"`
			StrategyTag   string `json:"strategy_tag"`
			Thesis        string `json:"thesis"`
			ConfirmSignal string `json:"confirm_signal"`
			TrimSignal    string `json:"trim_signal"`
			InvalidSignal string `json:"invalid_signal"`
			RiskNote      string `json:"risk_note"`
		} `json:"stocks"`
	}

	started := time.Now()
	rawJSON, llmUsage, retried, err := s.Inference.CompleteJSONDetailed(ctx, systemPrompt, userPrompt, aiJudgeTokenBudget, false, &llmResp)
	modelErr := err
	if modelErr == nil && strings.TrimSpace(llmResp.MarketView.Summary) == "" {
		modelErr = errors.New("模型返回摘要为空")
	}
	finish(utils.ClassifyDependencyFailure(modelErr))

	llmElapsed := time.Since(started).Milliseconds()
	s.MarketClient.Metrics().Observe(ctx, utils.CallObservation{
		Provider:      s.Inference.Provider,
		Endpoint:      "radar_judge",
		Target:        master.ID,
		Duration:      time.Since(started),
		Err:           err,
		SlowThreshold: 12 * time.Second,
	})

	recordRadarTrace := func(status, errMsg, title string) {
		if s.TSStore == nil {
			return
		}
		model := s.Inference.Model
		if model == "" && s.Inference.Provider != "deepseek" {
			model = retrieval.DefaultLocalModel
		}
		steps := 1
		if retried {
			steps = 2
		}
		knowNote := fmt.Sprintf("查询词：%s\n缓存命中：%v\n\n%s", strings.Join(profile.KnowledgeQueries, " | "), knowCacheHit, strings.Join(knowledgeSnippets, "\n"))
		limitUpCnt := 0
		if report.Breadth != nil {
			limitUpCnt = report.Breadth.LimitUpCount
		}
		traceID := fmt.Sprintf("rdr-%d-%s", aiTraceStart.UnixMilli(), utils.RequestID(ctx))
		s.TSStore.SaveLLMTraceAsync(tsstore.LLMTrace{
			TraceID:         traceID,
			ReqID:           utils.RequestID(ctx),
			Scene:           "radar_ai",
			MasterID:        master.ID,
			ChatTitle:       title,
			SourceScene:     "radar_refresh",
			Provider:        s.Inference.Provider,
			Model:           model,
			Thinking:        false,
			LLMStepCnt:      steps,
			TotalMS:         time.Since(aiTraceStart).Milliseconds(),
			CacheHitTokens:  llmUsage.CacheHit,
			CacheMissTokens: llmUsage.CacheMiss,
			OutputTokens:    llmUsage.Output,
			TotalTokens:     llmUsage.CacheHit + llmUsage.CacheMiss + llmUsage.Output,
			Status:          status,
			ErrorMsg:        errMsg,
			InputPreview:    fmt.Sprintf("持仓/观察 %d 只 · 候选 %d 只 · 涨停 %d 家", len(report.Watchlist), len(report.Candidates), limitUpCnt),
			OutputPreview:   strings.TrimSpace(llmResp.MarketView.Summary),
			CreatedNS:       aiTraceStart.UnixNano(),
		}, []tsstore.LLMObservation{
			{
				Seq:             1,
				Kind:            "knowledge",
				Name:            "战法知识库预检",
				StartedOffsetMS: 0,
				DurationMS:      knowElapsed,
				Status:          "ok",
				InputText:       strings.Join(profile.KnowledgeQueries, "\n"),
				OutputText:      knowNote,
			},
			{
				Seq:             2,
				Kind:            "llm",
				Name:            "大师重评 JSON 推理",
				Model:           model,
				Thinking:        false,
				StartedOffsetMS: started.Sub(aiTraceStart).Milliseconds(),
				DurationMS:      llmElapsed,
				CacheHitTokens:  llmUsage.CacheHit,
				CacheMissTokens: llmUsage.CacheMiss,
				OutputTokens:    llmUsage.Output,
				FinishReason:    "stop",
				Status:          status,
				ErrorMsg:        errMsg,
				InputText:       "【System Prompt】\n" + systemPrompt + "\n\n【User Prompt】\n" + userPrompt,
				OutputText:      rawJSON,
			},
		})
	}

	if err != nil || strings.TrimSpace(llmResp.MarketView.Summary) == "" {
		slog.Warn("大师看板大模型研判失败，已降级为离线规则推演", "req_id", utils.RequestID(ctx), "master", master.ID, "error", err)
		errText := "模型返回摘要为空"
		if err != nil {
			errText = err.Error()
		}
		recordRadarTrace("fallback", errText, fmt.Sprintf("%s · 大师重评降级", master.Name))
		applyFallbackEvaluation(master, report)
		return
	}
	recordRadarTrace("ok", "", fmt.Sprintf("%s · %s", strings.TrimSpace(llmResp.MarketView.CycleStage), strings.TrimSpace(llmResp.MarketView.Stance)))

	stage := strings.TrimSpace(llmResp.MarketView.CycleStage)
	defMaxPct, defBoundary := SuggestedMaxPositionByCycle(stage)
	maxPct := llmResp.MarketView.SuggestedMaxPct
	if maxPct <= 0 || maxPct > 90 {
		maxPct = defMaxPct
	}
	boundary := strings.TrimSpace(llmResp.MarketView.ActionBoundary)
	if boundary == "" {
		boundary = defBoundary
	}

	report.MarketView = &MasterMarketView{
		CycleStage:      stage,
		Stance:          strings.TrimSpace(llmResp.MarketView.Stance),
		SuggestedMaxPct: round2(maxPct),
		ActionBoundary:  boundary,
		Summary:         strings.TrimSpace(llmResp.MarketView.Summary),
		MainlineNote:    strings.TrimSpace(llmResp.MarketView.MainlineNote),
		NoBuyMode:       llmResp.MarketView.NoBuyMode,
		NoBuyReason:     strings.TrimSpace(llmResp.MarketView.NoBuyReason),
		AvoidWarnings:   llmResp.MarketView.AvoidWarnings,
		Fallback:        false,
	}

	verdictMap := map[string]*MasterVerdict{}
	for _, st := range llmResp.Stocks {
		code := market.ExtractCode(st.Code)
		if code == "" {
			continue
		}
		v := normalizeVerdict(st.Verdict)
		verdictMap[code] = &MasterVerdict{
			Verdict:       v,
			VerdictLabel:  verdictLabel(v),
			StrategyTag:   strings.TrimSpace(st.StrategyTag),
			Thesis:        strings.TrimSpace(st.Thesis),
			ConfirmSignal: strings.TrimSpace(st.ConfirmSignal),
			TrimSignal:    strings.TrimSpace(st.TrimSignal),
			InvalidSignal: strings.TrimSpace(st.InvalidSignal),
			RiskNote:      strings.TrimSpace(st.RiskNote),
		}
	}

	for i := range report.Watchlist {
		if v, ok := verdictMap[report.Watchlist[i].Code]; ok {
			report.Watchlist[i].Verdict = v
		} else {
			report.Watchlist[i].Verdict = buildFallbackStockVerdict(report.Watchlist[i])
		}
	}
	for i := range report.Candidates {
		if v, ok := verdictMap[report.Candidates[i].Code]; ok {
			report.Candidates[i].Verdict = v
		} else {
			report.Candidates[i].Verdict = buildFallbackStockVerdict(report.Candidates[i])
		}
	}
}

func buildRadarPrompts(master knowledge.Master, profile Profile, report *Report, knowledgeSnippets []string) (string, string) {
	var sys strings.Builder
	fmt.Fprintf(&sys, "你是「%s」，请严格以第一人称“我”的实战交易思想，用大白话对下面这份真实客观的 A 股盘面、用户持仓和候选池做结构化实战研判。\n", master.Name)
	if profile.AIGuidance != "" {
		sys.WriteString("研判纪律：" + profile.AIGuidance + "\n")
	}
	if len(master.Mind.Framework) > 0 {
		sys.WriteString("我的核心思想框架：\n")
		for _, layer := range master.Mind.Framework {
			fmt.Fprintf(&sys, "- %s：%s\n", layer.Layer, layer.Summary)
		}
	}
	if len(knowledgeSnippets) > 0 {
		sys.WriteString("\n参考知识库战法要点：\n")
		for _, sn := range knowledgeSnippets {
			sys.WriteString(sn)
		}
	}
	sys.WriteString(`
核心实战原则：
1. 宁缺毋滥，绝不硬推荐！如果大盘情绪偏弱、分歧混乱，或候选池里没有真正高盈亏比、主线共振且承接健康的标的，必须将 market_view.no_buy_mode 设为 true，不要为了凑数硬标 focus；最多只把最核心的 1~3 只标成 focus。
2. 对用户已持仓标的，必须严格遵守 A 股 T+1 规则：看清“今日可用手数”与“今日新买锁定手数”，给出明确的“持有条件 / 可用仓位止盈或做T提示(trim_signal) / 防守止损红线”，并点评今日已发生的加减仓操作点位是否追高。
3. 处于交易所「严重异动/重点监控」的股票禁止标为 focus。
4. 全程用新手也能 3 分钟看懂的清晰大白话，严禁编造任何未提供的价格或承诺盈利。

请严格只输出一个合法 JSON 对象，结构如下：
{
  "market_view": {
    "cycle_stage": "2-4字周期标签，如 启动/发酵/高潮/分化/退潮/冰点/震荡",
    "stance": "4-10字操作倾向，如 聚焦主线前排/轻仓低吸试错/控仓防守观望",
    "suggested_max_pct": 40,
    "action_boundary": "20-45字大白话今日行动红线（如：今日可做主线前排分歧，禁止追后排杂毛）",
    "summary": "60-120字第一人称大盘与情绪总评",
    "mainline_note": "40-90字主线题材阶段与持续性判断",
    "no_buy_mode": false,
    "no_buy_reason": "若 no_buy_mode 为 true，说明今天为什么建议空仓观望、不硬推新股",
    "avoid_warnings": ["1-2条今日盘面最容易坑人的陷阱警示"]
  },
  "stocks": [
    {
      "code": "6位股票代码",
      "verdict": "未持仓用 focus(重点新机会，宁缺毋滥最多3只) / watch(继续观察) / avoid(回避)；已持仓用 hold(持有观察) / reduce(警惕减仓) / avoid(破位防守)",
      "strategy_tag": "对应战法短标签，如 主线前排/分歧转一致/平台低吸/弱势回避",
      "thesis": "30-65字大白话讲清为什么选它（或当前持仓处境）与板块地位",
      "confirm_signal": "20-45字具体条件（未持仓：什么条件才算买点；已持仓：什么条件继续持有）",
      "trim_signal": "仅已持仓填写：20-45字结合今日可用仓位的止盈/减仓/做T提示；未持仓留空",
      "invalid_signal": "20-45字放弃或防守止损条件（未持仓不谈止损）",
      "risk_note": "15-35字最主要风险点"
    }
  ]
}
请覆盖输入中的全部自选股与候选股。`)

	var usr strings.Builder
	fmt.Fprintf(&usr, "采集时点：%s（%s · 交易日 %s）\n", report.CapturedAt, report.SessionState, report.TradeDate)
	if report.SessionGuide != nil {
		fmt.Fprintf(&usr, "当前看盘视角：%s（%s）\n", report.SessionGuide.PhaseLabel, report.SessionGuide.Headline)
	}
	if acc := report.Account; acc != nil && acc.TotalCapital > 0 {
		fmt.Fprintf(&usr, "用户账户：总资金 %.0f 元，当前持仓市值 %.0f 元（总仓位 %.1f%%），浮盈亏 %+.0f 元，持仓 %d 只\n",
			acc.TotalCapital, acc.TotalMarketValue, acc.TotalPositionPct, acc.TotalUnrealizedPnL, acc.HoldingCount)
	}
	if len(report.Indices) > 0 {
		var parts []string
		for _, idx := range report.Indices {
			parts = append(parts, fmt.Sprintf("%s %.2f(%+.2f%%, %.0f亿)", idx.Name, idx.Price, idx.PctChg, idx.AmountYi))
		}
		fmt.Fprintf(&usr, "大盘指数：%s\n", strings.Join(parts, "；"))
	}
	if b := report.Breadth; b != nil {
		fmt.Fprintf(&usr, "市场情绪：涨停 %d 家，炸板 %d 家（炸板率 %.1f%%），跌停 %d 家，最高 %d 连板，两市成交 %.0f 亿，高标：%s\n",
			b.LimitUpCount, b.BrokenBoardCount, b.BrokenRatePct, b.LimitDownCount, b.MaxConsecutive, b.TotalAmountYi, strings.Join(b.HighLeaders, "、"))
	}
	if lad := report.Ladder; lad != nil && len(lad.Tiers) > 0 {
		var parts []string
		for _, t := range lad.Tiers[:min(4, len(lad.Tiers))] {
			var names []string
			for _, st := range t.Stocks[:min(3, len(t.Stocks))] {
				names = append(names, st.Name)
			}
			parts = append(parts, fmt.Sprintf("%s(%d只:%s)", t.Label, t.Count, strings.Join(names, "/")))
		}
		fmt.Fprintf(&usr, "连板天梯：%s\n", strings.Join(parts, " | "))
	}
	if len(report.HotSectors) > 0 {
		var parts []string
		for _, sec := range report.HotSectors[:min(6, len(report.HotSectors))] {
			parts = append(parts, fmt.Sprintf("%s(%+.2f%%, 涨停%d, 主力%+.1f亿)", sec.Name, sec.PctChg, sec.LimitUpCount, sec.MainFlowYi))
		}
		fmt.Fprintf(&usr, "领涨主线板块：%s\n", strings.Join(parts, "；"))
	}

	writeCardLine := func(c CandidateCard) {
		holdLabel := "未持仓"
		if c.IsWatchlist {
			if c.Position != nil && c.Position.TotalShares > 0 {
				holdLabel = fmt.Sprintf("已持仓(共%d手/今日可用%d手/今日锁定%d手, 均价%.2f/摊薄%.2f, 占总资金%.1f%%, 浮盈%+.1f%%/%+.0f元)",
					c.Position.TotalLots, c.Position.AvailableLots, c.Position.LockedLots,
					c.Position.AvgCost, c.Position.DilutedCost, c.Position.PositionPct,
					c.Position.UnrealizedPct, c.Position.UnrealizedPnL)
			} else if c.WatchStatus == "holding" {
				holdLabel = fmt.Sprintf("已持仓(成本%.2f, 盈亏%+.1f%%)", c.CostPrice, c.ProfitPct)
			} else {
				holdLabel = "自选观察中"
			}
		}
		intraStr := ""
		if c.Intraday != nil {
			intraStr = fmt.Sprintf("均价偏离%+.2f%%/高点回撤%.1f%%", c.Intraday.AboveVWAPPct, c.Intraday.PullbackFromHighPct)
		}
		fmt.Fprintf(&usr, "- %s %s [%s | %s] 现价%.2f(%+.2f%%) 开盘%+.2f%% 换手%.1f%% 额%.1f亿(折算%.1f亿/5日量比%.2fx) 主力%+.0f万 板块:%s 5日%+.1f%% 评分%.1f %s 标签:%s",
			c.Code, c.Name, c.TrackName, holdLabel, c.Price, c.PctChg, c.OpenPct, c.Turnover, c.AmountYi, c.EstDailyAmtYi, c.EstVolRatio5D, c.MainFlowWan, c.SectorName, c.FiveDayPctChg, c.Score, intraStr, strings.Join(c.Tags, "/"))
		if c.Monitor != nil {
			fmt.Fprintf(&usr, " 【监管预警:%s】", c.Monitor.Label)
		}
		if c.Anomaly != nil {
			fmt.Fprintf(&usr, " 异动原因:%s", c.Anomaly.Content)
		}
		if c.Position != nil && len(c.Position.TodayTrades) > 0 {
			var tParts []string
			for _, tr := range c.Position.TodayTrades {
				sideCN := "买"
				if tr.Side == "sell" {
					sideCN = "卖"
				}
				tm := tr.TradeTime
				if len(tm) >= 19 {
					tm = tm[11:19]
				}
				tParts = append(tParts, fmt.Sprintf("%s %s%d手@%.2f", tm, sideCN, tr.Lots, tr.Price))
			}
			fmt.Fprintf(&usr, " 今日操作:%s", strings.Join(tParts, ";"))
		}
		if c.EntryNote != "" {
			fmt.Fprintf(&usr, " 用户备注:%s", c.EntryNote)
		}
		if len(c.DragonTiger) > 0 {
			fmt.Fprintf(&usr, " 龙虎榜:%s(%+.0f万)", c.DragonTiger[0].TradeDate, c.DragonTiger[0].NetBuyWan)
		}
		if len(c.News) > 0 {
			fmt.Fprintf(&usr, " 资讯:%s", c.News[0].Title)
		}
		usr.WriteByte('\n')
	}

	if len(report.Watchlist) > 0 {
		usr.WriteString("\n【用户自选/持仓区】\n")
		for _, c := range report.Watchlist {
			writeCardLine(c)
		}
	}
	if len(report.Candidates) > 0 {
		usr.WriteString("\n【客观初筛候选池】\n")
		for _, c := range report.Candidates {
			writeCardLine(c)
		}
	}
	return sys.String(), usr.String()
}

func applyFallbackEvaluation(master knowledge.Master, report *Report) {
	report.MarketView = buildHeuristicMarketView(master, report)
	for i := range report.Watchlist {
		report.Watchlist[i].Verdict = buildFallbackStockVerdict(report.Watchlist[i])
	}
	for i := range report.Candidates {
		report.Candidates[i].Verdict = buildFallbackStockVerdict(report.Candidates[i])
	}
}

func buildHeuristicMarketView(master knowledge.Master, report *Report) *MasterMarketView {
	stage := "震荡分化"
	stance := "聚焦前排，控仓不追高"
	summary := fmt.Sprintf("当前处于 %s 时段，已完成全市场客观扫描。", report.SessionState)
	if b := report.Breadth; b != nil {
		switch {
		case b.LimitUpCount >= 70 && b.BrokenRatePct < 25:
			stage = "情绪发酵"
			stance = "聚焦主线前排核心"
		case b.LimitUpCount >= 50 && b.BrokenRatePct >= 35:
			stage = "高潮分化"
			stance = "去弱留强，严防后排冲高回落"
		case b.LimitDownCount >= 20 || (b.LimitUpCount < 30 && b.BrokenRatePct >= 35):
			stage = "退潮防守"
			stance = "控仓防守，只看不盲目出手"
		case b.LimitUpCount < 25:
			stage = "情绪冰点"
			stance = "等待新周期主线试错信号"
		}
		summary = fmt.Sprintf("全市场涨停 %d 家、炸板 %d 家（炸板率 %.1f%%）、跌停 %d 家，最高 %d 连板，两市成交约 %.0f 亿；按「%s」体系先定周期再决定出不出手。",
			b.LimitUpCount, b.BrokenBoardCount, b.BrokenRatePct, b.LimitDownCount, b.MaxConsecutive, b.TotalAmountYi, master.Name)
	}
	maxPct, boundary := SuggestedMaxPositionByCycle(stage)
	mainline := "暂未形成单一绝对主线，关注轮动节奏。"
	if len(report.HotSectors) > 0 {
		top := report.HotSectors[:min(3, len(report.HotSectors))]
		var names []string
		for _, sec := range top {
			names = append(names, fmt.Sprintf("%s(%+.2f%%)", sec.Name, sec.PctChg))
		}
		mainline = "当前领涨方向集中在 " + strings.Join(names, "、") + "，重点看前排承接与板块涨停梯队是否延续。"
	}
	return &MasterMarketView{
		CycleStage:      stage,
		Stance:          stance,
		SuggestedMaxPct: maxPct,
		ActionBoundary:  boundary,
		Summary:         summary,
		MainlineNote:    mainline,
		AvoidWarnings:   BuildAvoidWarnings(report),
		Fallback:        true,
	}
}

func buildFallbackStockVerdict(c CandidateCard) *MasterVerdict {
	v := "watch"
	isHolding := c.WatchStatus == "holding" || (c.Position != nil && c.Position.TotalShares > 0)
	if isHolding {
		if c.Score >= 70 && (c.Intraday == nil || !c.Intraday.BrokenLimitUp) {
			v = "hold"
		} else if c.Score < 52 || (c.Intraday != nil && c.Intraday.BrokenLimitUp) || c.Monitor != nil {
			v = "reduce"
		} else {
			v = "hold"
		}
	} else {
		if c.Monitor != nil {
			v = "avoid"
		} else if c.Score >= 72 && (c.Intraday == nil || (!c.Intraday.BrokenLimitUp && c.Intraday.PullbackFromHighPct < 4.5)) {
			v = "focus"
		} else if c.Score < 52 || (c.Intraday != nil && c.Intraday.PullbackFromHighPct >= 4.5) {
			v = "avoid"
		}
	}
	confirm := "盘中站稳分时均价上方且板块前排维持强势，承接良性后再考虑跟随。"
	trim := ""
	invalid := "若板块退潮、分时持续跌破均价或放量滞涨，则直接放弃观察。"
	if isHolding {
		confirm = "维持分时均价上方且量价健康可继续按原逻辑持有跟踪。"
		if c.Position != nil {
			if c.Position.AvailableLots > 0 {
				trim = fmt.Sprintf("今日可用 %d 手：若冲高偏离均价过大且量能滞涨，可先逢高减半锁利或做倒 T。", c.Position.AvailableLots)
			} else if c.Position.LockedLots > 0 {
				trim = fmt.Sprintf("今日新买 %d 手处于 T+1 锁定状态不可卖出，重点观察尾盘承接决定明日竞价去留。", c.Position.LockedLots)
			}
		} else {
			trim = "若日内冲高滞涨或偏离分时均线过远，可利用可用仓位分批高抛锁定利润。"
		}
		invalid = "若有效跌破分时均线或昨日关键支撑且反抽无力，按纪律减仓防守、切忌逆势补仓。"
	}
	thesis := fmt.Sprintf("综合分 %.1f，位于「%s」赛道。", c.Score, c.TrackName)
	risk := "切勿脱离大盘情绪与板块持续性孤立追高。"
	if c.Monitor != nil {
		risk = fmt.Sprintf("当前处于交易所「%s」区间，波动加剧且存在监管降温风险。", c.Monitor.Label)
	}
	return &MasterVerdict{
		Verdict:       v,
		VerdictLabel:  verdictLabel(v),
		StrategyTag:   c.TrackName,
		Thesis:        thesis,
		ConfirmSignal: confirm,
		TrimSignal:    trim,
		InvalidSignal: invalid,
		RiskNote:      risk,
	}
}

func normalizeVerdict(v string) string {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "focus", "重点观察":
		return "focus"
	case "hold", "持有观察":
		return "hold"
	case "reduce", "警惕减仓":
		return "reduce"
	case "avoid", "回避", "破位防守":
		return "avoid"
	default:
		return "watch"
	}
}

func verdictLabel(v string) string {
	switch v {
	case "focus":
		return "重点观察"
	case "hold":
		return "持有观察"
	case "reduce":
		return "警惕减仓"
	case "avoid":
		return "谨慎回避"
	default:
		return "待确认"
	}
}

func buildMarketSnapshotRow(r *Report, totalMS int64) tsstore.MarketSnapshotRow {
	row := tsstore.MarketSnapshotRow{
		RunID:        r.RunID,
		TradeDate:    r.TradeDate,
		CapturedAt:   r.CapturedAt,
		SessionState: r.SessionState,
		MasterID:     r.MasterID,
		Mode:         r.Mode,
		TotalMS:      totalMS,
	}
	for _, idx := range r.Indices {
		switch idx.Code {
		case "000001":
			row.SHPct = idx.PctChg
		case "399001":
			row.SZPct = idx.PctChg
		case "399006":
			row.CYBPct = idx.PctChg
		}
	}
	if b := r.Breadth; b != nil {
		row.TotalAmountYi = b.TotalAmountYi
		row.LimitUpCount = b.LimitUpCount
		row.BrokenCount = b.BrokenBoardCount
		row.LimitDownCnt = b.LimitDownCount
		row.BrokenRatePct = b.BrokenRatePct
		row.MaxLBC = b.MaxConsecutive
	}
	return row
}

func buildCandidateRows(r *Report) []tsstore.CandidateSnapshotRow {
	rows := make([]tsstore.CandidateSnapshotRow, 0, len(r.Watchlist)+len(r.Candidates))
	appendCard := func(c CandidateCard) {
		v := ""
		if c.Verdict != nil {
			v = c.Verdict.Verdict
		}
		rows = append(rows, tsstore.CandidateSnapshotRow{
			RunID:       r.RunID,
			TradeDate:   r.TradeDate,
			CapturedAt:  r.CapturedAt,
			MasterID:    r.MasterID,
			Code:        c.Code,
			Name:        c.Name,
			TrackID:     c.TrackID,
			IsWatchlist: c.IsWatchlist,
			Price:       c.Price,
			PctChg:      c.PctChg,
			EstVolRatio: c.EstVolRatio5D,
			Turnover:    c.Turnover,
			AmountYi:    c.AmountYi,
			MainFlowWan: c.MainFlowWan,
			Score:       c.Score,
			Verdict:     v,
		})
	}
	for _, c := range r.Watchlist {
		appendCard(c)
	}
	for _, c := range r.Candidates {
		appendCard(c)
	}
	return rows
}

func isCleanUTF8Name(name string) bool {
	name = strings.TrimSpace(name)
	return name != "" && utf8.ValidString(name) && !strings.ContainsRune(name, '\uFFFD')
}

// saveMasterEvalCache 将最新一次大师重评定调与个股剧本按“大师+交易日”写入内存缓存，供后续 5s/10s/30s 快刷继承。
func (s *Service) saveMasterEvalCache(masterID string, report *Report) {
	if report == nil || report.MarketView == nil || report.MarketView.Fallback || report.TradeDate == "" {
		return
	}
	mvCopy := *report.MarketView
	verdicts := make(map[string]*MasterVerdict, len(report.Watchlist)+len(report.Candidates))
	for _, c := range report.Watchlist {
		if c.Verdict != nil {
			cp := *c.Verdict
			verdicts[c.Code] = &cp
		}
	}
	for _, c := range report.Candidates {
		if c.Verdict != nil {
			cp := *c.Verdict
			verdicts[c.Code] = &cp
		}
	}
	key := masterID + "|" + report.TradeDate
	s.aiMu.Lock()
	if s.aiCache == nil {
		s.aiCache = map[string]cachedAIEval{}
	}
	s.aiCache[key] = cachedAIEval{
		marketView: &mvCopy,
		verdicts:   verdicts,
	}
	s.aiMu.Unlock()
}

// applyCachedOrHeuristicEval 在快刷模式下优先继承同交易日最近一次大师重评，未命中时为持仓与候选补齐离线规则剧本。
func (s *Service) applyCachedOrHeuristicEval(ctx context.Context, master knowledge.Master, report *Report) {
	if report == nil {
		return
	}
	key := master.ID + "|" + report.TradeDate
	s.aiMu.Lock()
	cached, ok := s.aiCache[key]
	s.aiMu.Unlock()

	// 服务刚重启内存尚空时，尝试从 SQLite 最近快照恢复同交易日的大师点评。
	if !ok && s.RadarStore != nil && report.TradeDate != "" {
		if rec, err := s.RadarStore.LatestRadarReport(ctx, master.ID); err == nil && rec.TradeDate == report.TradeDate && rec.ReportJSON != "" {
			var prev Report
			if json.Unmarshal([]byte(rec.ReportJSON), &prev) == nil && prev.MarketView != nil && !prev.MarketView.Fallback {
				if prev.MarketView.EvaluatedAt == "" {
					prev.MarketView.EvaluatedAt = prev.CapturedAt
				}
				s.saveMasterEvalCache(master.ID, &prev)
				s.aiMu.Lock()
				cached, ok = s.aiCache[key]
				s.aiMu.Unlock()
			}
		}
	}

	if ok && cached.marketView != nil {
		mvCopy := *cached.marketView
		report.MarketView = &mvCopy
		for i := range report.Watchlist {
			if v, hit := cached.verdicts[report.Watchlist[i].Code]; hit && v != nil {
				cp := *v
				report.Watchlist[i].Verdict = &cp
			}
		}
		for i := range report.Candidates {
			if v, hit := cached.verdicts[report.Candidates[i].Code]; hit && v != nil {
				cp := *v
				report.Candidates[i].Verdict = &cp
			}
		}
	}
}

// Tick 执行 5s/10s 极速报价与分时跳动刷新（走腾讯免费批量报价与分时，0 扶摇配额、0 Token，约 200~350ms 完成）。
func (s *Service) Tick(ctx context.Context, req RefreshRequest) (*Report, error) {
	started := time.Now()
	if req.RequestID != "" {
		ctx = utils.WithRequestID(ctx, req.RequestID)
	}
	master := s.Masters.Resolve(req.MasterID)
	now := s.shanghaiNow()
	today := now.Format("2006-01-02")

	// 1：加载当日最近一次完整快照作为骨架；若当日尚未扫描过则自动回退执行一次标准快刷。
	var base Report
	if s.RadarStore != nil {
		if rec, err := s.RadarStore.LatestRadarReport(ctx, master.ID); err == nil && rec.ReportJSON != "" {
			_ = json.Unmarshal([]byte(rec.ReportJSON), &base)
		}
	}
	if base.RunID == "" || (base.TradeDate != "" && base.TradeDate != today &&
		(beforeRegularTrading(now) || market.SessionState(now) != "盘后收盘")) || (len(base.Watchlist) == 0 && len(base.Candidates) == 0) {
		return s.Refresh(ctx, RefreshRequest{
			RequestID:   req.RequestID,
			MasterID:    master.ID,
			Mode:        "fast",
			SessionMode: req.SessionMode,
		}, nil)
	}

	// 2：收集需刷新实时价格的全部股票代码，以及需刷新分钟分时的重点股票（全部持仓自选 + 精选焦点）。
	codeSet := map[string]bool{}
	var allCodes []string
	addCode := func(code string) {
		if code != "" && !codeSet[code] {
			codeSet[code] = true
			allCodes = append(allCodes, code)
		}
	}
	sparkSet := map[string]bool{}
	for _, c := range base.Watchlist {
		addCode(c.Code)
		sparkSet[c.Code] = true
	}
	for _, fc := range base.FocusCodes {
		sparkSet[fc] = true
	}
	for _, c := range base.Candidates {
		addCode(c.Code)
	}

	var (
		wg          sync.WaitGroup
		indices     []market.IndexQuote
		quotes      map[string]market.PoolStock
		intraByCode = map[string]*market.IntradaySummary{}
		sparkByCode = map[string][]SparkPoint{}
		intraMu     sync.Mutex
	)

	// 3：并行拉取四大指数、批量实时报价与重点标的分时（全部走腾讯免费源，0 扶摇额度消耗）。
	wg.Add(2)
	go func() {
		defer wg.Done()
		if list, _, err := s.MarketClient.FetchTencentIndicesQuick(ctx); err == nil && len(list) > 0 {
			indices = list
		}
	}()
	go func() {
		defer wg.Done()
		if qm, err := s.MarketClient.FetchTencentBatchQuotesQuick(ctx, allCodes); err == nil {
			quotes = qm
		}
	}()

	var sparkTargets []CandidateCard
	for _, c := range base.Watchlist {
		if sparkSet[c.Code] {
			sparkTargets = append(sparkTargets, c)
			delete(sparkSet, c.Code)
		}
	}
	for _, c := range base.Candidates {
		if sparkSet[c.Code] && len(sparkTargets) < 10 {
			sparkTargets = append(sparkTargets, c)
			delete(sparkSet, c.Code)
		}
	}
	if len(sparkTargets) > 0 && !beforeRegularTrading(now) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _ = utils.RunBatch(
				ctx,
				utils.BatchOptions{Name: "radar_tick_intraday", Workers: min(6, len(sparkTargets)), Quiet: true},
				sparkTargets,
				func(c CandidateCard, _ int) string { return c.Code },
				func(taskCtx context.Context, c CandidateCard) (struct{}, error) {
					info := market.StockInfo{Code: c.Code, Market: c.Market, Name: c.Name}
					sum, pts, err := s.MarketClient.FetchIntradaySeriesForDate(taskCtx, info, c.PrevClose, c.OpenPct, base.TradeDate)
					if err == nil && sum != nil {
						sp := SampleSparkline(pts, defaultSparkMaxPoints)
						intraMu.Lock()
						intraByCode[c.Code] = sum
						if len(sp) > 0 {
							sparkByCode[c.Code] = sp
						}
						intraMu.Unlock()
					}
					return struct{}{}, err
				},
			)
		}()
	}
	wg.Wait()

	// 4：回填最新报价、分时、T+1 持仓盈亏与账户总览。
	progress := TradingDayProgress(now)
	applyQuote := func(c *CandidateCard) {
		if q, ok := quotes[c.Code]; ok && q.Price > 0 {
			c.Price = q.Price
			if q.PrevClose > 0 {
				c.PrevClose = q.PrevClose
			}
			c.PctChg = q.PctChg
			c.OpenPct = q.OpenPct
			c.OpenPrice = q.Open
			if q.Turnover > 0 {
				c.Turnover = q.Turnover
			}
			if q.AmountYi > 0 {
				c.AmountYi = q.AmountYi
				c.EstDailyAmtYi = EstimateDailyAmountYi(q.AmountYi, progress)
			}
		}
		if sum, ok := intraByCode[c.Code]; ok {
			c.Intraday = sum
		}
		if sp, ok := sparkByCode[c.Code]; ok {
			c.Sparkline = sp
		}
	}

	var accountProfile market.AccountProfile
	tradesByCode := map[string][]market.PositionTrade{}
	if s.Portfolio != nil {
		accountProfile, _ = s.Portfolio.GetAccountProfile(ctx)
		if trs, err := s.Portfolio.ListPositionTrades(ctx, ""); err == nil {
			for _, tr := range trs {
				tradesByCode[tr.Code] = append(tradesByCode[tr.Code], tr)
			}
		}
	}

	for i := range base.Watchlist {
		applyQuote(&base.Watchlist[i])
		c := &base.Watchlist[i]
		prev := c.PrevClose
		if prev <= 0 && c.Price > 0 && c.PctChg != -100 {
			prev = round2(c.Price / (1 + c.PctChg/100))
		}
		if pos := market.ComputePositionSummary(c.Code, tradesByCode[c.Code], base.TradeDate, c.Price, prev, accountProfile); pos != nil {
			c.Position = pos
			if pos.TotalShares > 0 {
				c.WatchStatus = "holding"
				c.CostPrice = pos.DilutedCost
				c.ProfitPct = pos.TotalPnLPct
			} else {
				c.WatchStatus = "watching"
				c.CostPrice = 0
				c.ProfitPct = 0
			}
		}
	}
	for i := range base.Candidates {
		applyQuote(&base.Candidates[i])
	}
	if len(indices) > 0 {
		base.Indices = indices
		if base.Breadth != nil {
			var totalYi float64
			for _, idx := range indices {
				if idx.Code == "000001" || idx.Code == "399001" {
					totalYi += idx.AmountYi
				}
			}
			if totalYi > 0 {
				base.Breadth.TotalAmountYi = round2(totalYi)
			}
		}
	}

	badges := s.PoolBadges(ctx)
	applyPoolBadges(base.Watchlist, badges)
	applyPoolBadges(base.Candidates, badges)
	base.CapturedAt = now.Format("2006-01-02 15:04:05")
	base.PrepareLiveIntraday(now)
	base.SessionState = market.SessionState(now)
	base.SessionGuide = BuildSessionGuide(req.SessionMode, now)
	s.applyCachedOrHeuristicEval(ctx, master, &base)
	suggestedMax := 40.0
	if base.MarketView != nil && base.MarketView.SuggestedMaxPct > 0 {
		suggestedMax = base.MarketView.SuggestedMaxPct
	}
	base.Account = ComputeAccountOverview(accountProfile, base.Watchlist, suggestedMax)
	base.Timing.TotalMS = time.Since(started).Milliseconds()
	base.APIMetrics = s.MarketClient.Metrics().Snapshot()

	if s.RadarStore != nil {
		if raw, err := json.Marshal(&base); err == nil {
			_ = s.RadarStore.SaveRadarReport(ctx, knowledge.RadarReportRecord{
				ID:           base.RunID,
				MasterID:     master.ID,
				TradeDate:    base.TradeDate,
				SessionState: base.SessionState,
				Mode:         base.Mode,
				CapturedAt:   base.CapturedAt,
				ReportJSON:   string(raw),
				CreatedNS:    time.Now().UnixNano(),
			})
		}
	}
	return &base, nil
}
