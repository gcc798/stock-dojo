package tsstore

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestLLMTraceLifecycleAndAggregation(t *testing.T) {
	ctx := context.Background()
	st, err := Open(ctx, ":memory:")
	if err != nil {
		t.Fatalf("打开内存 DuckDB 失败: %v", err)
	}
	defer st.Close()

	now := time.Now()
	oldTime := now.AddDate(0, 0, -40)

	// 1：写入同一会话的 2 轮对话 + 1 次大师重评 + 1 次后台压缩（历史时间）。
	err = st.SaveLLMTrace(ctx, LLMTrace{
		TraceID:         "tr-chat-1",
		ReqID:           "r-001",
		Scene:           "chat",
		MasterID:        "laiquyouxin",
		ChatID:          "chat-qmx",
		ChatTitle:       "启明星辰/002439-实战",
		StockCode:       "002439",
		StockName:       "启明星辰",
		SourceScene:     "radar_card",
		Provider:        "deepseek",
		Model:           "deepseek-chat",
		Thinking:        true,
		Skills:          []string{"short_term_combat"},
		Tools:           []string{"get_my_portfolio", "search_knowledge"},
		LLMStepCnt:      2,
		ToolCallCnt:     2,
		TTFTMS:          620,
		TotalMS:         3200,
		CacheHitTokens:  4000,
		CacheMissTokens: 1000,
		OutputTokens:    800,
		Status:          "ok",
		InputPreview:    "启明星辰今天涨停明天怎么处理？",
		OutputPreview:   "目前2连板且封单稳固...",
		CreatedNS:       now.Add(-2 * time.Minute).UnixNano(),
	}, []LLMObservation{
		{Seq: 1, Kind: "context", Name: "技能与实盘上下文", DurationMS: 12, OutputText: "持仓2手"},
		{Seq: 2, Kind: "llm", Name: "LLM Step 1", Model: "deepseek-chat", Thinking: true, StartedOffsetMS: 15, DurationMS: 1100, TTFTMS: 620, CacheHitTokens: 2000, CacheMissTokens: 600, OutputTokens: 200, FinishReason: "tool_calls", InputText: "messages json", ReasoningText: "先查流水", OutputText: ""},
		{Seq: 3, Kind: "tool", Name: "get_my_portfolio", StartedOffsetMS: 1120, DurationMS: 45, InputText: `{"code":"002439"}`, OutputText: strings.Repeat("x", MaxObservationBytes+100)},
		{Seq: 4, Kind: "llm", Name: "LLM Step 2", Model: "deepseek-chat", Thinking: true, StartedOffsetMS: 1170, DurationMS: 2000, CacheHitTokens: 2000, CacheMissTokens: 400, OutputTokens: 600, FinishReason: "stop", OutputText: "最终回答"},
	})
	if err != nil {
		t.Fatalf("写入 tr-chat-1 失败: %v", err)
	}

	err = st.SaveLLMTrace(ctx, LLMTrace{
		TraceID:         "tr-chat-2",
		ReqID:           "r-002",
		Scene:           "chat",
		MasterID:        "laiquyouxin",
		ChatID:          "chat-qmx",
		ChatTitle:       "启明星辰/002439-实战",
		StockCode:       "002439",
		StockName:       "启明星辰",
		Provider:        "deepseek",
		Model:           "deepseek-chat",
		Skills:          []string{"short_term_combat"},
		Tools:           []string{"fetch_stock_snapshot"},
		LLMStepCnt:      1,
		ToolCallCnt:     1,
		TTFTMS:          480,
		TotalMS:         1800,
		CacheHitTokens:  5000,
		CacheMissTokens: 500,
		OutputTokens:    400,
		Status:          "fallback",
		ErrorMsg:        "upstream timeout",
		InputPreview:    "顺便对比一下长虹美菱",
		OutputPreview:   "降级回答",
		CreatedNS:       now.Add(-1 * time.Minute).UnixNano(),
	}, nil)
	if err != nil {
		t.Fatalf("写入 tr-chat-2 失败: %v", err)
	}

	err = st.SaveLLMTrace(ctx, LLMTrace{
		TraceID:         "tr-radar-1",
		ReqID:           "r-003",
		Scene:           "radar_ai",
		MasterID:        "laiquyouxin",
		ChatTitle:       "情绪分歧 · 2 只精选",
		Provider:        "deepseek",
		Model:           "deepseek-chat",
		LLMStepCnt:      1,
		TotalMS:         5400,
		CacheHitTokens:  3000,
		CacheMissTokens: 2000,
		OutputTokens:    1200,
		Status:          "ok",
		CreatedNS:       now.UnixNano(),
	}, []LLMObservation{
		{Seq: 1, Kind: "knowledge", Name: "战法知识库预检", DurationMS: 0, OutputText: "缓存命中"},
		{Seq: 2, Kind: "llm", Name: "大师重评 JSON 推理", Model: "deepseek-chat", DurationMS: 5400, OutputText: `{"cycle":"分歧"}`},
	})
	if err != nil {
		t.Fatalf("写入 tr-radar-1 失败: %v", err)
	}

	err = st.SaveLLMTrace(ctx, LLMTrace{
		TraceID:         "tr-compact-old",
		ReqID:           "r-000",
		Scene:           "compact",
		MasterID:        "laiquyouxin",
		ChatID:          "chat-old",
		ChatTitle:       "旧会话压缩",
		Provider:        "deepseek",
		Model:           "deepseek-chat",
		LLMStepCnt:      1,
		TotalMS:         900,
		CacheMissTokens: 1000,
		OutputTokens:    200,
		Status:          "ok",
		CreatedNS:       oldTime.UnixNano(),
	}, nil)
	if err != nil {
		t.Fatalf("写入 tr-compact-old 失败: %v", err)
	}

	// 2：验证人工复盘反馈更新与详情读取（含截断标记）。
	if err := st.UpdateLLMTraceFeedback(ctx, "tr-chat-1", -1, "漏了分时均价分析"); err != nil {
		t.Fatalf("更新反馈失败: %v", err)
	}
	detail, ok, err := st.GetLLMTraceDetail(ctx, "tr-chat-1")
	if err != nil || !ok {
		t.Fatalf("读取详情失败: ok=%v err=%v", ok, err)
	}
	if detail.Trace.Rating != -1 || detail.Trace.ReviewNote != "漏了分时均价分析" {
		t.Fatalf("反馈未生效: %+v", detail.Trace)
	}
	if len(detail.Observations) != 4 || !detail.Observations[2].Truncated {
		t.Fatalf("期望 4 条节点且第 3 条被截断，实际 len=%d truncated=%v", len(detail.Observations), detail.Observations[2].Truncated)
	}

	// 3：验证按会话聚合。
	sessions, err := st.ListLLMChatSessions(ctx, LLMTraceFilter{Days: 7})
	if err != nil {
		t.Fatalf("聚合会话失败: %v", err)
	}
	if len(sessions) != 1 || sessions[0].TurnCount != 2 || sessions[0].ErrorCount != 1 || sessions[0].DownCount != 1 {
		t.Fatalf("会话聚合结果不符: %+v", sessions)
	}

	// 4：验证大盘统计 KPI。
	stats, err := st.GetLLMStats(ctx, 7, "laiquyouxin")
	if err != nil {
		t.Fatalf("统计 KPI 失败: %v", err)
	}
	if stats.TotalTraces != 3 || stats.ChatSessionCnt != 1 || stats.RadarAICount != 1 || stats.TodayTraces != 3 {
		t.Fatalf("KPI 统计不符: %+v", stats)
	}

	if err := st.UpdateLLMTraceFeedback(ctx, "not-exists", 1, "无效"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("更新不存在的追踪应返回 sql.ErrNoRows，实际 %v", err)
	}
	// 5：验证手动清理 30 天前数据仅清理 tr-compact-old。
	deleted, err := st.CleanupLLMTraces(ctx, 30, "")
	if err != nil {
		t.Fatalf("手动清理失败: %v", err)
	}
	if deleted != 1 {
		t.Fatalf("期望清理 1 条过期记录，实际 %d", deleted)
	}
	allTraces, err := st.ListLLMTraces(ctx, LLMTraceFilter{Days: 0})
	if err != nil || len(allTraces) != 3 {
		t.Fatalf("清理后应剩余 3 条，实际 len=%d err=%v", len(allTraces), err)
	}
}

func TestClosePersistsAcceptedAsyncTrace(t *testing.T) {
	path := filepath.Join(t.TempDir(), "traces.duckdb")
	st, err := Open(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	st.SaveLLMTraceAsync(LLMTrace{TraceID: "tr-close", Scene: "chat", MasterID: "demo", Status: "ok"}, nil)
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	store, err := Open(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	detail, ok, err := store.GetLLMTraceDetail(t.Context(), "tr-close")
	if err != nil || !ok || detail.Trace.TraceID != "tr-close" {
		t.Fatalf("关闭前提交的追踪未保存: ok=%t err=%v", ok, err)
	}
}
