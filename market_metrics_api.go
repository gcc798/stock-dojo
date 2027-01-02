package main

import (
	"net/http"

	"github.com/gin-gonic/gin"

	"stock-dojo/internal/utils"
)

func marketMetricsRoutes(r *gin.Engine, deps serverDeps) {
	r.GET("/api/metrics/market", marketMetricsHandler(deps))
	r.GET("/api/market/health", marketHealthHandler(deps))
}

func marketHealthHandler(deps serverDeps) gin.HandlerFunc {
	return func(c *gin.Context) {
		if deps.MarketClient == nil {
			c.JSON(http.StatusOK, gin.H{"providers": []any{}})
			return
		}
		c.JSON(http.StatusOK, gin.H{
			"providers": deps.MarketClient.HealthSummary(),
		})
	}
}

func marketMetricsHandler(deps serverDeps) gin.HandlerFunc {
	return func(c *gin.Context) {
		var live []utils.EndpointMetric
		if deps.MarketClient != nil {
			live = deps.MarketClient.Metrics().Snapshot()
		}
		var hist any
		if deps.TSStore != nil {
			if summary, err := deps.TSStore.QueryAPIMetricsSummary(c.Request.Context()); err == nil {
				hist = summary
			}
		}
		c.JSON(http.StatusOK, gin.H{
			"live":    live,
			"history": hist,
		})
	}
}
