package radarjobs

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"stock-dojo/internal/market/provider/jin10"
	"stock-dojo/internal/radar"
	"stock-dojo/internal/store"
)

func TestBuildFeishuCardColorAndOptionalButton(t *testing.T) {
	cardJSON, err := BuildFeishuCard(FeishuCardSpec{
		EventType:   EventHoldingAction,
		Action:      ActionClear,
		Priority:    PriorityP0,
		HeaderTitle: "【建议清仓】测试股 600519",
		MetaLine:    "**现价**：1500.00",
		BodyLines:   []string{"**触发原因**：跌破止损位"},
		RiskNote:    "注意流动性风险",
		Footer:      "盘中风控哨兵",
	})
	if err != nil {
		t.Fatalf("构建卡片失败: %v", err)
	}
	if !strings.Contains(cardJSON, `"template":"red"`) {
		t.Fatalf("清仓卡片应为红色头部: %s", cardJSON)
	}
	if strings.Contains(cardJSON, "打开实战看板") {
		t.Fatalf("未配置 DashboardURL 时不应渲染跳转按钮: %s", cardJSON)
	}

	withURL, err := BuildFeishuCard(FeishuCardSpec{
		Action:       ActionBuild,
		Priority:     PriorityP0,
		HeaderTitle:  "【建议建仓】",
		DashboardURL: "https://dojo.example/radar",
	})
	if err != nil {
		t.Fatalf("构建带链接卡片失败: %v", err)
	}
	if !strings.Contains(withURL, `"template":"green"`) || !strings.Contains(withURL, `"url":"https://dojo.example/radar"`) {
		t.Fatalf("建仓卡片应为绿色并含看板链接: %s", withURL)
	}
}

func TestEnqueueSignalPrioritiesAndDedup(t *testing.T) {
	cfg, err := LoadConfig("")
	if err != nil {
		t.Fatal(err)
	}
	cfg.Feishu = FeishuConfig{Enabled: true, RetryWindowSeconds: 300}
	db, err := store.Open(t.Context(), ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	var receivedTypes []string
	var receivedMsgTypes []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/open-apis/auth/v3/tenant_access_token/internal":
			_, _ = w.Write([]byte(`{"code":0,"tenant_access_token":"tok","expire":7200}`))
		case "/open-apis/im/v1/messages":
			var body map[string]string
			_ = json.NewDecoder(r.Body).Decode(&body)
			receivedMsgTypes = append(receivedMsgTypes, body["msg_type"])
			receivedTypes = append(receivedTypes, body["content"])
			_, _ = w.Write([]byte(`{"code":0}`))
		}
	}))
	defer server.Close()

	loc, _ := time.LoadLocation("Asia/Shanghai")
	now := time.Date(2026, 4, 20, 9, 26, 0, 0, loc)
	n, err := NewFeishu(cfg, db, "app", "secret", "ou_test")
	if err != nil {
		t.Fatal(err)
	}
	n.now = func() time.Time { return now }
	n.baseURL = server.URL

	// P1 集合竞价简报入队
	ok1, err := n.EnqueueSignal(t.Context(), store.TradingSignal{
		TradeDate: "2026-04-20", EventType: EventAuctionBrief, Action: ActionBrief, Priority: PriorityP1,
		MasterID: "laiquyouxin", Title: "集合竞价预案", Summary: "主线高开承接良好",
	}, FeishuCardSpec{
		EventType: EventAuctionBrief, Action: ActionBrief, Priority: PriorityP1, HeaderTitle: "集合竞价预案",
	}, "auction/2026-04-20", now.Add(6*time.Minute))
	if err != nil || !ok1 {
		t.Fatalf("P1 简报应成功入队: ok=%v err=%v", ok1, err)
	}

	// 重复 dedup_key 应被幂等忽略
	okDup, err := n.EnqueueSignal(t.Context(), store.TradingSignal{
		TradeDate: "2026-04-20", EventType: EventAuctionBrief, Action: ActionBrief, Priority: PriorityP1,
		MasterID: "laiquyouxin", Title: "集合竞价预案", Summary: "重复",
	}, FeishuCardSpec{
		EventType: EventAuctionBrief, Action: ActionBrief, Priority: PriorityP1, HeaderTitle: "集合竞价预案",
	}, "auction/2026-04-20", now.Add(6*time.Minute))
	if err != nil || okDup {
		t.Fatalf("重复 dedup_key 不应再次入队: ok=%v err=%v", okDup, err)
	}

	// P0 清仓风控应先于 P1 发出
	okP0, err := n.EnqueueSignal(t.Context(), store.TradingSignal{
		TradeDate: "2026-04-20", EventType: EventHoldingAction, Action: ActionClear, Priority: PriorityP0,
		MasterID: "laiquyouxin", Code: "600519", Name: "贵州茅台", Title: "【建议清仓】贵州茅台", Summary: "跌破止损位",
	}, FeishuCardSpec{
		EventType: EventHoldingAction, Action: ActionClear, Priority: PriorityP0, HeaderTitle: "【建议清仓】贵州茅台",
	}, "holding/2026-04-20/600519/CLEAR", now.Add(5*time.Minute))
	if err != nil || !okP0 {
		t.Fatalf("P0 清仓应成功入队: ok=%v err=%v", okP0, err)
	}

	// P2 静默信号只写审计表，不进入飞书队列
	okP2, err := n.EnqueueSignal(t.Context(), store.TradingSignal{
		TradeDate: "2026-04-20", EventType: EventJin10Alert, Action: ActionBrief, Priority: PriorityP2,
		Title: "普通快讯", Summary: "无明显冲击",
	}, FeishuCardSpec{}, "jin10/noise/1", now.Add(10*time.Minute))
	if err != nil || okP2 {
		t.Fatalf("P2 信号不应进入飞书待发队列: ok=%v err=%v", okP2, err)
	}

	if err := n.dispatch(t.Context(), now); err != nil {
		t.Fatalf("派发失败: %v", err)
	}
	if len(receivedMsgTypes) != 2 {
		t.Fatalf("期望发送 2 条卡片，实际 %d", len(receivedMsgTypes))
	}
	if receivedMsgTypes[0] != "interactive" || !strings.Contains(receivedTypes[0], "建议清仓") {
		t.Fatalf("第一条应为 P0 交互卡片，实际 msgType=%s content=%s", receivedMsgTypes[0], receivedTypes[0])
	}
	signals, err := db.RecentTradingSignals(t.Context(), 10)
	if err != nil || len(signals) != 3 {
		t.Fatalf("应记录 3 条审计信号（含 P2，不含重复），实际 %d err=%v", len(signals), err)
	}
}

