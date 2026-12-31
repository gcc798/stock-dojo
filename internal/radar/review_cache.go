package radar

import (
	"context"
	"encoding/json"

	"stock-dojo/internal/knowledge"
)

type cachedAIEval struct {
	marketView *MasterMarketView         // 可供同日快刷复用的市场研判
	verdicts   map[string]*MasterVerdict // 按证券代码复用的个股研判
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
