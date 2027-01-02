package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"stock-dojo/internal/agent"
	"stock-dojo/internal/knowledge"
	"stock-dojo/internal/retrieval"
)

func TestPublicHTTPAccessProtectsReadsWritesAndStreams(t *testing.T) {
	// origin 联调测试允许的公开来源
	const origin = "https://dojo.example.com"
	access, err := httpAccessFrom("127.0.0.1:8787", func(name, fallback string) string {
		switch name {
		case "STOCK_DOJO_PUBLIC_ORIGIN":
			return origin
		case "STOCK_DOJO_ACCESS_PASSWORD":
			return "test-password"
		default:
			return fallback
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	handler := newRouter(serverDeps{
		HTTPAccess: access, Tools: agent.NewToolRegistry(), Skills: agent.DefaultSkills(false), Mind: knowledge.DefaultMind(),
		Inference: retrieval.Inference{Provider: "deepseek"},
	})
	for _, tc := range []struct {
		method, path, requestOrigin string // 该用例的HTTP方法，待检查路由的请求路径，测试请求声明的浏览器来源
		auth                        bool   // 是否附加测试认证
		want                        int    // 该用例预期的结果
	}{
		{"GET", "/", "", false, http.StatusUnauthorized},
		{"GET", "/api/history", "", false, http.StatusUnauthorized},
		{"PUT", "/api/history", origin, false, http.StatusUnauthorized},
		{"GET", "/api/traces", "", false, http.StatusUnauthorized},
		{"POST", "/api/chat/stream", origin, false, http.StatusUnauthorized},
		{"POST", "/api/chat/stream", "https://other.example.com", true, http.StatusForbidden},
		{"POST", "/api/chat/stream", origin, true, http.StatusOK},
	} {
		req := httptest.NewRequest(tc.method, tc.path, strings.NewReader("{\"question\":\"测试\"}"))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", tc.requestOrigin)
		if tc.auth {
			req.SetBasicAuth("dojo", "test-password")
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		if w.Code != tc.want {
			t.Fatalf("%s %s origin=%q: 状态 %d [%s]，预期 %d", tc.method, tc.path, tc.requestOrigin, w.Code, w.Body, tc.want)
		}
		if tc.auth && tc.want == http.StatusOK && (!w.Flushed || !strings.Contains(w.Body.String(), "event: done")) {
			t.Fatal("认证后的同源请求未保持 SSE 刷新")
		}
	}
	if _, err := httpAccessFrom("0.0.0.0:8787", func(_, fallback string) string { return fallback }); err == nil {
		t.Fatal("不应允许监听公开明文地址")
	}
}