func TestBriefSlotDueWindow(t *testing.T) {
	loc, _ := time.LoadLocation("Asia/Shanghai")
	t0 := time.Date(2026, 4, 20, 9, 25, 0, 0, loc)
	t1 := time.Date(2026, 4, 20, 9, 26, 0, 0, loc)
	t2 := time.Date(2026, 4, 20, 9, 33, 0, 0, loc)
	if briefSlotDue(t0, "09:26", 6*time.Minute, false) {
		t.Fatal("09:25 不应提前触发 09:26 竞价预案")
	}
	if !briefSlotDue(t1, "09:26", 6*time.Minute, false) {
		t.Fatal("09:26 应触发竞价预案")
	}
	if briefSlotDue(t1, "09:26", 6*time.Minute, true) {
		t.Fatal("已完成的不应重复触发")
	}
	if briefSlotDue(t2, "09:26", 6*time.Minute, false) {
		t.Fatal("超过窗口后不应触发")
	}
}

func TestHoldingSentinelAndActionGuards(t *testing.T) {
	cfg := ProactiveConfig{StopLossPct: -5.0, TakeProfitPct: 8.0, PullbackPct: 3.5}

	if kind, _, _ := evaluateHoldingSentinel(true, 9.4, -4.0, -6.0, 10.0, false, cfg); kind != "stop_loss" {
		t.Fatalf("浮亏 -6%% 应命中止损哨兵，实际 %q", kind)
	}
	if kind, _, _ := evaluateHoldingSentinel(true, 10.7, 7.0, 2.0, 11.0, true, cfg); kind != "broken_limit" {
		t.Fatalf("涨停炸板应命中 broken_limit，实际 %q", kind)
	}
	if kind, _, _ := evaluateHoldingSentinel(true, 10.5, 5.0, 9.0, 10.6, false, cfg); kind != "take_profit" {
		t.Fatalf("浮盈 +9%% 应命中止盈哨兵，实际 %q", kind)
	}
	if kind, _, _ := evaluateHoldingSentinel(false, 10.5, 5.2, 0, 10.55, false, cfg); kind != "breakout" {
		t.Fatalf("观察股强势走高应命中 breakout，实际 %q", kind)
	}

	// T+1 锁仓硬校验：可用手数为 0 时，CLEAR 必须降级为 HOLD_ALERT
	lockedDecision := &radar.ActionDecision{Action: ActionClear, Reason: "触及止损"}
	radar.ApplyActionGuards(radar.ActionDecisionInput{
		IsHolding: true, TotalLots: 10, AvailableLots: 0,
	}, lockedDecision)
	if lockedDecision.Action != ActionHoldAlert || lockedDecision.GuardStatus != "downgraded" {
		t.Fatalf("T+1 锁仓应降级为 HOLD_ALERT，实际 action=%s guard=%s", lockedDecision.Action, lockedDecision.GuardStatus)
	}

	// 大盘观望模式：拦截 BUILD，但放行风控 CLEAR
	noBuyBuild := &radar.ActionDecision{Action: ActionBuild, Reason: "突破"}
	radar.ApplyActionGuards(radar.ActionDecisionInput{IsHolding: false, MarketNoBuyMode: true}, noBuyBuild)
	if noBuyBuild.GuardStatus != "blocked" {
		t.Fatalf("大盘观望模式应拦截 BUILD，实际 %s", noBuyBuild.GuardStatus)
	}
	noBuyClear := &radar.ActionDecision{Action: ActionClear, Reason: "止损"}
	radar.ApplyActionGuards(radar.ActionDecisionInput{
		IsHolding: true, TotalLots: 5, AvailableLots: 5, MarketNoBuyMode: true,
	}, noBuyClear)
	if noBuyClear.GuardStatus != "passed" || noBuyClear.Action != ActionClear {
		t.Fatalf("大盘观望模式不应拦截持仓清仓风控，实际 action=%s guard=%s", noBuyClear.Action, noBuyClear.GuardStatus)
	}
}

