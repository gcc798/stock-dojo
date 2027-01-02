package main

import (
	"net/http"
	"strconv"

	"github.com/gin-gonic/gin"

	"stock-dojo/internal/tsstore"
)

func outcomeRoutes(r *gin.Engine, deps serverDeps) {
	r.GET("/api/outcomes/stats", outcomeStatsHandler(deps))
	r.GET("/api/outcomes/signals", outcomeSignalsHandler(deps))
	r.POST("/api/outcomes/evaluate", outcomeEvaluateHandler(deps))
}

func parseOutcomeFilter(c *gin.Context) tsstore.OutcomeFilter {
	horizon, _ := strconv.Atoi(c.Query("horizon"))
	if horizon != 1 && horizon != 3 && horizon != 5 {
		horizon = 3
	}
	limit, _ := strconv.Atoi(c.Query("limit"))
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	return tsstore.OutcomeFilter{
		MasterID:     c.Query("master_id"),
		FinalVerdict: c.Query("verdict"),
		SessionPhase: c.Query("session_phase"),
		CycleStage:   c.Query("cycle_stage"),
		HorizonDays:  horizon,
		FocusOnly:    c.Query("focus_only") == "true",
		Limit:        limit,
	}
}

func outcomeStatsHandler(deps serverDeps) gin.HandlerFunc {
	return func(c *gin.Context) {
		if deps.TSStore == nil {
			c.JSON(http.StatusOK, tsstore.OutcomeStatsSummary{HorizonDays: 3})
			return
		}
		summary, err := deps.TSStore.QueryOutcomeStats(c.Request.Context(), parseOutcomeFilter(c))
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "查询后验绩效统计失败"})
			return
		}
		c.JSON(http.StatusOK, summary)
	}
}

func outcomeSignalsHandler(deps serverDeps) gin.HandlerFunc {
	return func(c *gin.Context) {
		if deps.TSStore == nil {
			c.JSON(http.StatusOK, gin.H{"items": []any{}})
			return
		}
		items, err := deps.TSStore.ListSignalOutcomes(c.Request.Context(), parseOutcomeFilter(c))
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "查询决策信号明细失败"})
			return
		}
		c.JSON(http.StatusOK, gin.H{"items": items})
	}
}

func outcomeEvaluateHandler(deps serverDeps) gin.HandlerFunc {
	return func(c *gin.Context) {
		if deps.Radar == nil {
			c.JSON(http.StatusServiceUnavailable, gin.H{"error": "看板服务未就绪"})
			return
		}
		completed, unable, err := deps.Radar.EvaluatePendingOutcomes(c.Request.Context())
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "执行后验对账失败"})
			return
		}
		c.JSON(http.StatusOK, gin.H{
			"completed": completed,
			"unable":    unable,
		})
	}
}
