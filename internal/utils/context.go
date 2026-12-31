// Package utils 提供有界并发协程池、轻量速率平滑以及第三方调用耗时可观测工具。
package utils

import (
	"context"
	"strings"
)

type reqIDContextKey struct{}

// WithRequestID 将链路请求标识写入 Context，便于协程池与底层第三方 HTTP 调用串联同一请求日志。
func WithRequestID(ctx context.Context, reqID string) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	reqID = strings.TrimSpace(reqID)
	if reqID == "" {
		return ctx
	}
	return context.WithValue(ctx, reqIDContextKey{}, reqID)
}

// RequestID 从 Context 中提取链路请求标识；未设置时返回空字符串。
func RequestID(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	if v, ok := ctx.Value(reqIDContextKey{}).(string); ok {
		return v
	}
	return ""
}
