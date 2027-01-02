package api

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"

	"stock-dojo/internal/infra"
	"stock-dojo/internal/knowledge"
	"stock-dojo/internal/market"
	"stock-dojo/internal/portfolio"
	"stock-dojo/internal/radar"
	"stock-dojo/internal/radarjobs"
)

// radarRefreshTimeout HTTP看板刷新订阅的最长等待时长
const radarRefreshTimeout = 125 * time.Second

func radarRoutes(r *gin.Engine, deps Deps) {
	if deps.Radar == nil {
		return
	}
	r.GET("/api/radar/latest", radarLatestHandler(deps))
	r.POST("/api/radar/refresh", radarRefreshHandler(deps))
	r.POST("/api/radar/quotes/:code", radarQuoteHandler(deps))
	r.POST("/api/radar/tick", radarTickHandler(deps))
	r.GET("/api/radar/history", radarHistoryHandler(deps))
}

func radarLatestHandler(deps Deps) gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Header("Cache-Control", "no-store")
		master := deps.Masters.Resolve(c.Query("master"))
		profile := deps.Radar.ProfileSummary(master.ID)

		latest := readLatestRadar(c.Request.Context(), deps.RadarStore, master.ID)
		var status radarjobs.DashboardStatus
		pollMS := 10000
		if deps.RadarJobs != nil {
			status = deps.RadarJobs.Status(master.ID, latest)
			pollMS = deps.RadarJobs.PollIntervalMS()
		}
		badges := deps.Radar.PoolBadges(c.Request.Context())
		if latest != nil && badges != nil {
			for i := range latest.Watchlist {
				latest.Watchlist[i].ThreeDayPool = badges[latest.Watchlist[i].Code]
			}
			for i := range latest.Candidates {
				latest.Candidates[i].ThreeDayPool = badges[latest.Candidates[i].Code]
			}
		}
		var watch []market.WatchlistItem
		if deps.Watchlist != nil {
			if list, err := deps.Watchlist.ListWatchlist(c.Request.Context()); err == nil {
				watch = list
			}
		}
		var account portfolio.AccountProfile
		var trades []portfolio.PositionTrade
		if deps.Portfolio != nil {
			if ap, err := deps.Portfolio.GetAccountProfile(c.Request.Context()); err == nil {
				account = ap
			}
			if trs, err := deps.Portfolio.ListPositionTrades(c.Request.Context(), ""); err == nil {
				trades = trs
			}
		}
		var metrics []infra.EndpointMetric
		if deps.MarketClient != nil {
			metrics = deps.MarketClient.Metrics().Snapshot()
		}
		var notifications any
		if deps.RadarNotifier != nil {
			notifications = deps.RadarNotifier.Status(c.Request.Context())
		}
		var sourceBreakers map[string]time.Time
		if deps.MarketClient != nil {
			sourceBreakers = deps.MarketClient.BreakerStatus()
		}
		var modelBlockedUntil *time.Time
		if deps.Radar.ModelBreaker != nil {
			if until := deps.Radar.ModelBreaker.OpenUntil(); !until.IsZero() {
				modelBlockedUntil = &until
			}
		}
		external, _ := deps.External.Snapshot(c.Request.Context())
		c.JSON(http.StatusOK, gin.H{
			"master_id":           master.ID,
			"master_name":         master.Name,
			"profile":             profile,
			"report":              latest,
			"external_market":     external,
			"job":                 status.Active,
			"background":          status,
			"notifications":       notifications,
			"market_breakers":     sourceBreakers,
			"model_blocked_until": modelBlockedUntil,
			"poll_interval_ms":    pollMS,
			"watchlist":           watch,
			"three_day_pools":     badges,
			"account":             account,
			"trades":              trades,
			"session_guide":       radar.BuildSessionGuide(c.Query("session_mode"), market.ShanghaiNow()),
			"api_metrics":         metrics,
		})
	}
}

