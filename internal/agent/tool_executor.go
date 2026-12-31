package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"golang.org/x/sync/errgroup"

	"stock-dojo/internal/retrieval"
)

const (
	// maxConcurrentReads 同轮只读工具的最大并发数
	maxConcurrentReads = 4
	// maxLogArgRunes 工具参数日志的最大字符数
	maxLogArgRunes = 90
)

// executeTool 统一执行已经获准的工具，供模型循环、确定性计划和兜底复用。
func (rt *Runtime) executeTool(ctx context.Context, call retrieval.ToolCall, state *RunState, recorder *TraceRecorder) (ToolResult, error) {
	started := time.Now()
	var result ToolResult
	err := ctx.Err()
	if err == nil {
		result, err = rt.Tools.Execute(ctx, call.Name, json.RawMessage(call.Arguments), state)
	}
	elapsed := fmt.Sprintf("%dms", time.Since(started).Milliseconds())
	if err != nil {
		slog.Warn("工具执行失败", "req_id", reqIDOf(state), "tool", call.Name, "duration", elapsed, "args", compactArgs(call.Arguments), "error", err)
		recorder.RecordToolCall(call.Name, started, call.Arguments, toolError(call.Name, err), err)
		return result, err
	}
	slog.Info("工具执行完成", "req_id", reqIDOf(state), "tool", call.Name, "duration", elapsed, "args", compactArgs(call.Arguments), "result_chars", utf8.RuneCountInString(result.Content))
	recorder.RecordToolCall(call.Name, started, call.Arguments, result.Content, nil)
	return result, nil
}

// executeModelTools 执行本步已公开的工具。连续只读请求有界并发，写入或技能修改构成顺序边界。
func (rt *Runtime) executeModelTools(ctx context.Context, calls []retrieval.ToolCall, allowed []string, state *RunState, recorder *TraceRecorder) []string {
	out := make([]string, len(calls))
	execute := func(i int) {
		call := calls[i]
		if !slices.Contains(allowed, call.Name) {
			err := errors.New("当前步骤未开放该工具")
			out[i] = toolError(call.Name, err)
			recorder.RecordToolCall(call.Name, time.Now(), call.Arguments, out[i], err)
			return
		}
		result, err := rt.executeTool(ctx, call, state, recorder)
		if err != nil {
			out[i] = toolError(call.Name, err)
			return
		}
		out[i] = result.Content
	}
	for start := 0; start < len(calls); {
		if changesToolState(calls[start].Name) {
			execute(start)
			start++
			continue
		}
		var reads errgroup.Group
		reads.SetLimit(maxConcurrentReads)
		for start < len(calls) && !changesToolState(calls[start].Name) {
			i := start
			reads.Go(func() error {
				execute(i)
				return nil
			})
			start++
		}
		_ = reads.Wait() // 单项失败已经转换成同位置的工具回执。
	}
	return out
}

func changesToolState(name string) bool {
	switch name {
	case "save_user_memory", "load_skill", "resolve_stock":
		return true
	default:
		return false
	}
}

func toolError(name string, err error) string {
	return fmt.Sprintf("工具 %s 执行失败：%v", name, err)
}

func compactArgs(raw string) string {
	s := strings.Join(strings.Fields(strings.TrimSpace(raw)), " ")
	runes := []rune(s)
	if len(runes) <= maxLogArgRunes {
		return s
	}
	return string(runes[:maxLogArgRunes]) + "…"
}

func reqIDOf(state *RunState) string {
	if state == nil {
		return ""
	}
	return state.RequestID
}
