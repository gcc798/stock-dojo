package main

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync/atomic"
	"time"

	"github.com/gin-gonic/gin"

	"stock-dojo/internal/utils"
)

var reqSeq atomic.Uint64

func nextRequestID() string {
	return fmt.Sprintf("r-%04d", reqSeq.Add(1))
}

func requestIDFrom(ctx context.Context) string {
	if id := utils.RequestID(ctx); id != "" {
		return id
	}
	return nextRequestID()
}

// apiAccessLogger 为所有 /api/ 后端接口注入链路 req_id，并在每次请求处理完毕时打印 method、url、状态码与耗时日志。
func apiAccessLogger() gin.HandlerFunc {
	return func(c *gin.Context) {
		if !strings.HasPrefix(c.Request.URL.Path, "/api/") {
			c.Next()
			return
		}
		started := time.Now()
		reqID := nextRequestID()
		c.Request = c.Request.WithContext(utils.WithRequestID(c.Request.Context(), reqID))

		c.Next()

		elapsedMS := fmt.Sprintf("%.2f", float64(time.Since(started).Microseconds())/1000.0)
		status := c.Writer.Status()
		rawURL := c.Request.URL.RequestURI()
		if rawURL == "" {
			rawURL = c.Request.URL.Path
		}
		attrs := []any{
			"req_id", reqID,
			"method", c.Request.Method,
			"url", rawURL,
			"status", status,
			"duration_ms", elapsedMS,
		}
		switch {
		case status >= http.StatusInternalServerError:
			slog.Error("接口请求", attrs...)
		case status >= http.StatusBadRequest:
			slog.Warn("接口请求", attrs...)
		default:
			slog.Info("接口请求", attrs...)
		}
	}
}

func securityHeaders(publicOrigin string) gin.HandlerFunc {
	return func(c *gin.Context) {
		if c.Request.Header.Get("Sec-Fetch-Site") == "cross-site" {
			c.AbortWithStatus(http.StatusForbidden)
			return
		}
		allowed := publicOrigin
		if allowed == "" {
			allowed = "http://" + c.Request.Host
		}
		if origin := c.Request.Header.Get("Origin"); origin != "" && origin != allowed {
			c.AbortWithStatus(http.StatusForbidden)
			return
		}
		c.Header("Cache-Control", "no-store")
		c.Header("Content-Security-Policy", "default-src 'self'; frame-ancestors 'none'")
		c.Next()
	}
}
