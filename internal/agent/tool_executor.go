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
	// singleRunDedupWindow 静态或本地已发布快照类工具的单轮去重窗口（覆盖整轮对话）
	singleRunDedupWindow = time.Hour
	// quoteDedupWindow 共享个股报价与跨市场报价的复用窗口，与行情层 15 秒缓存口径对齐
	quoteDedupWindow = 15 * time.Second
	// externalQueryDedupWindow 金十按需快讯/资讯/日历的复用窗口，与 jin10.Service 的 90 秒缓存口径对齐
	externalQueryDedupWindow = 90 * time.Second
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
// 返回每个调用对应的回执文本，以及本步是否全部未产生有效新进展（失败、去重命中或空结果）。
func (rt *Runtime) executeModelTools(ctx context.Context, calls []retrieval.ToolCall, allowed []string, state *RunState, recorder *TraceRecorder) ([]string, bool) {
	out := make([]string, len(calls))
	noProgress := make([]bool, len(calls))
	execute := func(i int) {
		call := calls[i]
		if !slices.Contains(allowed, call.Name) {
			err := errors.New("当前步骤未开放该工具")
			out[i] = toolError(call.Name, err)
			noProgress[i] = true
			recorder.RecordToolCall(call.Name, time.Now(), call.Arguments, out[i], err)
			return
		}
		if window := toolDedupWindow(call.Name, call.Arguments); window > 0 {
			key := canonicalToolCallKey(call.Name, call.Arguments)
			if state.CheckAndRecordToolCall(key, window, time.Now()) {
				out[i] = fmt.Sprintf("工具 %s 本轮刚以相同参数查询过（仍在数据复用窗口内，结果未变），请直接使用前文已获取的证据，勿重复调用。", call.Name)
				noProgress[i] = true
				slog.Info("跳过窗口内重复工具调用", "req_id", reqIDOf(state), "tool", call.Name, "args", compactArgs(call.Arguments))
				recorder.RecordToolCall(call.Name, time.Now(), call.Arguments, out[i], nil)
				return
			}
		}
		result, err := rt.executeTool(ctx, call, state, recorder)
		if err != nil {
			out[i] = toolError(call.Name, err)
			noProgress[i] = true
			return
		}
		out[i] = result.Content
		noProgress[i] = result.NoProgress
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
	allNoProgress := len(calls) > 0
	for _, np := range noProgress {
		if !np {
			allNoProgress = false
			break
		}
	}
	return out, allNoProgress
}

// toolDedupWindow 按工具的数据实时性与底层缓存策略返回单轮内重复调用的去重窗口。
// 返回 0 表示高频变化或有副作用的工具，不做参数去重熔断。
func toolDedupWindow(name, rawArgs string) time.Duration {
	switch name {
	case "search_knowledge", "list_knowledge_topics", "load_skill",
		"get_radar_snapshot", "get_three_day_pool", "get_my_portfolio", "resolve_stock":
		return singleRunDedupWindow
	case "get_stock_quote", "fetch_stock_snapshot":
		return quoteDedupWindow
	case "get_external_market":
		var args struct {
			Mode string `json:"mode"`
		}
		if err := json.Unmarshal([]byte(rawArgs), &args); err == nil && args.Mode == "get_quote" {
			return quoteDedupWindow
		}
		return externalQueryDedupWindow
	default:
		// 写操作（如 save_user_memory）或未声明缓存口径的实时工具不做去重拦截。
		return 0
	}
}

// canonicalToolCallKey 将工具名与 JSON 参数规范化为稳定的去重键，屏蔽键序与空白差异。
func canonicalToolCallKey(name, rawArgs string) string {
	trimmed := strings.TrimSpace(rawArgs)
	if trimmed == "" {
		return name + ":{}"
	}
	var parsed any
	if err := json.Unmarshal([]byte(trimmed), &parsed); err != nil {
		return name + ":" + trimmed
	}
	normalized, err := json.Marshal(parsed)
	if err != nil {
		return name + ":" + trimmed
	}
	return name + ":" + string(normalized)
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
