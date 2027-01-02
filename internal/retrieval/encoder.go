package retrieval

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"sync"
	"time"
)

// Encoder 串行复用一个离线编码器，超时或协议错误后重新启动。
type Encoder struct {
	DataDir string         // 语料与向量发布目录路径
	mu      sync.Mutex     // 串行化访问子进程的互斥锁
	cmd     *exec.Cmd      // 后台运行的 Python Jina 编码子进程
	input   io.WriteCloser // 向子进程发送查询词的标准输入管道
	output  *json.Decoder  // 读取子进程返回候选 ID 列表的标准输出解码器
}

func (e *Encoder) start() error {
	python := os.Getenv("STOCK_DOJO_PYTHON")
	if python == "" {
		python = ".agents.work/tasks/model-eval/venv/bin/python"
	}
	cmd := exec.Command(python, "-B", "evaluation/semantic.py", "serve")
	if e.DataDir != "" {
		cmd.Args = append(cmd.Args, "--data", e.DataDir)
	}
	cmd.Stderr = os.Stderr
	input, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		input.Close()
		return err
	}
	if err = cmd.Start(); err != nil {
		input.Close()
		out.Close()
		return err
	}
	e.cmd = cmd
	e.input = input
	e.output = json.NewDecoder(out)
	return nil
}
func (e *Encoder) stop() {
	if e.cmd != nil {
		e.input.Close()
		_ = e.cmd.Process.Kill()
		_ = e.cmd.Wait()
		e.cmd = nil
	}
}

// Close 终止编码器并回收子进程。
func (e *Encoder) Close() {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.stop()
}

// Query 在单次超时预算内返回前 30 个语义匹配。并发占用时调用方回退全文检索。
func (e *Encoder) Query(ctx context.Context, q string) ([]string, error) {
	if !e.mu.TryLock() {
		return nil, fmt.Errorf("编码器忙")
	}
	defer e.mu.Unlock()
	if e.cmd == nil {
		if err := e.start(); err != nil {
			return nil, err
		}
	}
	ctx, cancel := context.WithTimeout(ctx, 40*time.Second)
	defer cancel()
	proc := e.cmd.Process
	stop := context.AfterFunc(ctx, func() { _ = proc.Kill() })
	var ids []string
	err := json.NewEncoder(e.input).Encode(q)
	if err == nil {
		err = e.output.Decode(&ids)
	}
	if !stop() || err != nil || len(ids) == 0 || len(ids) > 30 {
		e.stop()
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("向量查询失败 %v", err)
	}
	return ids, nil
}
