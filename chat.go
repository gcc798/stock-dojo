package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync/atomic"
	"time"

	"github.com/gin-gonic/gin"

	"gpjjv2/internal/agent"
	"gpjjv2/internal/knowledge"
	"gpjjv2/internal/market"
	"gpjjv2/internal/retrieval"
)

// 对话执行预算与日志摘要截断常量。
const (
	chatTimeout          = 150 * time.Second // 单轮多步 Agent 工具调用与流式回答的端到端超时上限
	questionPreviewRunes = 50                // 终端日志中打印用户提问摘要的最大字符数
)

var reqSeq atomic.Uint64

func nextRequestID() string {
	return fmt.Sprintf("r-%04d", reqSeq.Add(1))
}

func previewText(text string, limit int) string {
	cleaned := strings.Join(strings.Fields(strings.TrimSpace(text)), " ")
	runes := []rune(cleaned)
	if len(runes) <= limit {
		return cleaned
	}
	return string(runes[:limit]) + "…"
}

func yesNo(ok bool) string {
	if ok {
		return "是"
	}
	return "否"
}

func retrievalLabel(kind string) string {
	if kind == "hybrid" {
		return "混合检索"
	}
	return "关键词检索"
}

// chatStore 同时提供知识检索、会话持久化与本地股票静态码表存储能力。
type chatStore interface {
	knowledge.Repository
	knowledge.HistoryStore
	market.RegistryStore
}

// resolveSessionHistory 优先从数据库读取已持久化会话的历史记录，确保复用历史会话时上下文完整可靠。
func resolveSessionHistory(ctx context.Context, db knowledge.HistoryStore, chatID string, clientHistory []knowledge.ChatMessage, previous string) ([]knowledge.ChatMessage, string) {
	if chatID == "" || db == nil {
		return clientHistory, previous
	}
	stored, err := db.GetChat(ctx, chatID)
	if err != nil {
		if !errors.Is(err, knowledge.ErrMissing) {
			slog.Warn("读取会话历史失败", "会话", chatID, "错误", err)
		}
		return clientHistory, previous
	}
	if len(stored.Turns) == 0 {
		return clientHistory, previous
	}
	history := make([]knowledge.ChatMessage, 0, len(stored.Turns)*2)
	for _, turn := range stored.Turns {
		if strings.TrimSpace(turn.Question) != "" {
			history = append(history, knowledge.ChatMessage{Role: "user", Content: turn.Question})
		}
		if strings.TrimSpace(turn.Answer.Message) != "" {
			history = append(history, knowledge.ChatMessage{Role: "assistant", Content: turn.Answer.Message})
		}
	}
	lastTopic := previous
	if topic := stored.Turns[len(stored.Turns)-1].Answer.Topic; topic != "" {
		lastTopic = topic
	}
	return history, lastTopic
}

// persistTurn 将已完成的单轮问答自动持久化到 SQLite，失败仅记日志不阻断用户阅读。
func persistTurn(ctx context.Context, db knowledge.HistoryStore, chatID, question string, answer knowledge.Answer) (knowledge.Chat, bool) {
	if chatID == "" || db == nil {
		return knowledge.Chat{}, false
	}
	saved, err := db.AppendTurn(ctx, chatID, knowledge.Turn{Question: question, Answer: answer})
	if err != nil {
		slog.Warn("保存会话失败", "会话", chatID, "错误", err)
		return knowledge.Chat{}, false
	}
	return saved, true
}

