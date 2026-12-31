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

func watchlistRoutes(r *gin.Engine, deps serverDeps) {
	if deps.Watchlist == nil {
		return
	}
	r.GET("/api/watchlist", listWatchlistHandler(deps))
	r.POST("/api/watchlist", createWatchlistHandler(deps))
	r.PATCH("/api/watchlist/:code", updateWatchlistHandler(deps))
	r.DELETE("/api/watchlist/:code", deleteWatchlistHandler(deps))
}

func listWatchlistHandler(deps serverDeps) gin.HandlerFunc {
	return func(c *gin.Context) {
		items, err := deps.Watchlist.ListWatchlist(c.Request.Context())
		if err != nil {
			c.Status(http.StatusInternalServerError)
			return
		}
		c.JSON(http.StatusOK, items)
	}
}

func createWatchlistHandler(deps serverDeps) gin.HandlerFunc {
	return func(c *gin.Context) {
		var req struct {
			Query      string  `json:"query"`       // 用于检索或精确匹配的输入文本
			Code       string  `json:"code"`        // 对应的业务状态码或标的标识
			Name       string  `json:"name"`        // 对象名称或证券简称
			Status     string  `json:"status"`      // 业务记录状态或供应商业务状态码
			CostPrice  float64 `json:"cost_price"`  // 记录中的每股持仓成本
			EntryNote  string  `json:"entry_note"`  // 用户对自选标的的观察备注
			CreateOnly bool    `json:"create_only"` // 仅新增缺失自选，保留已有自选记录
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
	}
}

func updateWatchlistHandler(deps serverDeps) gin.HandlerFunc {
	return func(c *gin.Context) {
		code := market.ExtractCode(c.Param("code"))
		if code == "" {
			c.JSON(http.StatusBadRequest, gin.H{"error": "无效的 6 位股票代码"})
			return
		}
		var req struct {
			Status    string  `json:"status"`     // 业务记录状态或供应商业务状态码
			CostPrice float64 `json:"cost_price"` // 记录中的每股持仓成本
			EntryNote string  `json:"entry_note"` // 用户对自选标的的观察备注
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
	}
}

func deleteWatchlistHandler(deps serverDeps) gin.HandlerFunc {
	return func(c *gin.Context) {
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
	}
}
