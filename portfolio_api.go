package main

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"stock-dojo/internal/knowledge"
	"stock-dojo/internal/market"
	"stock-dojo/internal/utils"
)

func portfolioRoutes(r *gin.Engine, deps serverDeps) {
	if deps.Portfolio == nil {
		return
	}
	r.GET("/api/portfolio/account", getPortfolioAccountHandler(deps))
	r.PUT("/api/portfolio/account", savePortfolioAccountHandler(deps))
	r.GET("/api/portfolio/trades", listPortfolioTradesHandler(deps))
	r.POST("/api/portfolio/trades", createPortfolioTradeHandler(deps))
	r.PUT("/api/portfolio/trades/:id", updatePortfolioTradeHandler(deps))
	r.DELETE("/api/portfolio/trades/:id", deletePortfolioTradeHandler(deps))
}

func getPortfolioAccountHandler(deps serverDeps) gin.HandlerFunc {
	return func(c *gin.Context) {
		prof, err := deps.Portfolio.GetAccountProfile(c.Request.Context())
		if err != nil {
			c.Status(http.StatusInternalServerError)
			return
		}
		c.JSON(http.StatusOK, prof)
	}
}

func savePortfolioAccountHandler(deps serverDeps) gin.HandlerFunc {
	return func(c *gin.Context) {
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
	}
}

func listPortfolioTradesHandler(deps serverDeps) gin.HandlerFunc {
	return func(c *gin.Context) {
		list, err := deps.Portfolio.ListPositionTrades(c.Request.Context(), c.Query("code"))
		if err != nil {
			c.Status(http.StatusInternalServerError)
			return
		}
		c.JSON(http.StatusOK, list)
	}
}

func createPortfolioTradeHandler(deps serverDeps) gin.HandlerFunc {
	return func(c *gin.Context) {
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
	}
}

func updatePortfolioTradeHandler(deps serverDeps) gin.HandlerFunc {
	return func(c *gin.Context) {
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
	}
}

func deletePortfolioTradeHandler(deps serverDeps) gin.HandlerFunc {
	return func(c *gin.Context) {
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
	}
}
