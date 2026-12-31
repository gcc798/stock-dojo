package main

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"testing"
	"time"
)

type observedListener struct {
	net.Listener               // 底层测试监听器
	closed       chan struct{} // 监听器关闭时通知测试的通道
}

func (l observedListener) Close() error {
	err := l.Listener.Close()
	if err == nil {
		close(l.closed)
	}
	return err
}

func TestServeGracefullyDrainsAcceptedRequest(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	socket := observedListener{Listener: listener, closed: make(chan struct{})}
	started, release := make(chan struct{}), make(chan struct{})
	defer func() {
		select {
		case <-release:
		default:
			close(release)
		}
	}()
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(started)
		<-release
		_, _ = io.WriteString(w, "done")
	})}
	done := make(chan error, 1)
	go func() { done <- serveGracefully(ctx, server, socket) }()
	requestDone := make(chan error, 1)
	go func() {
		client := &http.Client{Timeout: 2 * time.Second}
		resp, err := client.Get("http://" + listener.Addr().String())
		if err == nil {
			raw, readErr := io.ReadAll(resp.Body)
			resp.Body.Close()
			err = readErr
			if err == nil && (resp.StatusCode != 200 || string(raw) != "done") {
				err = errors.New("在途请求未取得完整响应")
			}
		}
		requestDone <- err
	}()
	await := func(ch <-chan struct{}, message string) {
		t.Helper()
		select {
		case <-ch:
		case <-time.After(time.Second):
			t.Fatal(message)
		}
	}
	await(started, "请求未进入处理器")
	cancel()
	await(socket.closed, "停机后仍未关闭监听端口")
	select {
	case err := <-done:
		t.Fatalf("处理器仍在工作时服务已经退出: %v", err)
	default:
	}
	close(release)
	for _, result := range []<-chan error{requestDone, done} {
		select {
		case err := <-result:
			if err != nil {
				t.Fatal(err)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("停机等待超时")
		}
	}
}
