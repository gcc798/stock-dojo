package main

import (
	"slices"
	"testing"

	"github.com/gin-gonic/gin"

	"stock-dojo/internal/pools"
	"stock-dojo/internal/radar"
	"stock-dojo/internal/store"
)

func TestHTTPRouteContract(t *testing.T) {
	db, err := store.Open(t.Context(), ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	router := newRouter(serverDeps{
		Store: db, Watchlist: db, Portfolio: db, Radar: &radar.Service{}, Pools: &pools.Service{},
	}).(*gin.Engine)
	want := []string{
		"DELETE /api/history/:id", "DELETE /api/memories/:id", "DELETE /api/portfolio/trades/:id",
		"DELETE /api/traces", "DELETE /api/watchlist/:code",
		"GET /", "GET /favicon.ico", "GET /assets/*filepath", "HEAD /assets/*filepath",
		"GET /api/catalog", "GET /api/history", "GET /api/history/:id", "GET /api/market/health", "GET /api/memories", "GET /api/metrics/market",
		"GET /api/outcomes/signals", "GET /api/outcomes/stats",
		"GET /api/pools/daily", "GET /api/pools/overview", "GET /api/portfolio/account", "GET /api/portfolio/trades",
		"GET /api/radar/history", "GET /api/radar/latest", "GET /api/strategies",
		"GET /api/traces", "GET /api/traces/:id", "GET /api/traces/sessions", "GET /api/traces/stats", "GET /api/watchlist",
		"PATCH /api/history/:id", "PATCH /api/watchlist/:code",
		"POST /api/ask", "POST /api/chat/stream", "POST /api/compare", "POST /api/memories", "POST /api/outcomes/evaluate",
		"POST /api/pools/ai-screen", "POST /api/pools/rolling/:code/status", "POST /api/pools/sync",
		"POST /api/portfolio/trades", "POST /api/radar/quotes/:code", "POST /api/radar/refresh", "POST /api/radar/tick", "POST /api/watchlist",
		"PUT /api/history", "PUT /api/portfolio/account", "PUT /api/portfolio/trades/:id", "PUT /api/traces/:id/feedback",
	}
	var got []string
	for _, route := range router.Routes() {
		got = append(got, route.Method+" "+route.Path)
	}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("HTTP 路由契约变化:\n得到 %v\n预期 %v", got, want)
	}
}
