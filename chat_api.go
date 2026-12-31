package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/gin-gonic/gin"

	"stock-dojo/internal/agent"
	"stock-dojo/internal/knowledge"
	"stock-dojo/internal/market"
	"stock-dojo/internal/retrieval"
)

// maxQuestionRunes 允许用户粘贴完整盘面、复盘记录或持仓信息展开讨论。
const maxQuestionRunes = 4000

// maxRequestBytes 限制单次对话请求体体积（含多轮历史上下文）。
const maxRequestBytes = 256 << 10

type askRequest struct {
	ChatID       string                  `json:"chat_id"`       // 会话唯一标识（可选，用于自动持久化与续聊）
	MasterID     string                  `json:"master_id"`     // 指定本次对话所属的大师唯一标识（新会话生效，默认取平台默认大师）
	Title        string                  `json:"title"`         // 可选：新会话的规则标题（如从实战看板触发的“股票简称/代码-实战”）
	StockCode    string                  `json:"stock_code"`    // 可选：关联的 6 位 A 股代码（用于看板与会话双向跳转及复用）
	StockName    string                  `json:"stock_name"`    // 可选：关联的股票简称
	SourceScene  string                  `json:"source_scene"`  // 可选：来源场景（如 radar）
	Question     string                  `json:"question"`      // 本轮用户提问或粘贴的盘面描述
	Previous     string                  `json:"previous"`      // 上一轮命中的主题或卡片 ID
	HandoverNote string                  `json:"handover_note"` // 跨大师转问或看板带入的纯客观盘面/背景（可选）
	Mode         string                  `json:"mode"`          // 请求模式：chat / study / extract / search
	History      []knowledge.ChatMessage `json:"history"`       // 前端传入的历史消息兜底列表
}

func chatRoutes(r *gin.Engine, deps serverDeps) {
	r.POST("/api/chat/stream", chatStreamHandler(deps))
	r.POST("/api/ask", askHandler(deps))
}

func bindAskRequest(c *gin.Context) (askRequest, bool) {
	var req askRequest
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, maxRequestBytes)
	if c.ContentType() != "application/json" || c.ShouldBindJSON(&req) != nil ||
		strings.TrimSpace(req.Question) == "" || utf8.RuneCountInString(req.Question) > maxQuestionRunes {
		c.JSON(http.StatusBadRequest, gin.H{"error": fmt.Sprintf("请输入 1 到 %d 字的问题或盘面描述", maxQuestionRunes)})
		return askRequest{}, false
	}
	if req.Mode != "" && req.Mode != "chat" && req.Mode != "study" && req.Mode != "extract" && req.Mode != "search" {
		c.Status(http.StatusBadRequest)
		return askRequest{}, false
	}
	if req.ChatID != "" && !chatIDPattern.MatchString(req.ChatID) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "无效的会话标识"})
		return askRequest{}, false
	}
	if req.MasterID != "" && !chatIDPattern.MatchString(req.MasterID) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "无效的大师标识"})
		return askRequest{}, false
	}
	if req.StockCode != "" {
		req.StockCode = market.ExtractCode(req.StockCode)
	}
	if utf8.RuneCountInString(req.Title) > 60 {
		req.Title = string([]rune(req.Title)[:60])
	}
	if utf8.RuneCountInString(req.StockName) > 30 {
		req.StockName = string([]rune(req.StockName)[:30])
	}
	if req.SourceScene != "" && req.SourceScene != "radar" && req.SourceScene != "chat" {
		req.SourceScene = ""
	}
	if utf8.RuneCountInString(req.HandoverNote) > maxQuestionRunes {
		req.HandoverNote = string([]rune(req.HandoverNote)[:maxQuestionRunes])
	}
	if len(req.History) > 40 {
		req.History = req.History[len(req.History)-40:]
	}
	return req, true
}

func chatStreamHandler(deps serverDeps) gin.HandlerFunc {
	return func(c *gin.Context) {
		req, ok := bindAskRequest(c)
		if !ok {
			return
		}
		handleChatStream(c, deps, req)
	}
}

func askHandler(deps serverDeps) gin.HandlerFunc {
	return func(c *gin.Context) {
		req, ok := bindAskRequest(c)
		if !ok {
			return
		}
		if req.Mode == "chat" || req.Mode == "study" {
			handleChat(c, deps, req)
			return
		}
		handleSearchOrExtract(c, deps, req)
	}
}

// handleChat 将共用对话结果映射为同步接口的答复和用量响应头。
func handleChat(c *gin.Context, deps serverDeps, req askRequest) {
	result, err := runChat(c.Request.Context(), deps, req, nil)
	if result.calls > 0 {
		setUsageHeaders(c, result.usage, result.calls)
	}
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "知识库查询或校验失败"})
		return
	}
	c.Header("X-Chat-Retrieval", result.retrieval)
	c.Header("X-Chat-Evidence", evidenceIDs(result.answer.Sources))
	if result.fallback {
		c.Header("X-Chat-Result", "fallback")
	} else {
		c.Header("X-Chat-Result", "generated")
	}
	c.JSON(http.StatusOK, result.answer)
}

// handleChatStream 将共用对话事件转为 SSE，保存结果确定后再发送 done。
func handleChatStream(c *gin.Context, deps serverDeps, req askRequest) {
	writeEvent := startEventStream(c)
	sendEvent := func(event string, payload any) {
		raw, err := json.Marshal(payload)
		if err == nil {
			writeEvent(event, raw)
		}
	}

	result, err := runChat(c.Request.Context(), deps, req, func(ev agent.Event) {
		switch ev.Kind {
		case agent.EventStatus:
			sendEvent("status", map[string]string{"stage": "thinking", "label": ev.Label})
		case agent.EventMeta:
			sendEvent("meta", map[string]any{
				"retrieval": ev.Retrieval,
				"topics":    ev.Topics,
				"sources":   ev.Sources,
				"market":    ev.Market,
			})
		case agent.EventDelta:
			sendEvent("delta", map[string]string{"text": ev.Delta})
		}
	})
	if err != nil {
		if !result.canceled {
			sendEvent("error", map[string]string{"error": "回复传输中途中断，请重新发送或稍后再试。"})
		}
		return
	}
	sendEvent("done", map[string]any{
		"answer":       result.answer,
		"fallback":     result.fallback,
		"chat_id":      result.saved.ID,
		"master_id":    result.masterID,
		"title":        result.saved.Title,
		"stock_code":   result.saved.StockCode,
		"stock_name":   result.saved.StockName,
		"source_scene": result.saved.SourceScene,
		"persisted":    result.persisted,
	})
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