func radarRefreshHandler(deps Deps) gin.HandlerFunc {
	return func(c *gin.Context) {
		var req struct {
			MasterID    string `json:"master_id"`    // 绑定或指定的大师标识
			Mode        string `json:"mode"`         // 请求选择的业务执行模式
			SessionMode string `json:"session_mode"` // 用户显式选择的看板交易时段
		}
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 8192)
		if c.ContentType() != "application/json" || c.ShouldBindJSON(&req) != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "刷新参数格式无效"})
			return
		}
		if req.MasterID != "" && !chatIDPattern.MatchString(req.MasterID) {
			c.JSON(http.StatusBadRequest, gin.H{"error": "无效的大师标识"})
			return
		}
		if req.Mode != "" && req.Mode != "fast" && req.Mode != "ai" {
			c.JSON(http.StatusBadRequest, gin.H{"error": "刷新模式仅支持 fast 或 ai"})
			return
		}
		if req.SessionMode != "" && req.SessionMode != "auto" && req.SessionMode != "auction" && req.SessionMode != "morning" && req.SessionMode != "intraday" && req.SessionMode != "closed" {
			c.JSON(http.StatusBadRequest, gin.H{"error": "时段模式无效"})
			return
		}

		if deps.RadarJobs == nil {
			c.JSON(http.StatusServiceUnavailable, gin.H{"error": "看板后台任务未配置"})
			return
		}
		reqID := requestIDFrom(c.Request.Context())
		ctx, cancel := context.WithTimeout(infra.WithRequestID(c.Request.Context(), reqID), radarRefreshTimeout)
		defer cancel()

		job, err := deps.RadarJobs.Submit(ctx, radar.RefreshRequest{
			RequestID: reqID, MasterID: deps.Masters.Resolve(req.MasterID).ID,
			Mode: req.Mode, SessionMode: req.SessionMode,
		})
		if err != nil {
			c.JSON(http.StatusServiceUnavailable, gin.H{"error": "暂时无法启动看板任务"})
			return
		}
		writeEvent := startEventStream(c)
		job.Stream(ctx, func(event radarjobs.Event) {
			writeEvent(event.Kind, event.JSON)
		})
	}
}

func radarQuoteHandler(deps Deps) gin.HandlerFunc {
	return func(c *gin.Context) {
		code := c.Param("code")
		if market.ExtractCode(code) != code || code == "" {
			c.JSON(http.StatusBadRequest, gin.H{"error": "无效股票代码"})
			return
		}
		if deps.MarketClient == nil {
			c.JSON(http.StatusServiceUnavailable, gin.H{"error": "行情服务暂不可用"})
			return
		}
		quotes, err := deps.MarketClient.QueryQuotes(c.Request.Context(), []string{code}, false)
		if err != nil || quotes[code].Price <= 0 {
			c.JSON(http.StatusBadGateway, gin.H{"error": "暂无有效报价"})
			return
		}
		c.JSON(http.StatusOK, quotes[code].LiveQuote())
	}
}

func radarTickHandler(deps Deps) gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Header("Cache-Control", "no-store")
		var req struct {
			MasterID    string `json:"master_id"`    // 绑定或指定的大师标识
			SessionMode string `json:"session_mode"` // 用户显式选择的看板交易时段
		}
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 4096)
		if c.ContentType() != "application/json" || c.ShouldBindJSON(&req) != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "极速刷新参数格式无效"})
			return
		}
		if req.MasterID != "" && !chatIDPattern.MatchString(req.MasterID) {
			c.JSON(http.StatusBadRequest, gin.H{"error": "无效的大师标识"})
			return
		}
		master := deps.Masters.Resolve(req.MasterID)
		c.JSON(http.StatusOK, readLatestRadar(c.Request.Context(), deps.RadarStore, master.ID))
	}
}

func radarHistoryHandler(deps Deps) gin.HandlerFunc {
	return func(c *gin.Context) {
		master := deps.Masters.Resolve(c.Query("master"))
		limit := 12
		if v, err := strconv.Atoi(c.Query("limit")); err == nil && v > 0 && v <= 50 {
			limit = v
		}
		var records []knowledge.RadarReportRecord
		if deps.RadarStore != nil {
			if list, err := deps.RadarStore.ListRadarReports(c.Request.Context(), master.ID, limit); err == nil {
				records = list
			}
		}
		var tsRows any
		if deps.TSStore != nil {
			if list, err := deps.TSStore.QueryRecentSnapshots(c.Request.Context(), master.ID, limit); err == nil {
				tsRows = list
			}
		}
		c.JSON(http.StatusOK, gin.H{
			"master_id": master.ID,
			"reports":   records,
			"snapshots": tsRows,
		})
	}
}

// readLatestRadar 只读取已持久化的版本，并按当前时点隐藏旧分时。
func readLatestRadar(ctx context.Context, store knowledge.RadarStore, masterID string) *radar.Report {
	if store == nil {
		return nil
	}
	rec, err := store.LatestRadarReport(ctx, masterID)
	if err != nil {
		return nil
	}
	var report radar.Report
	if json.Unmarshal([]byte(rec.ReportJSON), &report) != nil {
		return nil
	}
	report.PrepareLiveIntraday(market.ShanghaiNow())
	return &report
}
