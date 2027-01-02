package radarjobs

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"stock-dojo/internal/knowledge"
	"stock-dojo/internal/market"
	"stock-dojo/internal/radar"
	"stock-dojo/internal/store"
	"stock-dojo/internal/utils"
)

type transportFunc func(*http.Request) (*http.Response, error)

func (f transportFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func TestScheduledAndManualShareJobAfterSubscriberCancels(t *testing.T) {
	db, err := store.Open(t.Context(), ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	mc := market.NewClient()
	started, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	mc.SetHTTPClientForTest(&http.Client{Transport: transportFunc(func(req *http.Request) (*http.Response, error) {
		once.Do(func() { close(started) })
		select {
		case <-release:
			return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader("{}"))}, nil
		case <-req.Context().Done():
			return nil, req.Context().Err()
		}
	})})
	svc := &radar.Service{Masters: knowledge.NewMasterRegistry(knowledge.DefaultMaster()), MarketClient: mc, RadarStore: db}
	m := New(t.Context(), svc, Config{})
	defer m.Close()
	m.submitScheduled(radar.RefreshRequest{MasterID: knowledge.DefaultMasterID, Mode: "fast"}, true)
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("定时任务未调用行情源")
	}
	req := radar.RefreshRequest{MasterID: knowledge.DefaultMasterID, Mode: "fast"}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	first, err := m.Submit(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	cancel()
	second, err := m.Submit(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	if first != second || first.id != 1 {
		t.Fatal("定时和手动请求未共享同一任务")
	}
	first.Stream(ctx, func(Event) { t.Error("取消的订阅收到事件") })
	close(release)
	ctx, timeout := context.WithTimeout(t.Context(), 5*time.Second)
	defer timeout()
	var last Event
	second.Stream(ctx, func(event Event) { last = event })
	if last.Kind != "error" || !strings.Contains(string(last.JSON), "请稍后重试") {
		t.Fatalf("空行情任务应继续运行并返回明确的失败消息: %+v", last)
	}
}

func TestConfiguredSlotsRespectLunchAndDistinctWindows(t *testing.T) {
	cfg, err := LoadConfig("../../config/radar-jobs.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	location := time.FixedZone("Asia/Shanghai", 8*3600)
	for _, tc := range []struct {
		clock     string // 测试使用的上海时分
		scheduled bool   // 该时分是否预期触发任务
	}{
		{"09:25", false}, {"09:26", true}, {"09:30", true}, {"11:29", true}, {"11:30", false}, {"12:00", false},
		{"13:00", true}, {"14:59", true}, {"15:00", false}, {"15:05", true},
	} {
		at, err := time.ParseInLocation("2006-01-02 15:04", "2026-12-29 "+tc.clock, location)
		if err != nil {
			t.Fatal(err)
		}
		slot := dueSlot(at, cfg.CollectAt, cfg.CollectWindows, time.Duration(cfg.CollectIntervalSeconds)*time.Second)
		if (slot != "") != tc.scheduled {
			t.Errorf("%s: slot=%q", tc.clock, slot)
		}
	}
}

func TestFeishuDeliveryRetriesSameIDAfterRestart(t *testing.T) {
	cfg, err := LoadConfig("")
	if err != nil {
		t.Fatal(err)
	}
	cfg.MasterID = "test"
	cfg.Feishu = FeishuConfig{Enabled: true, DashboardURL: "https://dojo.example/radar", RetryWindowSeconds: 300}
	db, err := store.Open(t.Context(), ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	// SQLite 使用实际登记时间，测试使用其后的固定盘中时点。
	tomorrow := market.ShanghaiNow().AddDate(0, 0, 1)
	now := time.Date(tomorrow.Year(), tomorrow.Month(), tomorrow.Day(), 10, 0, 0, 0, tomorrow.Location())
	var sends atomic.Int32
	var firstID atomic.Value
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/open-apis/auth/v3/tenant_access_token/internal":
			io.WriteString(w, `{"code":0,"tenant_access_token":"stub","expire":7200}`)
		case "/open-apis/im/v1/messages":
			var request map[string]string
			if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
				t.Error(err)
			}
			if r.URL.Query().Get("receive_id_type") != "open_id" || request["receive_id"] != "ou_test" ||
				r.Header.Get("Authorization") != "Bearer stub" || !strings.Contains(request["content"], "600000") {
				t.Errorf("飞书请求不符合私聊协议: %v", request)
			}
			if sends.Add(1) == 1 {
				firstID.Store(request["uuid"])
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			if firstID.Load() != request["uuid"] || request["uuid"] == "" {
				t.Error("重试未复用去重标识")
			}
			io.WriteString(w, `{"code":0}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()
	makeNotifier := func(at time.Time) *FeishuNotifier {
		n, err := NewFeishu(cfg, db, "app", "secret", "ou_test")
		if err != nil {
			t.Fatal(err)
		}
		n.now = func() time.Time { return at }
		n.baseURL = server.URL
		return n
	}
	notify := makeNotifier(now)
	report := radar.Report{
		RunID: "r1", MasterID: "test", MasterName: "测试大师", Mode: "ai", SessionState: "盘中实时",
		TradeDate: now.Format(time.DateOnly), CapturedAt: now.Format(time.DateTime),
		MarketView: &radar.MasterMarketView{Fallback: true, EvaluatedAt: now.Format(time.DateTime)},
		Breadth:    &market.MarketBreadth{TradeDate: now.Format(time.DateOnly)}, Indices: []market.IndexQuote{{Code: "000001", Price: 3000}},
		FocusCodes: []string{"600000"}, Candidates: []radar.CandidateCard{{
			Code: "600000", Name: "测试股", Price: 10,
			Intraday: &market.IntradaySummary{TradeDate: now.Format(time.DateOnly), PointsCount: 2},
			Verdict:  &radar.MasterVerdict{Verdict: "focus", Thesis: "观察条件"},
		}},
	}
	save := func() {
		raw, err := json.Marshal(report)
		if err != nil {
			t.Fatal(err)
		}
		err = notify.SaveReview(t.Context(), knowledge.RadarReportRecord{
			ID: report.RunID, MasterID: report.MasterID, TradeDate: report.TradeDate, Mode: report.Mode, CapturedAt: report.CapturedAt, ReportJSON: string(raw),
		}, &report)
		if err != nil {
			t.Fatal(err)
		}
	}
	dispatch := func(n *FeishuNotifier, now time.Time) {
		if err := n.dispatch(t.Context(), now); err != nil {
			t.Fatal(err)
		}
	}
	save()
	dispatch(notify, now)
	if sends.Load() != 0 {
		t.Fatal("离线降级生成了通知")
	}
	report.MarketView.Fallback = false
	save()
	save()
	dispatch(notify, now)
	if sends.Load() != 1 {
		t.Fatalf("同一机会第一次应只请求一次，实际 %d", sends.Load())
	}
	notify = makeNotifier(now.Add(11 * time.Second))
	dispatch(notify, now.Add(11*time.Second))
	dispatch(notify, now.Add(11*time.Second))
	if sends.Load() != 2 {
		t.Fatalf("应重试一次并记录发送成功，实际 %d", sends.Load())
	}
}

func TestFeishuCircuitAfterRateLimit(t *testing.T) {
	cfg, err := LoadConfig("")
	if err != nil {
		t.Fatal(err)
	}
	cfg.Feishu.Enabled = true
	n, err := NewFeishu(cfg, nil, "app", "secret", "ou_test")
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "90")
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer server.Close()
	n.baseURL = server.URL
	row := store.ProactiveNotification{ID: "test", Recipient: "ou_test", MsgType: "text", Message: "test"}
	if err := n.send(t.Context(), row); err == nil {
		t.Fatal("忽略了飞书限流")
	}
	if err := n.send(t.Context(), row); !errors.Is(err, utils.ErrCircuitOpen) {
		t.Fatalf("限流后应熔断: %v", err)
	}
}

func TestScheduledBusyDoesNotConsumeSlot(t *testing.T) {
	m := New(t.Context(), nil, Config{})
	defer m.cancel()
	req := radar.RefreshRequest{MasterID: "scheduled", Mode: "ai"}
	seen := make(map[string]bool)
	m.active = &Job{masterID: "manual"}
	recordScheduledSlots(seen, m.submitScheduled(req, true), "fixed", "review", "interval", true, true)
	if len(seen) != 0 {
		t.Fatalf("忙碌任务消耗了时段: %v", seen)
	}
	m.active = &Job{masterID: req.MasterID, reviewDecided: true}
	if admission := m.submitScheduled(req, true); admission != scheduledBusy {
		t.Fatalf("已进入重评的任务不能接受新的定时阶段: %s", admission)
	}
	m.active = &Job{masterID: req.MasterID}
	recordScheduledSlots(seen, m.submitScheduled(req, true), "fixed", "review", "interval", true, true)
	if !m.active.wantReview || !m.active.forceCollect || !seen["collect/fixed"] ||
		!seen["collect/interval"] || !seen["review/review"] {
		t.Fatalf("定时采集重评未成功合并: %+v %v", m.active, seen)
	}
}

func TestPoolSyncDueAllowsBoundedRetryAndRestart(t *testing.T) {
	start := time.Date(2026, 12, 28, 15, 15, 0, 0, market.ShanghaiNow().Location())
	if poolSyncDue(start.Add(-time.Second), "15:15", time.Time{}, false) ||
		!poolSyncDue(start, "15:15", time.Time{}, false) ||
		poolSyncDue(start.Add(29*time.Second), "15:15", start.Add(poolSyncRetry), false) ||
		!poolSyncDue(start.Add(poolSyncRetry), "15:15", start.Add(poolSyncRetry), false) ||
		!poolSyncDue(start.Add(20*time.Minute), "15:15", time.Time{}, false) ||
		poolSyncDue(start.Add(20*time.Minute), "15:15", time.Time{}, true) ||
		poolSyncDue(start.Add(poolSyncWindow), "15:15", time.Time{}, false) {
		t.Fatal("盘后同步的初次触发、退避或补跑边界异常")
	}
}