func TestJin10SentinelFilteringAndQuietHours(t *testing.T) {
	matched, direct := matchJin10Story("贵州茅台发布重大停牌公告", []string{"贵州茅台"}, nil)
	if !matched || !direct {
		t.Fatalf("命中持仓股名称应返回 matched=true direct=true，实际 %v %v", matched, direct)
	}
	matchedMacro, directMacro := matchJin10Story("央行宣布全面降准 0.5 个百分点", nil, nil)
	if !matchedMacro || directMacro {
		t.Fatalf("命中宏观关键词应返回 matched=true direct=false，实际 %v %v", matchedMacro, directMacro)
	}
	if m, _ := matchJin10Story("某小众公司发布常规人事变动通知", []string{"贵州茅台"}, nil); m {
		t.Fatal("普通噪音快讯不应通过初筛")
	}
	if !matchHighImpactCalendar(jin10.Event{Star: 5, Actual: "3.1%"}) {
		t.Fatal("5 星已公布实际值的日历应命中")
	}
	if matchHighImpactCalendar(jin10.Event{Star: 3, Actual: "3.1%"}) {
		t.Fatal("3 星日历不应命中高优哨兵")
	}
	if !inQuietHours("23:30", "23:00", "07:30") || !inQuietHours("02:15", "23:00", "07:30") {
		t.Fatal("跨午夜夜间免打扰时段判断错误")
	}
	if inQuietHours("10:00", "23:00", "07:30") {
		t.Fatal("日间不应处于免打扰时段")
	}
}

func TestLoadYAMLConfigWithCommentsAndRejectUnknown(t *testing.T) {
	cfg, err := LoadConfig("../../config/radar-jobs.example.yaml")
	if err != nil {
		t.Fatalf("加载 YAML 示例配置失败: %v", err)
	}
	if !cfg.Feishu.Enabled || cfg.Proactive.AuctionBriefAt != "09:26" || cfg.Proactive.CloseReviewAt != "15:20" {
		t.Fatalf("YAML 配置字段解析异常: feishu=%+v proactive=%+v", cfg.Feishu, cfg.Proactive)
	}

	badPath := t.TempDir() + "/bad.yaml"
	if err := os.WriteFile(badPath, []byte("# 注释\nunknown_field: true\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadConfig(badPath); err == nil {
		t.Fatal("YAML 中的未知字段应被拒绝")
	}
}