// handleChat 是同步 JSON 对话入口，复用已装配好的 ToolRegistry 与 SkillRegistry。
func handleChat(c *gin.Context, deps serverDeps, req askRequest) (knowledge.Answer, error) {
	started := time.Now()
	reqID := nextRequestID()
	ctx, cancel := context.WithTimeout(c.Request.Context(), chatTimeout)
	defer cancel()

	history, previous := resolveSessionHistory(ctx, deps.Store, req.ChatID, req.History, req.Previous)
	slog.Info("收到提问",
		"req_id", reqID,
		"方式", "同步",
		"会话", req.ChatID,
		"历史", fmt.Sprintf("%d条", len(history)),
		"提问", previewText(req.Question, questionPreviewRunes),
	)

	inference := deps.Inference
	var usage retrieval.Usage
	calls := 0
	inference.Observe = func(u retrieval.Usage) {
		calls++
		usage.CacheHit += u.CacheHit
		usage.CacheMiss += u.CacheMiss
		usage.Output += u.Output
	}
	rt := agent.NewRuntime(deps.Mind, deps.Skills, deps.Tools, inference)

	retrievalKind := "lexical"
	var firstTokenMS int64 = -1
	answer, isFallback, err := rt.Run(ctx, agent.Request{
		RequestID: reqID,
		Question:  req.Question,
		Previous:  previous,
		History:   history,
	}, func(ev agent.Event) {
		if ev.Kind == agent.EventMeta && ev.Retrieval != "" {
			retrievalKind = ev.Retrieval
		}
		if ev.Kind == agent.EventDelta && firstTokenMS < 0 {
			firstTokenMS = time.Since(started).Milliseconds()
		}
	})
	if calls > 0 {
		setUsageHeaders(c, usage, calls)
	}
	if err != nil {
		slog.Error("对话失败", "req_id", reqID, "耗时", fmt.Sprintf("%dms", time.Since(started).Milliseconds()), "错误", err)
		return knowledge.Answer{}, err
	}
	_, persisted := persistTurn(ctx, deps.Store, req.ChatID, req.Question, answer)
	slog.Info("回复完成",
		"req_id", reqID,
		"耗时", fmt.Sprintf("%dms", time.Since(started).Milliseconds()),
		"首字", formatMS(firstTokenMS),
		"检索", retrievalLabel(retrievalKind),
		"依据", fmt.Sprintf("%d条", len(answer.Sources)),
		"盘面", yesNo(answer.Market != nil),
		"降级", yesNo(isFallback),
		"落库", yesNo(persisted),
		"模型调用", fmt.Sprintf("%d次", calls),
		"Token", fmt.Sprintf("命中%d/未命中%d/输出%d", usage.CacheHit, usage.CacheMiss, usage.Output),
	)
	c.Header("X-Chat-Retrieval", retrievalKind)
	c.Header("X-Chat-Evidence", evidenceIDs(answer.Sources))
	if isFallback {
		c.Header("X-Chat-Result", "fallback")
	} else {
		c.Header("X-Chat-Result", "generated")
	}
	return answer, nil
}

