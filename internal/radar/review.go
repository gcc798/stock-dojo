package radar

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"stock-dojo/internal/knowledge"
	"stock-dojo/internal/market"
	"stock-dojo/internal/utils"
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
	if s.External != nil {
		report.ExternalEvidence = nil
		report.ExternalVersions = nil
		if snapshot, err := s.External.Snapshot(ctx); err == nil {
			sectors := make([]string, 0, 6)
			for _, sector := range report.HotSectors[:min(len(report.HotSectors), 6)] {
				sectors = append(sectors, sector.Name)
			}
			report.ExternalEvidence = snapshot.EvidenceAt(s.shanghaiNow(), sectors)
			if len(report.ExternalEvidence) > 0 {
				report.ExternalVersions = snapshot.Captured
			}
		}
	}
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

	s.recordReviewedVerdicts(ctx, report)
}
