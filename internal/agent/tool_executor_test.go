package agent

import (
	"context"
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"stock-dojo/internal/retrieval"
)

func TestModelToolsUseExposedStepWhitelist(t *testing.T) {
	reg := NewToolRegistry()
	state := NewRunState(Request{})
	reg.Register(&stubTool{name: "load_skill", run: func(_ context.Context, _ json.RawMessage, state *RunState) (ToolResult, error) {
		state.UnlockTools([]string{"get_stock_quote"})
		return ToolResult{Content: "已加载"}, nil
	}})
	reg.Register(&stubTool{name: "get_stock_quote", run: func(context.Context, json.RawMessage, *RunState) (ToolResult, error) {
		return ToolResult{Content: "报价结果"}, nil
	}})
	rt := &Runtime{Tools: reg}
	calls := []retrieval.ToolCall{{Name: "load_skill"}, {Name: "get_stock_quote"}}
	out, _ := rt.executeModelTools(t.Context(), calls, []string{"load_skill"}, state, nil)
	if out[0] != "已加载" || !strings.Contains(out[1], "当前步骤未开放") ||
		!slices.Equal(state.ToolTrace, []string{"load_skill"}) {
		t.Fatalf("本步允许的调用和回执顺序不符: %v, %v", out, state.ToolTrace)
	}
	out, _ = rt.executeModelTools(t.Context(), calls[1:], state.UnlockedToolsSnapshot(), state, nil)
	if out[0] != "报价结果" || !slices.Equal(state.ToolTrace, []string{"load_skill", "get_stock_quote"}) {
		t.Fatalf("下一步未使用已解锁的工具: %v, %v", out, state.ToolTrace)
	}
	out, _ = rt.executeModelTools(t.Context(), calls[1:], nil, state, nil)
	if !strings.Contains(out[0], "当前步骤未开放") || len(state.ToolTrace) != 2 {
		t.Fatalf("空的本步白名单不应执行已注册工具: %v, %v", out, state.ToolTrace)
	}
}

func TestModelQueriesAreBoundedAndWritesKeepOrder(t *testing.T) {
	reg := NewToolRegistry()
	var active, peak, finished atomic.Int32
	started := make(chan struct{}, maxConcurrentReads+1)
	release := make(chan struct{})
	defer func() {
		select {
		case <-release:
		default:
			close(release)
		}
	}()
	reg.Register(&stubTool{name: "read", run: func(ctx context.Context, args json.RawMessage, _ *RunState) (ToolResult, error) {
		live := active.Add(1)
		for {
			old := peak.Load()
			if live <= old || peak.CompareAndSwap(old, live) {
				break
			}
		}
		started <- struct{}{}
		select {
		case <-ctx.Done():
			return ToolResult{}, ctx.Err()
		case <-release:
		}
		active.Add(-1)
		finished.Add(1)
		return ToolResult{Content: string(args)}, nil
	}})
	reg.Register(&stubTool{name: "save_user_memory", run: func(_ context.Context, args json.RawMessage, _ *RunState) (ToolResult, error) {
		if active.Load() != 0 || finished.Load() != maxConcurrentReads+1 {
			t.Error("写入在同批查询仍在运行时开始")
		}
		return ToolResult{Content: string(args)}, nil
	}})
	calls := make([]retrieval.ToolCall, 0, maxConcurrentReads+3)
	var want []string
	for i := range maxConcurrentReads + 3 {
		name := "read"
		if i >= maxConcurrentReads+1 {
			name = "save_user_memory"
		}
		args := strconv.Itoa(i)
		calls = append(calls, retrieval.ToolCall{Name: name, Arguments: args})
		want = append(want, args)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	output := make(chan []string, 1)
	go func() {
		rt := &Runtime{Tools: reg}
		res, _ := rt.executeModelTools(ctx, calls, []string{"read", "save_user_memory"}, NewRunState(Request{}), nil)
		output <- res
	}()
	for range maxConcurrentReads {
		select {
		case <-started:
		case <-ctx.Done():
			t.Fatal("查询未按并发额度启动")
		}
	}
	close(release)
	select {
	case got := <-output:
		if peak.Load() != maxConcurrentReads || !slices.Equal(got, want) {
			t.Fatalf("并发峰值或回执顺序异常: peak=%d results=%v", peak.Load(), got)
		}
	case <-ctx.Done():
		t.Fatal("工具批次未按时完成")
	}
}

func TestToolDedupRespectsRealtimeAndCachePolicy(t *testing.T) {
	if w := toolDedupWindow("search_knowledge", `{"query":"竞价"}`); w != singleRunDedupWindow {
		t.Fatalf("静态知识检索应使用单轮去重窗口: %v", w)
	}
	if w := toolDedupWindow("get_stock_quote", `{"code":"300059"}`); w != quoteDedupWindow {
		t.Fatalf("个股报价应使用 15s 复用窗口: %v", w)
	}
	if w := toolDedupWindow("get_external_market", `{"mode":"get_quote","input":"XAUUSD"}`); w != quoteDedupWindow {
		t.Fatalf("跨市场报价应使用 15s 复用窗口: %v", w)
	}
	if w := toolDedupWindow("get_external_market", `{"mode":"list_flash"}`); w != externalQueryDedupWindow {
		t.Fatalf("金十快讯应使用 90s 复用窗口: %v", w)
	}
	if w := toolDedupWindow("save_user_memory", `{"content":"偏好低吸"}`); w != 0 {
		t.Fatalf("写操作不应启用参数去重: %v", w)
	}

	reg := NewToolRegistry()
	var searchCount, writeCount int
	reg.Register(&stubTool{name: "search_knowledge", run: func(context.Context, json.RawMessage, *RunState) (ToolResult, error) {
		searchCount++
		return ToolResult{Content: "检索结果"}, nil
	}})
	reg.Register(&stubTool{name: "save_user_memory", run: func(context.Context, json.RawMessage, *RunState) (ToolResult, error) {
		writeCount++
		return ToolResult{Content: "已保存"}, nil
	}})

	rt := &Runtime{Tools: reg}
	state := NewRunState(Request{})
	allowed := []string{"search_knowledge", "save_user_memory"}

	out1, np1 := rt.executeModelTools(t.Context(), []retrieval.ToolCall{
		{Name: "search_knowledge", Arguments: `{"query":"竞价","limit":3}`},
	}, allowed, state, nil)
	if np1 || out1[0] != "检索结果" || searchCount != 1 {
		t.Fatalf("首次知识检索异常: out=%v np=%t count=%d", out1, np1, searchCount)
	}
	// JSON 键序不同但语义相同，应命中单轮去重且标记无进展。
	out2, np2 := rt.executeModelTools(t.Context(), []retrieval.ToolCall{
		{Name: "search_knowledge", Arguments: `{"limit":3, "query":"竞价"}`},
	}, allowed, state, nil)
	if !np2 || !strings.Contains(out2[0], "勿重复调用") || searchCount != 1 {
		t.Fatalf("窗口内重复检索应被去重短路: out=%v np=%t count=%d", out2, np2, searchCount)
	}
	// 写操作不受参数去重拦截，连续两次都应执行。
	for range 2 {
		_, _ = rt.executeModelTools(t.Context(), []retrieval.ToolCall{
			{Name: "save_user_memory", Arguments: `{"content":"偏好低吸"}`},
		}, allowed, state, nil)
	}
	if writeCount != 2 {
		t.Fatalf("写操作不应被去重拦截: writeCount=%d", writeCount)
	}
}