// handleChatStream 是 SSE 流式对话入口，将 Agent 事件流实时转发为 SSE 并持久化最终轮次。
func handleChatStream(c *gin.Context, deps serverDeps, req askRequest) {
	started := time.Now()
	reqID := nextRequestID()
	ctx, cancel := context.WithTimeout(c.Request.Context(), chatTimeout)
	defer cancel()

	c.Header("Content-Type", "text/event-stream; charset=utf-8")
	c.Header("Cache-Control", "no-cache, no-store")
	c.Header("Connection", "keep-alive")
	c.Header("X-Accel-Buffering", "no")
	c.Status(http.StatusOK)

	rc := http.NewResponseController(c.Writer)
	sendEvent := func(event string, payload any) {
		raw, err := json.Marshal(payload)
		if err != nil {
			return
		}
		// 客户端主动断开时写入错误由外层 ctx.Err() 统一感知，此处无需逐帧重复记错。
		if _, writeErr := fmt.Fprintf(c.Writer, "event: %s\ndata: %s\n\n", event, raw); writeErr == nil {
			_ = rc.Flush() // 底层连接断开时 Flush 失败无额外恢复动作
		}
	}

	history, previous := resolveSessionHistory(ctx, deps.Store, req.ChatID, req.History, req.Previous)
	slog.Info("收到提问",
		"req_id", reqID,
		"方式", "流式",
		"会话", req.ChatID,
		"历史", fmt.Sprintf("%d条", len(history)),
		"提问", previewText(req.Question, questionPreviewRunes),
	)

	inference := deps.Inference
	var usage retrieval.Usage
	calls := 0
	inference.Observe = func(u retrieval.Usage) {
		calls++
		usage.CacheHit += u.CacheHit
		usage.CacheMiss += u.CacheMiss
		usage.Output += u.Output
	}
	rt := agent.NewRuntime(deps.Mind, deps.Skills, deps.Tools, inference)

	retrievalKind := "lexical"
	var firstTokenMS int64 = -1
	answer, isFallback, err := rt.Run(ctx, agent.Request{
		RequestID: reqID,
		Question:  req.Question,
		Previous:  previous,
		History:   history,
	}, func(ev agent.Event) {
		switch ev.Kind {
		case agent.EventStatus:
			sendEvent("status", map[string]string{"stage": "thinking", "label": ev.Label})
		case agent.EventMeta:
			if ev.Retrieval != "" {
				retrievalKind = ev.Retrieval
			}
			sendEvent("meta", map[string]any{
				"retrieval": ev.Retrieval,
				"topics":    ev.Topics,
				"sources":   ev.Sources,
				"market":    ev.Market,
			})
		case agent.EventDelta:
			if firstTokenMS < 0 {
				firstTokenMS = time.Since(started).Milliseconds()
			}
			sendEvent("delta", map[string]string{"text": ev.Delta})
		}
	})
	if err != nil {
		if ctx.Err() != nil {
			slog.Info("对话已取消", "req_id", reqID, "耗时", fmt.Sprintf("%dms", time.Since(started).Milliseconds()))
		} else {
			slog.Error("对话失败", "req_id", reqID, "耗时", fmt.Sprintf("%dms", time.Since(started).Milliseconds()), "错误", err)
			sendEvent("error", map[string]string{"error": "回复传输中途中断，请重新发送或稍后再试。"})
		}
		return
	}

	saved, persisted := persistTurn(ctx, deps.Store, req.ChatID, req.Question, answer)
	slog.Info("回复完成",
		"req_id", reqID,
		"耗时", fmt.Sprintf("%dms", time.Since(started).Milliseconds()),
		"首字", formatMS(firstTokenMS),
		"检索", retrievalLabel(retrievalKind),
		"依据", fmt.Sprintf("%d条", len(answer.Sources)),
		"盘面", yesNo(answer.Market != nil),
		"降级", yesNo(isFallback),
		"落库", yesNo(persisted),
		"模型调用", fmt.Sprintf("%d次", calls),
		"Token", fmt.Sprintf("命中%d/未命中%d/输出%d", usage.CacheHit, usage.CacheMiss, usage.Output),
	)
	sendEvent("done", map[string]any{
		"answer":    answer,
		"fallback":  isFallback,
		"chat_id":   saved.ID,
		"title":     saved.Title,
		"persisted": persisted,
	})
}

func formatMS(ms int64) string {
	if ms < 0 {
		return "-"
	}
	return fmt.Sprintf("%dms", ms)
}

func evidenceIDs(sources []knowledge.Source) string {
	ids := make([]string, 0, len(sources))
	for _, src := range sources {
		ids = append(ids, src.ID)
	}
	return strings.Join(ids, ",")
}

func setUsageHeaders(c *gin.Context, usage retrieval.Usage, calls int) {
	c.Header("X-Chat-Cache-Hit", fmt.Sprintf("%d", usage.CacheHit))
	c.Header("X-Chat-Cache-Miss", fmt.Sprintf("%d", usage.CacheMiss))
	c.Header("X-Chat-Output-Tokens", fmt.Sprintf("%d", usage.Output))
	c.Header("X-Chat-Billed-Calls", fmt.Sprintf("%d", calls))
}
