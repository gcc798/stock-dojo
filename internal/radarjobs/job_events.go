package radarjobs

import (
	"context"
	"encoding/json"
	"log/slog"
	"sync"
)

// Event 是一次不可变的进度或报告消息，可向晚加入的请求重放。
type Event struct {
	Kind string
	JSON json.RawMessage
}

// Job 是由服务持有的刷新任务，浏览器只订阅结果。
type Job struct {
	id            uint64
	masterID      string
	wantReview    bool
	wantCollect   bool
	reviewDecided bool // 由 Manager.mu 保护，决定是否还能接受本轮定时合并。
	forceCollect  bool // 定时采集并入仅重评的任务时，仍须采集当轮行情。
	done          bool
	mu            sync.Mutex
	events        []Event
	changed       chan struct{}
	finished      chan struct{}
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

// finish 唤醒等待最终事件的订阅者。
func (j *Job) finish() {
	j.mu.Lock()
	j.done = true
	close(j.changed)
	j.mu.Unlock()
}
