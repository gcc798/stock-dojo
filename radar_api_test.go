package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"stock-dojo/internal/knowledge"
	"stock-dojo/internal/market"
	"stock-dojo/internal/radar"
	"stock-dojo/internal/radarjobs"
	"stock-dojo/internal/store"
	"stock-dojo/internal/tsstore"
)

type testRoundTripper func(*http.Request) (*http.Response, error)

func (f testRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func TestRadarAndWatchlistRoutes(t *testing.T) {
	db, err := store.Open(t.Context(), ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	ts, err := tsstore.Open(t.Context(), ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer ts.Close()

	mc := market.NewClient()
	var remoteCalls atomic.Int64
	restore := mc.SetHTTPClientForTest(&http.Client{
		Transport: testRoundTripper(func(req *http.Request) (*http.Response, error) {
			remoteCalls.Add(1)
			u := req.URL.String()
			body := `{}`
			switch {
			case strings.Contains(u, "smartbox.gtimg.cn"):
				body = `v_hint="sz~300059~\u4e1c\u65b9\u8d22\u5bcc~dfcf~GP-A"`
			case strings.Contains(u, "qt.gtimg.cn/q=sh000001"):
				body = `v_sh000001="1~上证指数~000001~3400~3380~3385~0~0~0~0~0~0~0~0~0~0~0~0~0~0~0~0~0~0~0~0~0~0~0~0~20261229150000~0~0.59~3410~3375~0~0~50000000~0~0~0~0~0~0~0~0~0~0~0~1.0";`
			case strings.Contains(u, "qt.gtimg.cn/q=sz300059"):
				body = `v_sz300059="51~东方财富~300059~22.0~21.36~21.4~0~0~0~0~0~0~0~0~0~0~0~0~0~0~0~0~0~0~0~0~0~0~0~0~20261229150000~0~3.0~22.3~21.2~0~0~360000~4.5~30.0~0~0~0~0~300.0~0~0~0~0~1.5";`
			case strings.Contains(u, "fqkline/get"):
				body = `{"code":0,"data":{"sz300059":{"qfqday":[["2026-12-26","21.0","21.36","21.5","20.9","1400"]]}}}`
			case strings.Contains(u, "minute/query"):
				body = `{"code":0,"data":{"sz300059":{"data":{"date":"20261229","data":["0930 21.60 1000 2160000.00"]},"qt":{"sz300059":["51","东方财富","300059","21.60","21.36"]}}}}`
			}
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     make(http.Header),
				Body:       io.NopCloser(strings.NewReader(body)),
			}, nil
		}),
	})
	defer restore()

	masters := knowledge.NewMasterRegistry(knowledge.DefaultMaster())
	radarSvc := &radar.Service{
		Masters:      masters,
		MarketClient: mc,
		Registry:     db,
		Watchlist:    db,
		RadarStore:   db,
		TSStore:      ts,
		Profiles:     radar.NewProfileLoader("masters"),
	}
	jobs := radarjobs.New(t.Context(), radarSvc, radarjobs.Config{PollIntervalSeconds: 10})
	defer jobs.Close()
	handler := newRouter(serverDeps{
		Store:        db,
		Watchlist:    db,
		RadarStore:   db,
		MarketClient: mc,
		TSStore:      ts,
		Radar:        radarSvc,
		RadarJobs:    jobs,
		Masters:      masters,
	})

	// 1：添加自选股（验证俗称/简称核验与持久化）。
	addReq := httptest.NewRequest(http.MethodPost, "/api/watchlist", strings.NewReader(`{"query":"东财","status":"holding","cost_price":20.0,"entry_note":"券商观察"}`))
	addReq.Header.Set("Content-Type", "application/json")
	addRes := httptest.NewRecorder()
	handler.ServeHTTP(addRes, addReq)
	if addRes.Code != http.StatusOK {
		t.Fatalf("添加自选失败: code=%d body=%s", addRes.Code, addRes.Body.String())
	}

	// 2：触发 SSE 看板快刷，验证 objective 与 done 事件正常返回。
	refReq := httptest.NewRequest(http.MethodPost, "/api/radar/refresh", strings.NewReader(`{"master_id":"laiquyouxin","mode":"fast"}`))
	refReq.Header.Set("Content-Type", "application/json")
	refRes := httptest.NewRecorder()
	handler.ServeHTTP(refRes, refReq)
	sseBody := refRes.Body.String()
	if refRes.Code != http.StatusOK || !strings.Contains(sseBody, "event: objective") || !strings.Contains(sseBody, "event: done") {
		t.Fatalf("看板 SSE 刷新异常: code=%d body=%s", refRes.Code, sseBody)
	}

	// 3：查询最新看板和兼容接口，确认都不拉取行情。
	beforeRead := remoteCalls.Load()
	latestRes := httptest.NewRecorder()
	handler.ServeHTTP(latestRes, httptest.NewRequest(http.MethodGet, "/api/radar/latest?master=laiquyouxin", nil))
	var latestPayload map[string]any
	if latestRes.Code != http.StatusOK || json.Unmarshal(latestRes.Body.Bytes(), &latestPayload) != nil || latestPayload["report"] == nil {
		t.Fatalf("读取最新看板失败: code=%d body=%s", latestRes.Code, latestRes.Body.String())
	}

	tickReq := httptest.NewRequest(http.MethodPost, "/api/radar/tick", strings.NewReader(`{"master_id":"laiquyouxin"}`))
	tickReq.Header.Set("Content-Type", "application/json")
	tickRes := httptest.NewRecorder()
	handler.ServeHTTP(tickRes, tickReq)
	if tickRes.Code != http.StatusOK || !strings.Contains(tickRes.Body.String(), `"run_id"`) || remoteCalls.Load() != beforeRead {
		t.Fatalf("兼容或最新快照接口异常: status=%d 上游请求前后 %d/%d", tickRes.Code, beforeRead, remoteCalls.Load())
	}

	metricsRes := httptest.NewRecorder()
	handler.ServeHTTP(metricsRes, httptest.NewRequest(http.MethodGet, "/api/metrics/market", nil))
	if metricsRes.Code != http.StatusOK || !strings.Contains(metricsRes.Body.String(), "tencent") {
		t.Fatalf("读取接口耗时监控失败: code=%d body=%s", metricsRes.Code, metricsRes.Body.String())
	}

	// 4：切换自选状态并删除。
	patchReq := httptest.NewRequest(http.MethodPatch, "/api/watchlist/300059", strings.NewReader(`{"status":"watching","cost_price":0,"entry_note":"已清仓继续跟踪"}`))
	patchReq.Header.Set("Content-Type", "application/json")
	patchRes := httptest.NewRecorder()
	handler.ServeHTTP(patchRes, patchReq)
	if patchRes.Code != http.StatusOK {
		t.Fatalf("更新自选失败: code=%d body=%s", patchRes.Code, patchRes.Body.String())
	}

	delRes := httptest.NewRecorder()
	handler.ServeHTTP(delRes, httptest.NewRequest(http.MethodDelete, "/api/watchlist/300059", nil))
	if delRes.Code != http.StatusNoContent {
		t.Fatalf("删除自选失败: code=%d", delRes.Code)
	}
}
