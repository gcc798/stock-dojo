package radarjobs

import (
	"context"
	"encoding/json"
	"log/slog"
	"slices"
	"sync"
	"time"

	"stock-dojo/internal/market"
	"stock-dojo/internal/radar"
	"stock-dojo/internal/utils"
)

const jobTimeout = 120 * time.Second

// Event 是一次不可变的进度或报告消息，可向晚加入的请求重放。
type Event struct {
	Kind string
	JSON json.RawMessage
}

// Job 是由服务持有的刷新任务，浏览器只订阅结果。
type Job struct {
	id          uint64
	masterID    string
	wantReview  bool
	wantCollect bool
	done        bool
	mu          sync.Mutex
	events      []Event
	changed     chan struct{}
	finished    chan struct{}
}

// Manager 串行运行看板任务，并将兼容的手动和定时请求合并。
type Manager struct {
	ctx           context.Context
	cancel        context.CancelFunc
	svc           *radar.Service
	mu            sync.Mutex
	active        *Job
	nextID        uint64
	config        Config
	lastError     map[string]string
	calendar      string
	candidateDate string
	reviewedCodes []string
	reviewAt      time.Time
}

// DashboardStatus 表示全局后台与指定大师的最新读取状态。
type DashboardStatus struct {
	Enabled   bool       `json:"enabled"`
	Calendar  string     `json:"calendar,omitempty"`
	LastError string     `json:"last_error,omitempty"`
	Stale     bool       `json:"stale"`
	Active    *jobStatus `json:"active,omitempty"`
}

type jobStatus struct {
	ID       uint64 `json:"id"`
	MasterID string `json:"master_id"`
}

// New 为任务创建独立于 HTTP 请求的生命周期。
func New(ctx context.Context, svc *radar.Service, config Config) *Manager {
	ctx, cancel := context.WithCancel(ctx)
	return &Manager{ctx: ctx, cancel: cancel, svc: svc, config: config, lastError: make(map[string]string)}
}

// Close 取消后台任务并等待全部写入结束。
func (m *Manager) Close() {
	m.cancel()
	m.mu.Lock()
	job := m.active
	m.mu.Unlock()
	if job != nil {
		<-job.finished
	}
}

// Status 返回当前任务、交易日历及最近错误，并标记交易时段内的过期快照。
func (m *Manager) Status(masterID string, report *radar.Report) DashboardStatus {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := market.ShanghaiNow()
	status := DashboardStatus{Enabled: m.config.Enabled, Calendar: m.calendar, LastError: m.lastError[masterID]}
	if report != nil && inSession(now.Format("15:04")) {
		status.Stale = !m.currentReport(report, now)
	}
	if m.active != nil {
		status.Active = &jobStatus{ID: m.active.id, MasterID: m.active.masterID}
	}
	return status
}

