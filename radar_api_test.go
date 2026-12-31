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
			case strings.Contains(u, "searchapi.eastmoney.com"):
				body = `{"QuotationCodeTable":{"Data":[{"Code":"300059","Name":"东方财富","Classify":"AStock","MarketType":"2"}]}}`
			case strings.Contains(u, "qt.gtimg.cn"):
				body = `v_sh000001="1~上证指数~000001~3400~3380~3385~0~0~0~0~0~0~0~0~0~0~0~0~0~0~0~0~0~0~0~0~0~0~0~0~0~0~0.59~3410~3375~0~0~50000000~0~0~0~0~0~0~0~0~0~0~0~1.0";`
			case strings.Contains(u, "getTopicZTPool"):
				body = `{"data":{"tc":35,"pool":[{"c":"002896","m":0,"n":"中大力德","p":42000,"zdp":10.0,"amount":850000000,"ltsz":6000000000,"turnoverratio":11.2,"fund":110000000,"fbt":"093600","lbc":2,"zbc":0,"hybk":"机器人"}]}}`
			case strings.Contains(u, "getTopicZBPool"):
				body = `{"data":{"tc":6,"pool":[]}}`
			case strings.Contains(u, "getTopicDTPool"):
				body = `{"data":{"tc":2}}`
			case strings.Contains(u, "m:90+t:3") || strings.Contains(u, "m:90+t:2"):
				body = `{"data":{"diff":[{"f12":"BK100","f14":"机器人","f3":4.1,"f62":1800000000,"f128":"中大力德","f140":"002896","f136":10.0}]}}`
			case strings.Contains(u, "ulist.np/get") || strings.Contains(u, "clist/get"):
				body = `{"data":{"diff":[{"f2":22.0,"f3":3.0,"f6":3600000000,"f8":4.5,"f9":30.0,"f10":1.5,"f12":"300059","f13":0,"f14":"东方财富","f15":22.3,"f16":21.2,"f17":21.4,"f18":21.36,"f21":300000000000,"f62":180000000,"f100":"证券"}]}}`
			case strings.Contains(u, "trends2/get"):
				body = `{"data":{"preClose":21.36,"trends":["2026-12-29 09:30,21.4,21.6,21.7,21.3,1000,2160000,21.5"]}}`
			case strings.Contains(u, "kline/get"):
				body = `{"data":{"klines":["2026-12-26,21.0,21.36,21.5,20.9,1400,2800000000,2.5,1.5,0.32,4.0"]}}`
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
	if metricsRes.Code != http.StatusOK || !strings.Contains(metricsRes.Body.String(), "eastmoney") {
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
