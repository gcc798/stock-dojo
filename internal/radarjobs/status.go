package radarjobs

import (
	"stock-dojo/internal/market"
	"stock-dojo/internal/radar"
)

// DashboardStatus 表示全局后台与指定大师的最新读取状态。
type DashboardStatus struct {
	Enabled         bool       `json:"enabled"`                     // 后台任务是否启用
	Calendar        string     `json:"calendar,omitempty"`          // 交易日确认异常时的提示
	LastError       string     `json:"last_error,omitempty"`        // 该大师最近一次执行的失败提示
	Stale           bool       `json:"stale"`                       // 盘中已发布快照是否超过复用条件
	CatchupRunning  bool       `json:"catchup_running,omitempty"`   // 是否正在执行启动或休眠唤醒的有界补录
	LastCatchupDate string     `json:"last_catchup_date,omitempty"` // 最近一次有界补录对齐的目标交易日
	Active          *jobStatus `json:"active,omitempty"`            // 当前活动任务标识
	LastCollectedAt string     `json:"last_collected_at,omitempty"` // 已发布报告中对应的客观采集时刻
	LastReviewedAt  string     `json:"last_reviewed_at,omitempty"`  // 最近可见的非兜底重评时刻
}

type jobStatus struct {
	ID       uint64 `json:"id"`        // 供前端关联刷新的任务编号
	MasterID string `json:"master_id"` // 正在处理的大师标识
}

// Status 返回当前任务、交易日历及最近错误，并标记交易时段内的过期快照。
func (m *Manager) Status(masterID string, report *radar.Report) DashboardStatus {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := market.ShanghaiNow()
	status := DashboardStatus{
		Enabled:         m.config.Enabled,
		Calendar:        m.calendar,
		LastError:       m.lastError[masterID],
		CatchupRunning:  m.catchupRunning,
		LastCatchupDate: m.lastCatchupDate,
	}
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
