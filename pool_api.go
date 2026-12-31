package main

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/gin-gonic/gin"

	"stock-dojo/internal/market"
	"stock-dojo/internal/pools"
	"stock-dojo/internal/store"
)

// poolRoutes 注册三日票池的复盘、同步、人工归档和形态复核接口。
func poolRoutes(r *gin.Engine, deps serverDeps) {
	svc := deps.Pools
	if svc == nil {
		return
	}
	r.GET("/api/pools/overview", func(c *gin.Context) {
		options, ok := poolReadOptions(c)
		if !ok {
			return
		}
		poolOverview(c, svc, options)
	})
	r.POST("/api/pools/sync", func(c *gin.Context) {
		scope, ok := poolBoardScope(c)
		if !ok {
			return
		}
		ctx, cancel := context.WithTimeout(c.Request.Context(), 100*time.Second)
		defer cancel()
		if err := svc.SyncRecentPools(ctx); err != nil {
			poolFailure(c, http.StatusBadGateway, "三池同步失败，请检查行情数据源后重试", err)
			return
		}
		poolOverview(c, svc, pools.ReadOptions{Board: scope})
	})
	r.GET("/api/pools/daily", func(c *gin.Context) {
		date, kind := c.DefaultQuery("date", "all"), c.Query("type")
		if !store.ValidPoolType(kind) || (date != "all" && !store.ValidPoolDate(date)) {
			c.JSON(http.StatusBadRequest, gin.H{"error": "无效的票池类型或交易日期"})
			return
		}
		options, ok := poolReadOptions(c)
		if !ok {
			return
		}
		items, err := svc.ReadDaily(c.Request.Context(), date, kind, options)
		if err != nil {
			poolFailure(c, http.StatusInternalServerError, "读取单日票池失败", err)
			return
		}
		c.JSON(http.StatusOK, items)
	})
	r.POST("/api/pools/rolling/:code/status", func(c *gin.Context) {
		var request struct {
			Status    string  `json:"status"`           // 业务记录状态或供应商业务状态码
			Reason    string  `json:"eliminate_reason"` // 供应商、规则或模型给出的原因
			Note      *string `json:"user_note"`        // 用户输入的备注或复盘内容
			TradeDate string  `json:"trade_date"`       // 对应上海市场的交易日
		}
		code := c.Param("code")
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 8192)
		if c.ContentType() != "application/json" || c.ShouldBindJSON(&request) != nil ||
			code == "" || market.ExtractCode(code) != code || !store.ValidPoolStatus(request.Status) ||
			utf8.RuneCountInString(request.Reason) > 300 ||
			(request.Note != nil && utf8.RuneCountInString(*request.Note) > 500) ||
			(request.TradeDate != "" && !store.ValidPoolDate(request.TradeDate)) {
			c.JSON(http.StatusBadRequest, gin.H{"error": "无效的留存操作"})
			return
		}
		ctx := c.Request.Context()
		err := svc.UpdateStatus(ctx, code, request.Status, strings.TrimSpace(request.Reason), request.Note, request.TradeDate)
		if errors.Is(err, pools.ErrRiskWarning) {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		if errors.Is(err, sql.ErrNoRows) {
			c.JSON(http.StatusNotFound, gin.H{"error": "未找到该标的的留存或入池记录"})
			return
		}
		if err != nil {
			poolFailure(c, http.StatusInternalServerError, "保存留存状态失败", err)
			return
		}
		c.JSON(http.StatusOK, gin.H{"code": code, "status": request.Status})
	})
	r.POST("/api/pools/ai-screen", func(c *gin.Context) {
		var request struct {
			MasterID string   `json:"master_id"` // 绑定或指定的大师标识
			Codes    []string `json:"codes"`     // 本次请求指定的证券代码集合
		}
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 16<<10)
		if c.ContentType() != "application/json" || c.ShouldBindJSON(&request) != nil ||
			(request.MasterID != "" && !chatIDPattern.MatchString(request.MasterID)) {
			c.JSON(http.StatusBadRequest, gin.H{"error": "形态复核请求格式无效"})
			return
		}
		ctx, cancel := context.WithTimeout(c.Request.Context(), 125*time.Second)
		defer cancel()
		advice, err := svc.EvaluateWithAI(ctx, request.MasterID, request.Codes)
		switch {
		case errors.Is(err, pools.ErrAIUnavailable):
			c.JSON(http.StatusServiceUnavailable, gin.H{"error": err.Error()})
		case errors.Is(err, pools.ErrAISelection), errors.Is(err, pools.ErrRiskWarning):
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		case errors.Is(err, sql.ErrNoRows):
			c.JSON(http.StatusNotFound, gin.H{"error": "部分代码不在留存池中"})
		case err != nil:
			poolFailure(c, http.StatusBadGateway, "AI 形态复核失败，请检查模型配置或缩小本次范围", err)
		default:
			c.JSON(http.StatusOK, gin.H{"items": advice})
		}
	})
}

func poolBoardScope(c *gin.Context) (pools.BoardScope, bool) {
	scope := pools.BoardScope(c.DefaultQuery("board", string(pools.MainBoards)))
	if scope != pools.MainBoards && scope != pools.AllBoards {
		c.JSON(http.StatusBadRequest, gin.H{"error": "无效的上市板块范围"})
		return "", false
	}
	return scope, true
}

func poolReadOptions(c *gin.Context) (pools.ReadOptions, bool) {
	board, ok := poolBoardScope(c)
	includeST := c.Query("include_st")
	if ok && includeST != "" && includeST != "0" && includeST != "1" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "无效的 ST 查询范围"})
		return pools.ReadOptions{}, false
	}
	return pools.ReadOptions{Board: board, IncludeST: includeST == "1"}, ok
}

func poolOverview(c *gin.Context, svc *pools.Service, options pools.ReadOptions) {
	ctx, cancel := context.WithTimeout(c.Request.Context(), 28*time.Second)
	defer cancel()
	overview, err := svc.ReadOverview(ctx, c.Query("summary") == "1", options)
	if err != nil {
		poolFailure(c, http.StatusInternalServerError, "读取三日票池概览失败", err)
		return
	}
	c.JSON(http.StatusOK, overview)
}

func poolFailure(c *gin.Context, status int, message string, err error) {
	if errors.Is(err, context.DeadlineExceeded) {
		status = http.StatusGatewayTimeout
		message += "（请求超时）"
	}
	// 上游错误可能包含响应正文，仅记录错误类型与链路标识。
	slog.Warn(message, "req_id", requestIDFrom(c.Request.Context()), "path", c.FullPath(), "status", status)
	c.JSON(status, gin.H{"error": message})
}
