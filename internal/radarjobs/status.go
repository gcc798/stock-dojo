package radarjobs

import (
	"stock-dojo/internal/market"
	"stock-dojo/internal/radar"
)

// DashboardStatus 表示全局后台与指定大师的最新读取状态。
type DashboardStatus struct {
	Enabled         bool       `json:"enabled"`
	Calendar        string     `json:"calendar,omitempty"`
	LastError       string     `json:"last_error,omitempty"`
	Stale           bool       `json:"stale"`
	Active          *jobStatus `json:"active,omitempty"`
	LastCollectedAt string     `json:"last_collected_at,omitempty"`
	LastReviewedAt  string     `json:"last_reviewed_at,omitempty"`
}

type jobStatus struct {
	ID       uint64 `json:"id"`
	MasterID string `json:"master_id"`
}

// Status 返回当前任务、交易日历及最近错误，并标记交易时段内的过期快照。
func (m *Manager) Status(masterID string, report *radar.Report) DashboardStatus {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := market.ShanghaiNow()
	status := DashboardStatus{Enabled: m.config.Enabled, Calendar: m.calendar, LastError: m.lastError[masterID]}
	if report != nil {
		status.LastCollectedAt = report.CapturedAt
		if report.MarketView != nil && !report.MarketView.Fallback {
			status.LastReviewedAt = report.MarketView.EvaluatedAt
		}
	}
	if report != nil && inSession(now.Format("15:04")) {
		status.Stale = !m.currentReport(report, now)
	}
	if m.active != nil {
		status.Active = &jobStatus{ID: m.active.id, MasterID: m.active.masterID}
	}
	return status
}

// PollIntervalMS 返回浏览器只读查询间隔，单位为毫秒。
func (m *Manager) PollIntervalMS() int {
	return m.config.PollIntervalSeconds * 1000
}
