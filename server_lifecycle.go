package main

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"time"

	"stock-dojo/internal/infra"
)

// httpShutdownTimeout 服务关闭时等待在途HTTP请求的宽限期
const httpShutdownTimeout = 5 * time.Second

// serveGracefully 使用已经绑定的端口开始服务。停止接单后先排空 HTTP，再交还后台及存储的生命周期管理。
func serveGracefully(ctx context.Context, server *http.Server, listener net.Listener, startupAttrs ...any) error {
	var requests infra.TaskDrain
	handler := server.Handler
	if handler == nil {
		handler = http.DefaultServeMux
	}
	server.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		done, ok := requests.Begin()
		if !ok {
			http.Error(w, http.StatusText(http.StatusServiceUnavailable), http.StatusServiceUnavailable)
			return
		}
		defer done()
		handler.ServeHTTP(w, r)
	})
	done := make(chan error, 1)
	go func() { done <- server.Serve(listener) }()
	slog.Info("服务已启动", startupAttrs...)

	var serveErr error
	select {
	case serveErr = <-done:
		done = nil
	case <-ctx.Done():
		slog.Info("服务正在关闭", "reason", "收到中断信号")
	}
	timeout, cancel := context.WithTimeout(context.Background(), httpShutdownTimeout)
	defer cancel()
	shutdownErr := server.Shutdown(timeout)
	if shutdownErr != nil {
		// 关闭仍在工作的连接，使请求上下文取消，再等待处理器释放共享资源。
		shutdownErr = errors.Join(shutdownErr, server.Close())
	}
	if done != nil {
		serveErr = <-done
	}
	requests.StopAndWait()
	if errors.Is(serveErr, http.ErrServerClosed) {
		serveErr = nil
	}
	return errors.Join(serveErr, shutdownErr)
}
