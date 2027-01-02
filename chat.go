package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"stock-dojo/internal/agent"
	"stock-dojo/internal/knowledge"
	"stock-dojo/internal/market"
	"stock-dojo/internal/retrieval"
	"stock-dojo/internal/tsstore"
	"stock-dojo/internal/utils"
)

// 对话执行预算与日志摘要截断常量。
const (
	chatTimeout          = 150 * time.Second // 单轮多步 Agent 工具调用与流式回答的端到端超时上限
	questionPreviewRunes = 50                // 终端日志中打印用户提问摘要的最大字符数
)

func previewText(text string, limit int) string {
	cleaned := strings.Join(strings.Fields(strings.TrimSpace(text)), " ")
	runes := []rune(cleaned)
	if len(runes) <= limit {
		return cleaned
	}
	return string(runes[:limit]) + "…"
}

// chatStore 同时提供知识检索、会话持久化、用户长期记忆与本地股票静态码表存储能力。
type chatStore interface {
	knowledge.Repository
	knowledge.HistoryStore
	knowledge.MemoryStore
	market.RegistryStore
}

// loadSessionContext 从数据库加载会话并确定绑定大师，按“热窗口 + 滚动摘要”装配本轮上下文，同时读取跨大师共享的长期记忆。
func loadSessionContext(ctx context.Context, deps serverDeps, reqID string, req askRequest) (string, agent.SessionContext, []knowledge.MemoryItem) {
	var stored knowledge.Chat
	if req.ChatID != "" && deps.Store != nil {
		chat, err := deps.Store.GetChat(ctx, req.ChatID)
		if err != nil {
			if !errors.Is(err, knowledge.ErrMissing) {
				slog.Warn("读取会话历史失败", "req_id", reqID, "chat_id", req.ChatID, "error", err)
			}
		} else {
			stored = chat
		}
	}
	// 既有会话始终锁定其绑定的大师，防止同会话中途人格串台；新会话按请求指定的 master_id 解析。
	masterID := strings.TrimSpace(req.MasterID)
	if stored.MasterID != "" {
		masterID = stored.MasterID
	}
	if deps.Masters != nil {
		masterID = deps.Masters.Resolve(masterID).ID
	} else if masterID == "" {
		masterID = knowledge.DefaultMasterID
	}

	var session agent.SessionContext
	if deps.ContextMgr != nil {
		session = deps.ContextMgr.PrepareSession(ctx, reqID, stored, req.History, req.Previous)
	} else {
		session = agent.SessionContext{RecentHistory: req.History, PreviousTopic: req.Previous}
	}

	var memories []knowledge.MemoryItem
	if deps.Store != nil {
		list, err := deps.Store.ListMemories(ctx)
		if err != nil {
			slog.Warn("读取长期记忆失败", "req_id", reqID, "error", err)
		} else {
			memories = list
		}
	}
	return masterID, session, memories
}

// persistTurn 将已完成的单轮问答自动持久化到 SQLite 并绑定对应大师与可选关联标的，失败仅记日志不阻断用户阅读。
func persistTurn(ctx context.Context, db knowledge.HistoryStore, chatID, masterID string, meta knowledge.ChatMeta, question string, answer knowledge.Answer) (knowledge.Chat, bool) {
	if chatID == "" || db == nil {
		return knowledge.Chat{}, false
	}
	if meta.StockCode == "" {
		if snap, ok := answer.Market.(*market.StockSnapshot); ok && snap != nil && snap.Stock.Code != "" {
			meta.StockCode = snap.Stock.Code
			if meta.StockName == "" {
				meta.StockName = snap.Stock.Name
			}
		}
	}
	saved, err := db.AppendTurnWithMeta(ctx, chatID, masterID, meta, knowledge.Turn{Question: question, Answer: answer})
	if err != nil {
		slog.Warn("保存会话失败", "chat_id", chatID, "master", masterID, "error", err)
		return knowledge.Chat{}, false
	}
	return saved, true
}

// chatTurnResult 保存同步响应和 SSE 终态所需的对话结果。
type chatTurnResult struct {
	answer    knowledge.Answer // 本轮完整答复
	saved     knowledge.Chat   // 持久化后返回的会话记录
	masterID  string           // 该会话绑定的大师标识
	fallback  bool             // 是否使用离线兜底答复
	persisted bool             // 本轮是否已写入会话历史
	usage     retrieval.Usage  // 本轮累计模型 Token 用量
	calls     int              // 收到用量回执的模型调用次数
	retrieval string           // 最终采用的检索方式
	canceled  bool             // 请求因取消或超时结束
}

