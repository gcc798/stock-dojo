package main

import (
	"fmt"
	"net/http"

	"github.com/gin-gonic/gin"
)

// startEventStream 声明 SSE 响应，每次写入完整帧后立即刷新。
func startEventStream(c *gin.Context) func(event string, raw []byte) {
	c.Header("Content-Type", "text/event-stream; charset=utf-8")
	c.Header("Cache-Control", "no-cache, no-store")
	c.Header("Connection", "keep-alive")
	c.Header("X-Accel-Buffering", "no")
	c.Status(http.StatusOK)

	rc := http.NewResponseController(c.Writer)
	return func(event string, raw []byte) {
		// 客户端断开由调用方的请求上下文感知。
		if _, err := fmt.Fprintf(c.Writer, "event: %s\ndata: %s\n\n", event, raw); err == nil {
			_ = rc.Flush()
		}
	}
}
