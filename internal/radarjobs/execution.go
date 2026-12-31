package radarjobs

import (
	"context"
	"log/slog"
	"time"

	"stock-dojo/internal/market"
	"stock-dojo/internal/radar"
	"stock-dojo/internal/utils"
)

// jobTimeout 采集和重评共享的单个后台任务时限
const jobTimeout = 120 * time.Second

// run 先发布客观版本，再按合并请求决定是否复用该版本执行研判。
func (m *Manager) run(job *Job, req radar.RefreshRequest, collect, scheduled bool) {
	ctx, cancel := context.WithTimeout(utils.WithRequestID(m.ctx, req.RequestID), jobTimeout)
	defer cancel()
	job.emit("status", map[string]any{"job_id": job.id, "stage": "started", "label": "后台任务已开始"})
	emit := func(ev radar.StreamEvent) {
		if ev.Kind == "status" {
			job.emit("status", map[string]string{"stage": ev.Stage, "label": ev.Label})
		}
	}
	var report *radar.Report
	var err error
	if !collect {
		report = m.freshReport(ctx, req.MasterID)
	}
	m.mu.Lock()
	if job.forceCollect || report == nil && (job.wantCollect || !scheduled || job.wantReview && inSession(market.ShanghaiNow().Format("15:04"))) {
		requireCurrent := scheduled || job.forceCollect
		m.mu.Unlock()
		req.Mode = "fast"
		req.RequireCurrent = requireCurrent
		report, err = m.svc.Refresh(ctx, req, emit)
		m.mu.Lock()
	}
	job.reviewDecided = true
	if report != nil && err == nil {
		job.emit("objective", report)
		now := market.ShanghaiNow()
		reviewDue := scheduled && report.Mode == "fast" && m.config.ReviewOnNewCandidates && req.MasterID == m.config.MasterID &&
			m.currentReport(report, now) && m.newCandidates(report, now)
		modelAvailable := !m.svc.ModelCoolingDown(now)
		if (job.wantReview && (!scheduled || m.currentReport(report, now))) || reviewDue {
			if !scheduled || modelAvailable {
				m.mu.Unlock()
				err = m.svc.Review(ctx, report, emit)
				m.mu.Lock()
				if req.MasterID == m.config.MasterID {
					m.reviewAt = now
					if err == nil && report.MarketView != nil && !report.MarketView.Fallback {
						m.candidateDate = report.TradeDate
						m.reviewedCodes = radar.ReviewCandidateCodes(report)
					}
				}
			}
		}
	}
	m.finishLocked(job, report, err)
	m.mu.Unlock()
}

// finishLocked 发布最终任务状态并释放唯一活动任务。调用方持有管理器锁。
func (m *Manager) finishLocked(job *Job, report *radar.Report, err error) {
	switch {
	case err != nil:
		slog.Warn("看板后台任务失败", "job_id", job.id, "master_id", job.masterID, "error", err)
		m.lastError[job.masterID] = "最近一次刷新失败，显示上次成功快照"
		job.emit("error", map[string]string{"error": "看板刷新失败，请稍后重试。"})
	case report != nil:
		delete(m.lastError, job.masterID)
		job.emit("done", report)
	default:
		m.lastError[job.masterID] = "重评等待当日有效行情"
		job.emit("error", map[string]string{"error": "暂无有效行情快照"})
	}
	job.finish()
	m.active = nil
	close(job.finished)
}
