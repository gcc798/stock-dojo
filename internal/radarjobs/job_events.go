package radarjobs

import (
	"context"
	"encoding/json"
	"log/slog"
	"sync"
)

// Event 是一次不可变的进度或报告消息，可向晚加入的请求重放。
type Event struct {
	Kind string          // SSE阶段或终态事件名
	JSON json.RawMessage // 已编码且可供重复发送的事件载荷
}

// Job 是由服务持有的刷新任务，浏览器只订阅结果。
type Job struct {
	id            uint64        // 当前进程中的任务编号
	masterID      string        // 任务绑定的大师
	wantReview    bool          // 已合并请求是否包含重评
	wantCollect   bool          // 已合并请求是否包含采集
	reviewDecided bool          // 由 Manager.mu 保护，决定是否还能接受本轮定时合并。
	forceCollect  bool          // 定时采集并入仅重评的任务时，仍须采集当轮行情。
	done          bool          // 终态事件是否已写入
	mu            sync.Mutex    // 保护流式事件缓冲与订阅通知
	events        []Event       // 供新订阅者重放的事件缓冲
	changed       chan struct{} // 有新事件或终态时关闭的通知通道
	finished      chan struct{} // 任务和状态收尾完成后关闭的通道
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
