package radarjobs

import (
	"context"
	"slices"
	"time"

	"stock-dojo/internal/market"
	"stock-dojo/internal/radar"
)

// freshReport 仅返回当日有效且时间未过期的客观版本。
func (m *Manager) freshReport(ctx context.Context, masterID string) *radar.Report {
	report, err := m.svc.LatestReport(ctx, masterID)
	if err != nil || report.RunID == "" || report.MasterID != masterID ||
		!m.currentReport(report, market.ShanghaiNow()) {
		return nil
	}
	return report
}

func (m *Manager) currentReport(report *radar.Report, now time.Time) bool {
	maxAge := time.Duration(m.config.SnapshotMaxAgeSeconds) * time.Second
	return report.IsCurrent(now, maxAge, inSession(now.Format("15:04")))
}

// newCandidates 比较最近成功研判的预筛集合，冷却期间允许变化自然合并。
func (m *Manager) newCandidates(report *radar.Report, now time.Time) bool {
	if !inSession(now.Format("15:04")) {
		return false
	}
	if m.candidateDate != report.TradeDate {
		m.candidateDate = report.TradeDate
		m.reviewedCodes = nil
		if report.MarketView != nil && !report.MarketView.Fallback {
			t, err := time.ParseInLocation("2006-01-02 15:04:05", report.MarketView.EvaluatedAt, now.Location())
			if err == nil && t.After(m.reviewAt) {
				m.reviewAt = t
			}
		}
	}
	if now.Sub(m.reviewAt) < time.Duration(m.config.ReviewCooldownSeconds)*time.Second {
		return false
	}
	return slices.ContainsFunc(radar.ReviewCandidateCodes(report), func(code string) bool {
		return !slices.Contains(m.reviewedCodes, code)
	})
}
