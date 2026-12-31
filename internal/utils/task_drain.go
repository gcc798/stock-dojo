package utils

import "sync"

// TaskDrain 记录有超时或受取消控制的在途工作，资源关闭前停止接单并等待完成。
type TaskDrain struct {
	mu       sync.Mutex
	stopping bool
	active   sync.WaitGroup
}

// Begin 在关闭前登记任务；成功后调用方必须调用返回的完成函数一次。
func (d *TaskDrain) Begin() (done func(), ok bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.stopping {
		return nil, false
	}
	d.active.Add(1)
	return d.active.Done, true
}

// StopAndWait 拒绝新任务，并等待此前登记的工作释放资源。
func (d *TaskDrain) StopAndWait() {
	d.mu.Lock()
	d.stopping = true
	d.mu.Unlock()
	d.active.Wait()
}
