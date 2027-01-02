package radar

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"stock-dojo/internal/infra"
	"stock-dojo/internal/knowledge"
	"stock-dojo/internal/market"
	"stock-dojo/internal/portfolio"
)

// ModelCoolingDown 判断给定时点是否处于模型熔断冷却期。
func (s *Service) ModelCoolingDown(at time.Time) bool {
	return s.ModelBreaker != nil && at.Before(s.ModelBreaker.OpenUntil())
}

// Review 根据已有客观快照执行研判，不重复采集行情。调用方独占传入的报告。
func (s *Service) Review(ctx context.Context, report *Report, emit func(StreamEvent)) error {
	master := s.Masters.Resolve(report.MasterID)
	report.Mode = "ai"
	if !s.ModelCoolingDown(time.Now()) {
		s.enrichReviewContext(ctx, report)
	}
	var account portfolio.AccountProfile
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
	results, _ := infra.RunBatch(auxCtx, infra.BatchOptions{Name: "radar_review_context", Workers: wave2Workers}, targets,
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
func (s *Service) reviewReport(ctx context.Context, master knowledge.Master, profile Profile, report *Report, accountProfile portfolio.AccountProfile, emit func(StreamEvent)) {
	emit(StreamEvent{Kind: "status", Stage: "ai", Label: fmt.Sprintf("「%s」正在结合思想体系研判大盘、持仓剧本与新机会…", master.Name)})
	report.ExternalEvidence = nil
	report.ExternalVersions = nil
	if s.External != nil {
		if snapshot, err := s.External.Snapshot(ctx); err == nil {
			sectors := make([]string, 0, 6)
			for _, sector := range report.HotSectors[:min(len(report.HotSectors), 6)] {
				sectors = append(sectors, sector.Name)
			}
			for _, ev := range snapshot.EvidenceAt(s.shanghaiNow(), sectors) {
				report.ExternalEvidence = append(report.ExternalEvidence, market.ExternalEvidence{
					Kind:   ev.Kind,
					ID:     ev.ID,
					Source: "jin10",
					Text:   ev.Text,
					At:     ev.At,
					URL:    ev.URL,
				})
			}
			if len(report.ExternalEvidence) > 0 {
				report.ExternalVersions = snapshot.Captured
			}
		}
	}
	// 无金十配置或金十快照为空时，自动降级使用财联社免费电报与 Yahoo 外围 5 指标补充外部证据。
	if len(report.ExternalEvidence) == 0 && s.MarketClient != nil {
		fallbackCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		if items, _, err := s.MarketClient.FetchCLSTelegraph(fallbackCtx, 3); err == nil {
			for idx, it := range items {
				if idx >= 3 {
					break
				}
				at, _ := time.ParseInLocation("2006-01-02 15:04:05", it.PublishedAt, s.shanghaiNow().Location())
				text := strings.TrimSpace(it.Title)
				if text == "" {
					text = strings.TrimSpace(it.Content)
				}
				if text != "" {
					report.ExternalEvidence = append(report.ExternalEvidence, market.ExternalEvidence{
						Kind:   "快讯",
						ID:     fmt.Sprintf("cls-%d", idx+1),
						Source: "cls",
						Text:   "[财联社] " + text,
						At:     at,
					})
				}
			}
		}
		if macros, _, err := s.MarketClient.FetchYahooMacroFallback(fallbackCtx); err == nil && len(macros) > 0 {
			parts := make([]string, 0, len(macros))
			for _, m := range macros {
				parts = append(parts, fmt.Sprintf("%s %.2f(%+.2f%%)", m.Name, m.Price, m.PctChg))
			}
			report.ExternalEvidence = append(report.ExternalEvidence, market.ExternalEvidence{
				Kind:   "报价",
				ID:     "yahoo-macro",
				Source: "yahoo",
				Text:   "[外围参考] " + strings.Join(parts, "；"),
				At:     s.shanghaiNow(),
			})
		}
		cancel()
	}
	aiStart := time.Now()
	aiCtx, aiCancel := context.WithTimeout(ctx, aiJudgeTimeout)
	s.runMasterEvaluation(aiCtx, master, profile, report)
	aiCancel()
	// 先执行交易时段与数据质量护栏并生成选股解释分层，再筛选精选集合。
	ApplyDecisionGuardrails(report)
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

	s.recordReviewedVerdicts(ctx, report)
	if s.TSStore != nil {
		if signals := BuildDecisionSignals(report, ""); len(signals) > 0 {
			_ = s.TSStore.SaveDecisionSignals(ctx, signals)
		}
	}
}