// Submit 加入同一大师的任务，或等待另一位大师的任务释放行情入口。
func (m *Manager) Submit(ctx context.Context, req radar.RefreshRequest) (*Job, error) {
	for {
		m.mu.Lock()
		if err := m.ctx.Err(); err != nil {
			m.mu.Unlock()
			return nil, err
		}
		if err := ctx.Err(); err != nil {
			m.mu.Unlock()
			return nil, err
		}
		if m.active == nil {
			job := m.startLocked(req, req.Mode != "ai", false)
			m.mu.Unlock()
			return job, nil
		}
		job := m.active
		if job.masterID == req.MasterID {
			job.wantReview = job.wantReview || req.Mode == "ai"
			job.wantCollect = job.wantCollect || req.Mode != "ai"
			m.mu.Unlock()
			return job, nil
		}
		m.mu.Unlock()
		select {
		case <-job.finished:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

// PollIntervalMS 返回浏览器只读查询间隔，单位为毫秒。
func (m *Manager) PollIntervalMS() int {
	return m.config.PollIntervalSeconds * 1000
}

// submitScheduled 跳过与其他大师重叠的时点，避免排队执行过期任务。
func (m *Manager) submitScheduled(req radar.RefreshRequest, collect bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.ctx.Err() != nil {
		return
	}
	if m.active != nil {
		if m.active.masterID == req.MasterID {
			m.active.wantReview = m.active.wantReview || req.Mode == "ai"
			m.active.wantCollect = m.active.wantCollect || collect
		}
		return
	}
	m.startLocked(req, collect, true)
}

// startLocked 在持有管理器互斥时注册并启动任务。
func (m *Manager) startLocked(req radar.RefreshRequest, collect, scheduled bool) *Job {
	m.nextID++
	job := &Job{id: m.nextID, masterID: req.MasterID, wantReview: req.Mode == "ai", wantCollect: collect, changed: make(chan struct{}), finished: make(chan struct{})}
	m.active = job
	go m.run(job, req, collect, scheduled)
	return job
}

// Stream 重放已产生的消息并等待后续消息，取消订阅不会取消采集。
func (j *Job) Stream(ctx context.Context, send func(Event)) {
	var offset int
	for {
		j.mu.Lock()
		events := append([]Event(nil), j.events[offset:]...)
		offset = len(j.events)
		changed, done := j.changed, j.done
		j.mu.Unlock()
		for _, event := range events {
			if ctx.Err() != nil {
				return
			}
			send(event)
		}
		if done {
			return
		}
		select {
		case <-changed:
		case <-ctx.Done():
			return
		}
	}
}

func (j *Job) emit(kind string, value any) {
	raw, err := json.Marshal(value)
	if err != nil {
		slog.Warn("编码看板任务消息失败", "job_id", j.id, "error", err)
		return
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	j.events = append(j.events, Event{Kind: kind, JSON: raw})
	close(j.changed)
	j.changed = make(chan struct{})
}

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
	if report == nil && (job.wantCollect || !scheduled) {
		m.mu.Unlock()
		req.Mode = "fast"
		req.RequireCurrent = scheduled
		report, err = m.svc.Refresh(ctx, req, emit)
		m.mu.Lock()
	}
	if report != nil && err == nil {
		job.emit("objective", report)
		now := market.ShanghaiNow()
		reviewDue := scheduled && report.Mode == "fast" && m.config.ReviewOnNewCandidates && req.MasterID == m.config.MasterID &&
			m.currentReport(report, now) && m.newCandidates(report, now)
		modelAvailable := m.svc.ModelBreaker == nil || !now.Before(m.svc.ModelBreaker.OpenUntil())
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
	job.mu.Lock()
	job.done = true
	close(job.changed)
	job.mu.Unlock()
	m.active = nil
	close(job.finished)
	m.mu.Unlock()
}

// freshReport 仅返回当日有效且时间未过期的客观版本。
func (m *Manager) freshReport(ctx context.Context, masterID string) *radar.Report {
	if m.svc.RadarStore == nil {
		return nil
	}
	rec, err := m.svc.RadarStore.LatestRadarReport(ctx, masterID)
	if err != nil {
		return nil
	}
	var report radar.Report
	if json.Unmarshal([]byte(rec.ReportJSON), &report) != nil || report.RunID == "" || report.MasterID != masterID ||
		!m.currentReport(&report, market.ShanghaiNow()) {
		return nil
	}
	return &report
}

func (m *Manager) currentReport(report *radar.Report, now time.Time) bool {
	captured, err := time.ParseInLocation("2006-01-02 15:04:05", report.CapturedAt, now.Location())
	return err == nil && report.TradeDate == now.Format(time.DateOnly) && !now.Before(captured) &&
		now.Sub(captured) <= time.Duration(m.config.SnapshotMaxAgeSeconds)*time.Second &&
		report.Breadth != nil && report.Breadth.TradeDate == report.TradeDate && len(report.Indices) > 0 &&
		(!inSession(now.Format("15:04")) || report.SessionState == "盘中实时")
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
