package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"stock-dojo/internal/knowledge"
	"stock-dojo/internal/market"
	"stock-dojo/internal/radar"
	"stock-dojo/internal/radarjobs"
	"stock-dojo/internal/utils"
)

const radarRefreshTimeout = 125 * time.Second

// radarRoutes 注册实战看板（最新快照、SSE 两阶段刷新、历史轨迹）、自选股管理与第三方接口耗时监控接口。
func radarRoutes(r *gin.Engine, deps serverDeps) {
	if deps.Radar != nil {
		r.GET("/api/radar/latest", func(c *gin.Context) {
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
			var account market.AccountProfile
			var trades []market.PositionTrade
			if deps.Portfolio != nil {
				if ap, err := deps.Portfolio.GetAccountProfile(c.Request.Context()); err == nil {
					account = ap
				}
				if trs, err := deps.Portfolio.ListPositionTrades(c.Request.Context(), ""); err == nil {
					trades = trs
				}
			}
			var metrics []utils.EndpointMetric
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
			c.JSON(http.StatusOK, gin.H{
				"master_id":           master.ID,
				"master_name":         master.Name,
				"profile":             profile,
				"report":              latest,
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
		})

		r.POST("/api/radar/refresh", func(c *gin.Context) {
			var req struct {
				MasterID    string `json:"master_id"`
				Mode        string `json:"mode"`
				SessionMode string `json:"session_mode"`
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
			ctx, cancel := context.WithTimeout(utils.WithRequestID(c.Request.Context(), reqID), radarRefreshTimeout)
			defer cancel()

			job, err := deps.RadarJobs.Submit(ctx, radar.RefreshRequest{
				RequestID: reqID, MasterID: deps.Masters.Resolve(req.MasterID).ID,
				Mode: req.Mode, SessionMode: req.SessionMode,
			})
			if err != nil {
				c.JSON(http.StatusServiceUnavailable, gin.H{"error": "暂时无法启动看板任务"})
				return
			}
			c.Header("Content-Type", "text/event-stream; charset=utf-8")
			c.Header("Cache-Control", "no-cache, no-store")
			c.Header("Connection", "keep-alive")
			c.Header("X-Accel-Buffering", "no")
			c.Status(http.StatusOK)

			rc := http.NewResponseController(c.Writer)
			job.Stream(ctx, func(event radarjobs.Event) {
				if _, err := fmt.Fprintf(c.Writer, "event: %s\ndata: %s\n\n", event.Kind, event.JSON); err == nil {
					_ = rc.Flush()
				}
			})
		})

		r.POST("/api/radar/tick", func(c *gin.Context) {
			c.Header("Cache-Control", "no-store")
			var req struct {
				MasterID    string `json:"master_id"`
				SessionMode string `json:"session_mode"`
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
		})

		r.GET("/api/radar/history", func(c *gin.Context) {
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
		})
	}

	if deps.Watchlist != nil {
		r.GET("/api/watchlist", func(c *gin.Context) {
			items, err := deps.Watchlist.ListWatchlist(c.Request.Context())
			if err != nil {
				c.Status(http.StatusInternalServerError)
				return
			}
			c.JSON(http.StatusOK, items)
		})

		r.POST("/api/watchlist", func(c *gin.Context) {
			var req struct {
				Query      string  `json:"query"`
				Code       string  `json:"code"`
				Name       string  `json:"name"`
				Status     string  `json:"status"`
				CostPrice  float64 `json:"cost_price"`
				EntryNote  string  `json:"entry_note"`
				CreateOnly bool    `json:"create_only"`
			}
			c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 4096)
			if c.ContentType() != "application/json" || c.ShouldBindJSON(&req) != nil {
				c.JSON(http.StatusBadRequest, gin.H{"error": "自选股请求格式无效"})
				return
			}
			query := strings.TrimSpace(req.Query)
			if query == "" {
				query = strings.TrimSpace(req.Code)
			}
			if query == "" {
				c.JSON(http.StatusBadRequest, gin.H{"error": "请输入 6 位股票代码、名称或俗称"})
				return
			}

			var stock market.StockInfo
			code := market.ExtractCode(query)
			if req.CreateOnly && code == query && strings.TrimSpace(req.Name) != "" {
				stock = market.StockInfo{Code: code, Market: market.MarketPrefix(code), Name: strings.TrimSpace(req.Name)}
			} else if deps.MarketClient != nil {
				reqID := requestIDFrom(c.Request.Context())
				resolveCtx, cancel := context.WithTimeout(utils.WithRequestID(c.Request.Context(), reqID), 6*time.Second)
				resolved, err := deps.MarketClient.ResolveStockQuick(resolveCtx, query, deps.Store)
				cancel()
				if err == nil {
					stock = resolved
				} else if code := market.ExtractCode(query); code != "" && strings.TrimSpace(req.Name) != "" {
					stock = market.StockInfo{Code: code, Market: market.MarketPrefix(code), Name: strings.TrimSpace(req.Name)}
				} else {
					c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
					return
				}
			} else if code := market.ExtractCode(query); code != "" {
				name := strings.TrimSpace(req.Name)
				if name == "" {
					name = code
				}
				stock = market.StockInfo{Code: code, Market: market.MarketPrefix(code), Name: name}
			} else {
				c.JSON(http.StatusBadRequest, gin.H{"error": "未识别到有效的 6 位股票代码"})
				return
			}

			item := market.WatchlistItem{
				Code:      stock.Code,
				Market:    stock.Market,
				Name:      stock.Name,
				Status:    req.Status,
				CostPrice: req.CostPrice,
				EntryNote: req.EntryNote,
			}
			var saved market.WatchlistItem
			var err error
			if req.CreateOnly {
				writer, ok := deps.Watchlist.(interface {
					AddWatchlistIfAbsent(context.Context, market.WatchlistItem) (market.WatchlistItem, error)
				})
				if !ok {
					c.JSON(http.StatusServiceUnavailable, gin.H{"error": "自选新增服务暂不可用"})
					return
				}
				saved, err = writer.AddWatchlistIfAbsent(c.Request.Context(), item)
			} else {
				saved, err = deps.Watchlist.UpsertWatchlist(c.Request.Context(), item)
			}
			if err != nil {
				c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
				return
			}
			c.JSON(http.StatusOK, saved)
		})

		r.PATCH("/api/watchlist/:code", func(c *gin.Context) {
			code := market.ExtractCode(c.Param("code"))
			if code == "" {
				c.JSON(http.StatusBadRequest, gin.H{"error": "无效的 6 位股票代码"})
				return
			}
			var req struct {
				Status    string  `json:"status"`
				CostPrice float64 `json:"cost_price"`
				EntryNote string  `json:"entry_note"`
			}
			c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 4096)
			if c.ContentType() != "application/json" || c.ShouldBindJSON(&req) != nil {
				c.JSON(http.StatusBadRequest, gin.H{"error": "自选股更新格式无效"})
				return
			}
			list, err := deps.Watchlist.ListWatchlist(c.Request.Context())
			if err != nil {
				c.Status(http.StatusInternalServerError)
				return
			}
			var target *market.WatchlistItem
			for i := range list {
				if list[i].Code == code {
					target = &list[i]
					break
				}
			}
			if target == nil {
				c.JSON(http.StatusNotFound, gin.H{"error": "自选股不存在"})
				return
			}
			target.Status = req.Status
			target.CostPrice = req.CostPrice
			target.EntryNote = req.EntryNote
			saved, err := deps.Watchlist.UpsertWatchlist(c.Request.Context(), *target)
			if err != nil {
				c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
				return
			}
			c.JSON(http.StatusOK, saved)
		})

		r.DELETE("/api/watchlist/:code", func(c *gin.Context) {
			code := market.ExtractCode(c.Param("code"))
			if code == "" {
				c.JSON(http.StatusBadRequest, gin.H{"error": "无效的 6 位股票代码"})
				return
			}
			if err := deps.Watchlist.DeleteWatchlist(c.Request.Context(), code); err != nil {
				if errors.Is(err, knowledge.ErrMissing) {
					c.Status(http.StatusNotFound)
					return
				}
				c.Status(http.StatusInternalServerError)
				return
			}
			c.Status(http.StatusNoContent)
		})
	}

	if deps.Portfolio != nil {
		r.GET("/api/portfolio/account", func(c *gin.Context) {
			prof, err := deps.Portfolio.GetAccountProfile(c.Request.Context())
			if err != nil {
				c.Status(http.StatusInternalServerError)
				return
			}
			c.JSON(http.StatusOK, prof)
		})

		r.PUT("/api/portfolio/account", func(c *gin.Context) {
			var req struct {
				TotalCapital   float64  `json:"total_capital"`
				CommissionRate *float64 `json:"commission_rate"`
				MinCommission  *float64 `json:"min_commission"`
				StampDutyRate  *float64 `json:"stamp_duty_rate"`
			}
			c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 2048)
			if c.ContentType() != "application/json" || c.ShouldBindJSON(&req) != nil {
				c.JSON(http.StatusBadRequest, gin.H{"error": "账户总资金与费率格式无效"})
				return
			}
			cur, _ := deps.Portfolio.GetAccountProfile(c.Request.Context())
			cur.TotalCapital = req.TotalCapital
			if req.CommissionRate != nil {
				cur.CommissionRate = *req.CommissionRate
			}
			if req.MinCommission != nil {
				cur.MinCommission = *req.MinCommission
			}
			if req.StampDutyRate != nil {
				cur.StampDutyRate = *req.StampDutyRate
			}
			saved, err := deps.Portfolio.SaveAccountProfile(c.Request.Context(), cur)
			if err != nil {
				c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
				return
			}
			c.JSON(http.StatusOK, saved)
		})

		r.GET("/api/portfolio/trades", func(c *gin.Context) {
			list, err := deps.Portfolio.ListPositionTrades(c.Request.Context(), c.Query("code"))
			if err != nil {
				c.Status(http.StatusInternalServerError)
				return
			}
			c.JSON(http.StatusOK, list)
		})

		r.POST("/api/portfolio/trades", func(c *gin.Context) {
			var req struct {
				Code      string  `json:"code"`
				Query     string  `json:"query"`
				Name      string  `json:"name"`
				Side      string  `json:"side"`
				Lots      int     `json:"lots"`
				Price     float64 `json:"price"`
				Fee       float64 `json:"fee"`
				TradeTime string  `json:"trade_time"`
				IsInitial bool    `json:"is_initial"`
				Tag       string  `json:"tag"`
				Note      string  `json:"note"`
			}
			c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 4096)
			if c.ContentType() != "application/json" || c.ShouldBindJSON(&req) != nil {
				c.JSON(http.StatusBadRequest, gin.H{"error": "交易流水请求格式无效"})
				return
			}
			code := market.ExtractCode(req.Code)
			name := strings.TrimSpace(req.Name)
			if code == "" || name == "" {
				q := strings.TrimSpace(req.Query)
				if q == "" {
					q = strings.TrimSpace(req.Code)
				}
				if q != "" && deps.MarketClient != nil {
					reqID := requestIDFrom(c.Request.Context())
					resolveCtx, cancel := context.WithTimeout(utils.WithRequestID(c.Request.Context(), reqID), 6*time.Second)
					resolved, err := deps.MarketClient.ResolveStockQuick(resolveCtx, q, deps.Store)
					cancel()
					if err == nil {
						code = resolved.Code
						if name == "" {
							name = resolved.Name
						}
					}
				}
				if code == "" {
					code = market.ExtractCode(q)
				}
				if name == "" {
					name = code
				}
			}

			saved, err := deps.Portfolio.AddPositionTrade(c.Request.Context(), market.PositionTrade{
				Code:      code,
				Name:      name,
				Side:      req.Side,
				Lots:      req.Lots,
				Price:     req.Price,
				Fee:       req.Fee,
				TradeTime: req.TradeTime,
				IsInitial: req.IsInitial,
				Tag:       req.Tag,
				Note:      req.Note,
			})
			if err != nil {
				c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
				return
			}
			trades, _ := deps.Portfolio.ListPositionTrades(c.Request.Context(), saved.Code)
			prof, _ := deps.Portfolio.GetAccountProfile(c.Request.Context())
			var watch []market.WatchlistItem
			if deps.Watchlist != nil {
				watch, _ = deps.Watchlist.ListWatchlist(c.Request.Context())
			}
			today := market.ShanghaiNow().Format("2006-01-02")
			c.JSON(http.StatusOK, gin.H{
				"trade":     saved,
				"trades":    trades,
				"summary":   market.ComputePositionSummary(saved.Code, trades, today, 0, 0, prof),
				"watchlist": watch,
			})
		})

		r.PUT("/api/portfolio/trades/:id", func(c *gin.Context) {
			id := strings.TrimSpace(c.Param("id"))
			if id == "" {
				c.JSON(http.StatusBadRequest, gin.H{"error": "无效的流水 ID"})
				return
			}
			var req struct {
				Side      string  `json:"side"`
				Lots      int     `json:"lots"`
				Price     float64 `json:"price"`
				Fee       float64 `json:"fee"`
				TradeTime string  `json:"trade_time"`
				IsInitial bool    `json:"is_initial"`
				Tag       string  `json:"tag"`
				Note      string  `json:"note"`
			}
			c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 4096)
			if c.ContentType() != "application/json" || c.ShouldBindJSON(&req) != nil {
				c.JSON(http.StatusBadRequest, gin.H{"error": "流水更新格式无效"})
				return
			}
			saved, err := deps.Portfolio.UpdatePositionTrade(c.Request.Context(), market.PositionTrade{
				ID:        id,
				Side:      req.Side,
				Lots:      req.Lots,
				Price:     req.Price,
				Fee:       req.Fee,
				TradeTime: req.TradeTime,
				IsInitial: req.IsInitial,
				Tag:       req.Tag,
				Note:      req.Note,
			})
			if err != nil {
				if errors.Is(err, knowledge.ErrMissing) {
					c.Status(http.StatusNotFound)
					return
				}
				c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
				return
			}
			var watch []market.WatchlistItem
			if deps.Watchlist != nil {
				watch, _ = deps.Watchlist.ListWatchlist(c.Request.Context())
			}
			c.JSON(http.StatusOK, gin.H{
				"trade":     saved,
				"watchlist": watch,
			})
		})

		r.DELETE("/api/portfolio/trades/:id", func(c *gin.Context) {
			id := strings.TrimSpace(c.Param("id"))
			if id == "" {
				c.JSON(http.StatusBadRequest, gin.H{"error": "无效的流水 ID"})
				return
			}
			if err := deps.Portfolio.DeletePositionTrade(c.Request.Context(), id); err != nil {
				if errors.Is(err, knowledge.ErrMissing) {
					c.Status(http.StatusNotFound)
					return
				}
				c.Status(http.StatusInternalServerError)
				return
			}
			c.Status(http.StatusNoContent)
		})
	}

	r.GET("/api/metrics/market", func(c *gin.Context) {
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
	})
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
