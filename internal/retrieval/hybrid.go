// Package retrieval 融合本机语义和关键词结果并提供独立的课程回答和摘录路径。
package retrieval

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"gpjjv2/internal/lesson"
)

// Encoder 串行复用一个离线编码器，超时或协议错误后重新启动。
type Encoder struct {
	mu     sync.Mutex
	cmd    *exec.Cmd
	input  io.WriteCloser
	output *json.Decoder
}

func (e *Encoder) start() error {
	python := os.Getenv("GPJJ_PYTHON")
	if python == "" {
		python = ".agents.work/tasks/model-eval/venv/bin/python"
	}
	cmd := exec.Command(python, "-B", "evaluation/semantic.py", "serve")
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
func (e *Encoder) Close() { e.mu.Lock(); defer e.mu.Unlock(); e.stop() }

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

// Fuse 按倒数排名融合，精确词命中第一条至少排在第二位。
func Fuse(lexical, dense []string) []string {
	scores := map[string]float64{}
	for _, list := range [][]string{lexical, dense} {
		for i, id := range list {
			scores[id] += 1 / float64(11+i)
		}
	}
	ids := make([]string, 0, len(scores))
	for id := range scores {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool {
		a, b := ids[i], ids[j]
		if scores[a] == scores[b] {
			return a < b
		}
		return scores[a] > scores[b]
	})
	if len(lexical) > 0 {
		if i := slices.Index(ids, lexical[0]); i > 1 {
			copy(ids[2:i+1], ids[1:i])
			ids[1] = lexical[0]
		}
	}
	return ids
}

// Search 同一请求仅使用当前索引中存在的原段，编码不可用时返回关键词结果。
func Search(ctx context.Context, db lesson.Repository, encoder *Encoder, q string) ([]lesson.Source, string, error) {
	rows, err := db.Search(ctx, q)
	if err != nil {
		return nil, "", err
	}
	var lexical []string
	for _, r := range rows {
		lexical = append(lexical, r.ID)
	}
	dense, err := encoder.Query(ctx, q)
	if err != nil {
		return rows[:min(3, len(rows))], "语义检索暂不可用，已使用关键词检索。", ctx.Err()
	}
	ids := Fuse(lexical, dense)
	var results []lesson.Source
	for _, id := range ids[:min(len(ids), 6)] {
		r, err := db.Lookup(ctx, id)
		if err != nil {
			return nil, "", err
		}
		results = append(results, r)
	}
	// 在六条排名之外补充首段紧邻的上下文，不跨课程和缺号。
	if len(results) > 0 {
		uid, number, _ := strings.Cut(results[0].ID, ":")
		n, err := strconv.Atoi(number)
		if err != nil {
			return nil, "", err
		}
		for _, offset := range []int{-1, 1} {
			if n+offset < 0 {
				continue
			}
			key := uid + ":" + strconv.Itoa(n+offset)
			if slices.Contains(ids[:min(len(ids), 6)], key) {
				continue
			}
			row, err := db.Lookup(ctx, key)
			if errors.Is(err, lesson.ErrMissing) {
				continue
			}
			if err != nil {
				return nil, "", err
			}
			results = append(results, row)
		}
	}
	return results, "本地混合检索（含相邻原段）", nil
}