// runChat 共用对话超时、上下文装配、Agent 执行与持久化。部分回复只转发事件，执行失败时不保存。
func runChat(parent context.Context, deps serverDeps, req askRequest, sink agent.EventSink) (chatTurnResult, error) {
	started := time.Now()
	reqID := requestIDFrom(parent)
	ctx, cancel := context.WithTimeout(utils.WithRequestID(parent, reqID), chatTimeout)
	defer cancel()

	mode := "sync"
	if sink != nil {
		mode = "stream"
	}

	// 1：先解析权威市场时钟（预热交易日历缓存），再读取会话及关联大师，组装长期记忆和只读持仓上下文。
	clock := deps.MarketClient.MarketClock(ctx, market.ShanghaiNow())
	masterID, session, memories := loadSessionContext(ctx, deps, reqID, req)
	portfolioCtx := buildLivePortfolioContext(ctx, deps, masterID)
	slog.Info("收到提问",
		"req_id", reqID,
		"mode", mode,
		"master", masterID,
		"chat_id", req.ChatID,
		"history", len(session.RecentHistory),
		"summary", session.Summary != "",
		"memories", len(memories),
		"question", previewText(req.Question, questionPreviewRunes),
	)

	result := chatTurnResult{masterID: masterID, retrieval: "lexical"}
	var firstTokenMS int64 = -1
	var onTrace func(tsstore.LLMTrace, []tsstore.LLMObservation)
	if deps.TSStore != nil {
		onTrace = deps.TSStore.SaveLLMTraceAsync
	}
	chatTitle := strings.TrimSpace(req.Title)
	if chatTitle == "" && deps.Store != nil && req.ChatID != "" {
		if existing, err := deps.Store.GetChat(ctx, req.ChatID); err == nil && strings.TrimSpace(existing.Title) != "" {
			chatTitle = strings.TrimSpace(existing.Title)
		}
	}
	// 2：执行本轮 Agent，记录用量与时点，并向流式调用方交付事件。
	answer, isFallback, err := deps.Runtime.Run(ctx, agent.Request{
		RequestID:        reqID,
		MasterID:         masterID,
		Question:         req.Question,
		Previous:         session.PreviousTopic,
		HandoverNote:     req.HandoverNote,
		PortfolioContext: portfolioCtx,
		SessionSummary:   session.Summary,
		MarketClock:      &clock,
		UserMemories:     memories,
		History:          session.RecentHistory,
		ChatID:           req.ChatID,
		ChatTitle:        chatTitle,
		StockCode:        req.StockCode,
		StockName:        req.StockName,
		SourceScene:      req.SourceScene,
		OnTrace:          onTrace,
		Observe: func(u retrieval.Usage) {
			result.calls++
			result.usage.CacheHit += u.CacheHit
			result.usage.CacheMiss += u.CacheMiss
			result.usage.Output += u.Output
		},
	}, func(ev agent.Event) {
		if ev.Kind == agent.EventMeta && ev.Retrieval != "" {
			result.retrieval = ev.Retrieval
		}
		if ev.Kind == agent.EventDelta && firstTokenMS < 0 {
			firstTokenMS = time.Since(started).Milliseconds()
		}
		if sink != nil {
			sink(ev)
		}
	})
	if err != nil {
		result.canceled = ctx.Err() != nil
		if sink != nil && result.canceled {
			slog.Info("对话已取消", "req_id", reqID, "duration", fmt.Sprintf("%dms", time.Since(started).Milliseconds()))
		} else {
			slog.Error("对话失败", "req_id", reqID, "duration", fmt.Sprintf("%dms", time.Since(started).Milliseconds()), "error", err)
		}
		return result, err
	}

	// 3：仅保存完整回复，带上落库结果供传输层回执。
	meta := knowledge.ChatMeta{
		Title:       req.Title,
		StockCode:   req.StockCode,
		StockName:   req.StockName,
		SourceScene: req.SourceScene,
	}
	result.answer, result.fallback = answer, isFallback
	result.saved, result.persisted = persistTurn(ctx, deps.Store, req.ChatID, masterID, meta, req.Question, answer)
	logFields := []any{"req_id", reqID}
	if sink != nil {
		logFields = append(logFields, "master", masterID)
	}
	slog.Info("回复完成", append(logFields,
		"duration", fmt.Sprintf("%dms", time.Since(started).Milliseconds()),
		"ttft", formatMS(firstTokenMS),
		"retrieval", result.retrieval,
		"sources", len(answer.Sources),
		"market", answer.Market != nil,
		"fallback", isFallback,
		"persisted", result.persisted,
		"model_calls", result.calls,
		"cache_hit_tokens", result.usage.CacheHit,
		"cache_miss_tokens", result.usage.CacheMiss,
		"output_tokens", result.usage.Output,
	)...)
	return result, nil
}

func formatMS(ms int64) string {
	if ms < 0 {
		return "-"
	}
	return fmt.Sprintf("%dms", ms)
}
