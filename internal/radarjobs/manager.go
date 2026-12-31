package radarjobs

import (
	"context"
	"sync"
	"time"

	"stock-dojo/internal/radar"
)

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

type scheduledAdmission string

const (
	scheduledStarted scheduledAdmission = "started"
	scheduledMerged  scheduledAdmission = "merged"
	scheduledBusy    scheduledAdmission = "busy"
	scheduledStopped scheduledAdmission = "stopped"
)

// submitScheduled 只接收仍能合并的请求，忙时由调度器在当前有效窗口重试。
func (m *Manager) submitScheduled(req radar.RefreshRequest, collect bool) scheduledAdmission {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.ctx.Err() != nil {
		return scheduledStopped
	}
	if m.active != nil {
		if m.active.masterID == req.MasterID && !m.active.reviewDecided {
			m.active.wantReview = m.active.wantReview || req.Mode == "ai"
			m.active.wantCollect = m.active.wantCollect || collect
			m.active.forceCollect = m.active.forceCollect || collect
			return scheduledMerged
		}
		return scheduledBusy
	}
	m.startLocked(req, collect, true)
	return scheduledStarted
}

// startLocked 在持有管理器互斥时注册并启动任务。
func (m *Manager) startLocked(req radar.RefreshRequest, collect, scheduled bool) *Job {
	m.nextID++
	job := &Job{id: m.nextID, masterID: req.MasterID, wantReview: req.Mode == "ai", wantCollect: collect, changed: make(chan struct{}), finished: make(chan struct{})}
	m.active = job
	go m.run(job, req, collect, scheduled)
	return job
}
