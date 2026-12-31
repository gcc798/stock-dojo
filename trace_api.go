package main

import (
	"net/http"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"

	"stock-dojo/internal/tsstore"
)

// traceRoutes 注册 LLM 调用可观测与追踪查询、人工复盘反馈及手动清理接口。
func traceRoutes(r *gin.Engine, deps serverDeps) {
	r.GET("/api/traces/stats", func(c *gin.Context) {
		if deps.TSStore == nil {
			c.JSON(http.StatusOK, tsstore.LLMTraceStats{})
			return
		}
		days := parseQueryInt(c.Query("days"), 7)
		master := strings.TrimSpace(c.Query("master"))
		stats, err := deps.TSStore.GetLLMStats(c.Request.Context(), days, master)
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "查询统计指标失败: " + err.Error()})
			return
		}
		c.JSON(http.StatusOK, stats)
	})

	r.GET("/api/traces/sessions", func(c *gin.Context) {
		if deps.TSStore == nil {
			c.JSON(http.StatusOK, []tsstore.LLMChatSessionSummary{})
			return
		}
		items, err := deps.TSStore.ListLLMChatSessions(c.Request.Context(), tsstore.LLMTraceFilter{
			MasterID: strings.TrimSpace(c.Query("master")),
			Status:   strings.TrimSpace(c.Query("status")),
			Rating:   strings.TrimSpace(c.Query("rating")),
			Keyword:  strings.TrimSpace(c.Query("q")),
			Days:     parseQueryInt(c.Query("days"), 30),
			Limit:    parseQueryInt(c.Query("limit"), 100),
		})
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "查询对话会话追踪失败: " + err.Error()})
			return
		}
		c.JSON(http.StatusOK, items)
	})

	r.GET("/api/traces", func(c *gin.Context) {
		if deps.TSStore == nil {
			c.JSON(http.StatusOK, []tsstore.LLMTrace{})
			return
		}
		items, err := deps.TSStore.ListLLMTraces(c.Request.Context(), tsstore.LLMTraceFilter{
			Scene:    strings.TrimSpace(c.Query("scene")),
			ChatID:   strings.TrimSpace(c.Query("chat_id")),
			MasterID: strings.TrimSpace(c.Query("master")),
			Status:   strings.TrimSpace(c.Query("status")),
			Rating:   strings.TrimSpace(c.Query("rating")),
			Keyword:  strings.TrimSpace(c.Query("q")),
			Days:     parseQueryInt(c.Query("days"), 0),
			Limit:    parseQueryInt(c.Query("limit"), 120),
		})
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "查询调用追踪列表失败: " + err.Error()})
			return
		}
		c.JSON(http.StatusOK, items)
	})

	r.GET("/api/traces/:id", func(c *gin.Context) {
		if deps.TSStore == nil {
			c.JSON(http.StatusNotFound, gin.H{"error": "时序库未启用"})
			return
		}
		detail, ok, err := deps.TSStore.GetLLMTraceDetail(c.Request.Context(), c.Param("id"))
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "读取追踪详情失败: " + err.Error()})
			return
		}
		if !ok {
			c.JSON(http.StatusNotFound, gin.H{"error": "未找到该追踪记录"})
			return
		}
		c.JSON(http.StatusOK, detail)
	})

	r.PUT("/api/traces/:id/feedback", func(c *gin.Context) {
		if deps.TSStore == nil {
			c.JSON(http.StatusServiceUnavailable, gin.H{"error": "时序库未启用"})
			return
		}
		var body struct {
			Rating int    `json:"rating"` // 用户记录的追踪复盘评分
			Note   string `json:"note"`   // 用户输入的备注或复盘内容
		}
		if err := c.ShouldBindJSON(&body); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "参数格式错误"})
			return
		}
		if err := deps.TSStore.UpdateLLMTraceFeedback(c.Request.Context(), c.Param("id"), body.Rating, body.Note); err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "保存复盘标注失败: " + err.Error()})
			return
		}
		c.JSON(http.StatusOK, gin.H{"ok": true})
	})

	r.DELETE("/api/traces", func(c *gin.Context) {
		if deps.TSStore == nil {
			c.JSON(http.StatusServiceUnavailable, gin.H{"error": "时序库未启用"})
			return
		}
		var body struct {
			OlderThanDays int    `json:"older_than_days"` // 清理距离当前超过指定天数的追踪
			Scene         string `json:"scene"`           // 追踪归属的业务场景
		}
		if err := c.ShouldBindJSON(&body); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "参数格式错误"})
			return
		}
		deleted, err := deps.TSStore.CleanupLLMTraces(c.Request.Context(), body.OlderThanDays, body.Scene)
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "清理历史追踪失败: " + err.Error()})
			return
		}
		c.JSON(http.StatusOK, gin.H{"deleted": deleted})
	})
}

func parseQueryInt(raw string, def int) int {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return def
	}
	v, err := strconv.Atoi(raw)
	if err != nil {
		return def
	}
	return v
}
