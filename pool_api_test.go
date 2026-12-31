package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"stock-dojo/internal/market"
	"stock-dojo/internal/pools"
	"stock-dojo/internal/store"
)

func TestPoolHTTPBoardAndRiskOptionsAreIndependent(t *testing.T) {
	db, err := store.Open(t.Context(), ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	// date 测试使用的固定交易日
	const date = "2026-12-29"
	if err := db.SavePoolSync(t.Context(), []store.DailyTopicSnapshot{
		{Date: date, Type: "db"},
		{Date: date, Type: "zt", Items: []store.DailyTopicItem{
			{PoolStock: market.PoolStock{Code: "600000", Name: "主板样本"}},
			{PoolStock: market.PoolStock{Code: "000001", Name: "ST样本", IsST: true}},
			{PoolStock: market.PoolStock{Code: "300001", Name: "创业板样本"}},
		}},
	}, nil); err != nil {
		t.Fatal(err)
	}
	handler := newRouter(serverDeps{Store: db, Pools: &pools.Service{Store: db}})
	for _, tc := range []struct {
		args string // 测试发送的URL查询参数
		want int    // 该用例预期的结果
	}{{"", 1}, {"&board=all", 2}, {"&include_st=1", 2}, {"&board=all&include_st=1", 3}} {
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, httptest.NewRequest(http.MethodGet, "/api/pools/daily?type=zt"+tc.args, nil))
		var rows []pools.DailyView
		if err := json.Unmarshal(res.Body.Bytes(), &rows); err != nil || res.Code != http.StatusOK || len(rows) != tc.want {
			t.Fatalf("票池查询范围 %q: %d %s %v", tc.args, res.Code, res.Body, err)
		}
	}
}
