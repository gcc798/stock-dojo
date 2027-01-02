package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"stock-dojo/internal/knowledge"
	"stock-dojo/internal/market"
	"stock-dojo/internal/retrieval"
)

type stubTool struct {
	name string                                                                               // 模拟注册的工具名称
	run  func(ctx context.Context, args json.RawMessage, state *RunState) (ToolResult, error) // 测试指定的执行行为
}

func (s *stubTool) Name() string               { return s.name }
func (s *stubTool) Description() string        { return "测试工具 " + s.name }
func (s *stubTool) Parameters() map[string]any { return map[string]any{"type": "object"} }
func (s *stubTool) Execute(ctx context.Context, args json.RawMessage, state *RunState) (ToolResult, error) {
	return s.run(ctx, args, state)
}

func TestSkillMatchingAndToolWhitelist(t *testing.T) {
	skills := DefaultSkills(true)
	reg := NewToolRegistry()
	for _, name := range []string{"resolve_stock", "fetch_stock_snapshot", "search_knowledge", "list_knowledge_topics"} {
		n := name
		reg.Register(&stubTool{name: n, run: func(context.Context, json.RawMessage, *RunState) (ToolResult, error) {
			return ToolResult{Content: "ok"}, nil
		}})
	}

	// 1：纯战法提问不激活个股行情技能，工具白名单仅包含知识库类工具。
	_, pureTools := skills.Match("竞价三一是什么意思？", nil)
	if slices.Contains(pureTools, "fetch_stock_snapshot") || !slices.Contains(pureTools, "search_knowledge") {
		t.Fatalf("纯理论问法工具白名单异常：%v", pureTools)
	}

	// 2：带股票代码或涨跌归因问法时自动激活 stock-analysis 技能及行情工具。
	active, stockTools := skills.Match("帮我看看 300059 今天为什么大跌？", nil)
	if !slices.Contains(stockTools, "fetch_stock_snapshot") || !slices.Contains(stockTools, "resolve_stock") {
		t.Fatalf("个股分析问法未授权行情工具：%v", stockTools)
	}
	if !slices.ContainsFunc(active, func(s Skill) bool { return s.ID == "stock-analysis" }) {
		t.Fatalf("未激活 stock-analysis 技能：%+v", active)
	}
	if len(reg.Specs(stockTools)) != len(stockTools) {
		t.Fatalf("导出的工具协议数量与白名单不符")
	}
}

type mockRoundTrip func(*http.Request) (*http.Response, error)

func (f mockRoundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestRuntimeMultiStepToolLoopAndStreaming(t *testing.T) {
	step := 0
	var lastPayload map[string]any
	restore := retrieval.SetHTTPClientForTest(&http.Client{Transport: mockRoundTrip(func(req *http.Request) (*http.Response, error) {
		_ = json.NewDecoder(req.Body).Decode(&lastPayload)
		step++
		var sse string
		switch step {
		case 1:
			// 第 1 步：模型先思考，再并发发起两个工具调用。
			sse = strings.Join([]string{
				`data: {"choices":[{"delta":{"reasoning_content":"先核验代码再检索知识"}}]}`,
				`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_1","function":{"name":"resolve_stock","arguments":"{\"query\":\"宁王\"}"}},{"index":1,"id":"call_2","function":{"name":"search_knowledge","arguments":"{\"query\":\"电池 板块弱势\"}"}}]}}]}`,
				`data: {"choices":[{"delta":{},"finish_reason":"tool_calls"}]}`,
				`data: [DONE]`,
				"",
			}, "\n")
		case 2:
			// 第 2 步：拿到工具观察后流式输出第一人称最终答案。
			sse = strings.Join([]string{
				`data: {"choices":[{"delta":{"content":"老铁，"}}]}`,
				`data: {"choices":[{"delta":{"content":"宁王今天主要是板块偏弱拖累。"},"finish_reason":"stop"}]}`,
				`data: [DONE]`,
				"",
			}, "\n")
		default:
			t.Fatalf("超出预期调用步数: %d", step)
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(sse))}, nil
	})})
	t.Cleanup(restore)

	reg := NewToolRegistry()
	var execMu sync.Mutex
	var executed []string
	reg.Register(&stubTool{
		name: "resolve_stock",
		run: func(_ context.Context, _ json.RawMessage, _ *RunState) (ToolResult, error) {
			execMu.Lock()
			executed = append(executed, "resolve_stock")
			execMu.Unlock()
			return ToolResult{Content: "本地码表命中：宁德时代（300750.SZ）"}, nil
		},
	})
	reg.Register(&stubTool{
		name: "search_knowledge",
		run: func(_ context.Context, _ json.RawMessage, state *RunState) (ToolResult, error) {
			execMu.Lock()
			executed = append(executed, "search_knowledge")
			execMu.Unlock()
			state.AddSources([]knowledge.Source{{ID: "s1:0", Title: "题材运行规律", Text: "板块弱势影响权重"}}, "hybrid")
			return ToolResult{Content: "题材弱势时权重难以独立走强"}, nil
		},
	})

	rt := NewRuntime(
		knowledge.DefaultMind(),
		DefaultSkills(true),
		reg,
		retrieval.Inference{Provider: "deepseek", Model: "deepseek-flash", APIKey: "test", Thinking: true},
	)

	var streamed strings.Builder
	var metaSeen bool
	ans, isFallback, err := rt.Run(t.Context(), Request{Question: "宁王今天为什么跌？"}, func(ev Event) {
		switch ev.Kind {
		case EventMeta:
			metaSeen = true
		case EventDelta:
			streamed.WriteString(ev.Delta)
		}
	})
	if err != nil || isFallback {
		t.Fatalf("Agent 运行失败：err=%v fallback=%t", err, isFallback)
	}
	if step != 2 || len(executed) != 2 || !metaSeen {
		t.Fatalf("工具循环未按预期执行：step=%d executed=%v metaSeen=%t", step, executed, metaSeen)
	}
	want := "老铁，宁王今天主要是板块偏弱拖累。"
	if ans.Message != want || streamed.String() != want || len(ans.Sources) != 1 {
		t.Fatalf("最终答复或参考依据不符：ans=%+v streamed=%q", ans, streamed.String())
	}
}

func TestRuntimeEnforcesMaxStepsGuardrail(t *testing.T) {
	calls := 0
	var finalStepHasTools bool
	var finalToolChoice string
	var finalSawCloseNotice bool
	restore := retrieval.SetHTTPClientForTest(&http.Client{Transport: mockRoundTrip(func(req *http.Request) (*http.Response, error) {
		var body struct {
			Tools      []json.RawMessage `json:"tools"`
			ToolChoice string            `json:"tool_choice"`
			Messages   []struct {
				Role    string `json:"role"`
				Content string `json:"content"`
			} `json:"messages"`
		}
		_ = json.NewDecoder(req.Body).Decode(&body)
		calls++
		if calls == 2 {
			finalStepHasTools = len(body.Tools) > 0
			finalToolChoice = body.ToolChoice
			if len(body.Messages) > 0 {
				finalSawCloseNotice = strings.Contains(body.Messages[len(body.Messages)-1].Content, "系统收口提示")
			}
			sse := "data: {\"choices\":[{\"delta\":{\"content\":\"收尾总结完毕。\"},\"finish_reason\":\"stop\"}]}\ndata: [DONE]\n\n"
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(sse))}, nil
		}
		sse := "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"c1\",\"function\":{\"name\":\"search_knowledge\",\"arguments\":\"{\\\"query\\\":\\\"复盘\\\"}\"}}]},\"finish_reason\":\"tool_calls\"}]}\ndata: [DONE]\n\n"
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(sse))}, nil
	})})
	t.Cleanup(restore)

	reg := NewToolRegistry()
	reg.Register(&stubTool{
		name: "search_knowledge",
		run: func(context.Context, json.RawMessage, *RunState) (ToolResult, error) {
			return ToolResult{Content: "复盘要点"}, nil
		},
	})
	rt := NewRuntime(knowledge.DefaultMind(), DefaultSkills(false), reg, retrieval.Inference{Provider: "deepseek", APIKey: "k"})
	rt.MaxSteps = 2

	ans, isFallback, err := rt.Run(t.Context(), Request{Question: "怎么复盘？"}, nil)
	if err != nil || isFallback || !finalStepHasTools || finalToolChoice != "none" || !finalSawCloseNotice || ans.Message != "收尾总结完毕。" {
		t.Fatalf("MaxSteps 终态收口协议未生效：calls=%d finalHasTools=%t choice=%q notice=%t ans=%+v err=%v",
			calls, finalStepHasTools, finalToolChoice, finalSawCloseNotice, ans, err)
	}
}

func TestRuntimeDynamicMaxSteps(t *testing.T) {
	rt := NewRuntime(knowledge.DefaultMind(), DefaultSkills(true), NewToolRegistry(), retrieval.Inference{Provider: "deepseek", APIKey: "k"})
	if got := rt.resolveMaxSteps([]Skill{{ID: "methodology-tutor"}}, nil); got != DefaultMaxSteps {
		t.Fatalf("纯知识库场景应使用默认 10 步护栏，got=%d", got)
	}
	if got := rt.resolveMaxSteps([]Skill{{ID: "market-evidence", RequiresMarket: true}}, nil); got != MarketMaxSteps {
		t.Fatalf("激活行情/外部取证技能后应自动放宽至 20 步，got=%d", got)
	}
	if got := rt.resolveMaxSteps([]Skill{{ID: "methodology-tutor"}}, []string{"get_external_market"}); got != MarketMaxSteps {
		t.Fatalf("动态解锁行情工具后应自动放宽至 20 步，got=%d", got)
	}
	rt.MaxSteps = 5
	if got := rt.resolveMaxSteps([]Skill{{ID: "market-evidence", RequiresMarket: true}}, nil); got != 5 {
		t.Fatalf("显式自定义 MaxSteps 应优先于动态步数，got=%d", got)
	}
}

func TestRuntimeRecoversFromDSMLLeak(t *testing.T) {
	calls := 0
	var recoverChoice string
	restore := retrieval.SetHTTPClientForTest(&http.Client{Transport: mockRoundTrip(func(req *http.Request) (*http.Response, error) {
		var body struct {
			ToolChoice string `json:"tool_choice"`
		}
		_ = json.NewDecoder(req.Body).Decode(&body)
		calls++
		switch calls {
		case 1:
			sse := "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"c1\",\"function\":{\"name\":\"search_knowledge\",\"arguments\":\"{\\\"query\\\":\\\"原油\\\"}\"}}]},\"finish_reason\":\"tool_calls\"}]}\ndata: [DONE]\n\n"
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(sse))}, nil
		case 2:
			// 复现模型在终态吐出过渡短句 + 原始 DSML 标记的场景。
			sse := "data: {\"choices\":[{\"delta\":{\"content\":\"搜索词过窄，我换个词再扫一遍。\\n< | | DSML | | calls>< | | DSML | | invoke name=\\\"get_external_market\\\">...</ | | DSML | | calls>\"},\"finish_reason\":\"stop\"}]}\ndata: [DONE]\n\n"
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(sse))}, nil
		case 3:
			recoverChoice = body.ToolChoice
			sse := "data: {\"choices\":[{\"delta\":{\"content\":\"基于已有快讯，重点关注油气与黄金题材。\"},\"finish_reason\":\"stop\"}]}\ndata: [DONE]\n\n"
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(sse))}, nil
		default:
			t.Fatalf("超出预期调用次数: %d", calls)
			return nil, nil
		}
	})})
	t.Cleanup(restore)

	reg := NewToolRegistry()
	reg.Register(&stubTool{name: "search_knowledge", run: func(context.Context, json.RawMessage, *RunState) (ToolResult, error) {
		return ToolResult{Content: "油价异动对应周期题材"}, nil
	}})
	rt := NewRuntime(knowledge.DefaultMind(), DefaultSkills(false), reg, retrieval.Inference{Provider: "deepseek", APIKey: "k"})
	rt.MaxSteps = 2

	var streamed strings.Builder
	ans, isFallback, err := rt.Run(t.Context(), Request{Question: "原油消息影响哪些题材？"}, func(ev Event) {
		if ev.Kind == EventDelta {
			streamed.WriteString(ev.Delta)
		}
	})
	if err != nil || isFallback {
		t.Fatalf("DSML 兜底恢复失败: err=%v fallback=%t", err, isFallback)
	}
	if calls != 3 || recoverChoice != "none" {
		t.Fatalf("应触发一次 tool_choice=none 的收口补发: calls=%d choice=%q", calls, recoverChoice)
	}
	if retrieval.ContainsDSMLMarkup(ans.Message) || retrieval.ContainsDSMLMarkup(streamed.String()) {
		t.Fatalf("最终输出与流式增量均不应包含 DSML 标记: ans=%q streamed=%q", ans.Message, streamed.String())
	}
	if !strings.Contains(ans.Message, "重点关注油气与黄金题材") {
		t.Fatalf("未收到补发后的完整总结: %q", ans.Message)
	}
}

func TestRuntimeNoProgressEarlyFinalize(t *testing.T) {
	calls := 0
	var finalChoice string
	restore := retrieval.SetHTTPClientForTest(&http.Client{Transport: mockRoundTrip(func(req *http.Request) (*http.Response, error) {
		var body struct {
			ToolChoice string `json:"tool_choice"`
		}
		_ = json.NewDecoder(req.Body).Decode(&body)
		calls++
		switch calls {
		case 1:
			sse := "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"c1\",\"function\":{\"name\":\"search_knowledge\",\"arguments\":\"{\\\"query\\\":\\\"词1\\\"}\"}}]},\"finish_reason\":\"tool_calls\"}]}\ndata: [DONE]\n\n"
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(sse))}, nil
		case 2:
			sse := "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"c2\",\"function\":{\"name\":\"search_knowledge\",\"arguments\":\"{\\\"query\\\":\\\"词2\\\"}\"}}]},\"finish_reason\":\"tool_calls\"}]}\ndata: [DONE]\n\n"
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(sse))}, nil
		case 3:
			finalChoice = body.ToolChoice
			sse := "data: {\"choices\":[{\"delta\":{\"content\":\"提前收口总结。\"},\"finish_reason\":\"stop\"}]}\ndata: [DONE]\n\n"
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(sse))}, nil
		default:
			t.Fatalf("连续无进展应在第 3 步提前收口，而非继续循环: calls=%d", calls)
			return nil, nil
		}
	})})
	t.Cleanup(restore)

	reg := NewToolRegistry()
	reg.Register(&stubTool{name: "search_knowledge", run: func(context.Context, json.RawMessage, *RunState) (ToolResult, error) {
		return ToolResult{Content: "未搜到记录", NoProgress: true}, nil
	}})
	rt := NewRuntime(knowledge.DefaultMind(), DefaultSkills(false), reg, retrieval.Inference{Provider: "deepseek", APIKey: "k"})

	ans, isFallback, err := rt.Run(t.Context(), Request{Question: "冷门主题"}, nil)
	if err != nil || isFallback || calls != 3 || finalChoice != "none" || ans.Message != "提前收口总结。" {
		t.Fatalf("连续无进展提前收口异常: calls=%d choice=%q ans=%+v err=%v", calls, finalChoice, ans, err)
	}
}

type memStockRegistry struct {
	stocks map[string]market.StockInfo // 供查询的内存股票码表
}

func (m *memStockRegistry) GetStock(_ context.Context, code string) (market.StockInfo, error) {
	info, ok := m.stocks[code]
	if !ok {
		return market.StockInfo{}, knowledge.ErrMissing
	}
	return info, nil
}

func (m *memStockRegistry) FindStockByNameOrAlias(_ context.Context, q string) (market.StockInfo, error) {
	for _, s := range m.stocks {
		if s.Name == q || slices.Contains(s.Aliases, q) {
			return s, nil
		}
	}
	return market.StockInfo{}, knowledge.ErrMissing
}

func (m *memStockRegistry) ListStocks(_ context.Context) ([]market.StockInfo, error) {
	out := make([]market.StockInfo, 0, len(m.stocks))
	for _, s := range m.stocks {
		out = append(out, s)
	}
	return out, nil
}

func (m *memStockRegistry) UpsertStock(_ context.Context, info market.StockInfo) error {
	m.stocks[info.Code] = info
	return nil
}

func (m *memStockRegistry) AddStockAlias(_ context.Context, code, alias string) error {
	info := m.stocks[code]
	info.Aliases = append(info.Aliases, alias)
	m.stocks[code] = info
	return nil
}

func (m *memStockRegistry) GetRecentBars(_ context.Context, _ string, _ int) ([]market.DailyBar, error) {
	return nil, nil
}

func (m *memStockRegistry) SaveDailyBars(_ context.Context, _ string, _ []market.DailyBar) error {
	return nil
}

func TestResolveStockToolLearnsAliasOnceThenReusesLocally(t *testing.T) {
	reg := &memStockRegistry{stocks: map[string]market.StockInfo{}}
	client := market.NewClient()
	remoteCalls := 0
	restore := client.SetHTTPClientForTest(&http.Client{Transport: mockRoundTrip(func(*http.Request) (*http.Response, error) {
		remoteCalls++
		body := `{"QuotationCodeTable":{"Data":[{"Code":"300750","Name":"宁德时代","Classify":"AStock","MarketType":"2"}]}}`
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
	})})
	t.Cleanup(restore)

	tool := &ResolveStockTool{store: reg, client: client}
	state := NewRunState(Request{RequestID: "r-test", Question: "宁王今天为什么跌？"})

	// 1：首次遇到俗称“宁王”，经远端核验并永久沉淀到本地码表（含别名与静态画像）。
	res1, err := tool.Execute(t.Context(), json.RawMessage(`{"query":"宁王","official_name":"宁德时代","profile":"动力电池与储能龙头"}`), state)
	if err != nil || !strings.Contains(res1.Content, "300750") || remoteCalls != 1 {
		t.Fatalf("首次核验落库失败：res=%+v err=%v remoteCalls=%d", res1, err, remoteCalls)
	}

	// 2：再次查询“宁王”直接命中本地码表，不再发起远端请求。
	res2, err := tool.Execute(t.Context(), json.RawMessage(`{"query":"宁王"}`), state)
	if err != nil || !strings.Contains(res2.Content, "本地码表命中") || remoteCalls != 1 {
		t.Fatalf("第二次查询未命中本地缓存：res=%+v err=%v remoteCalls=%d", res2, err, remoteCalls)
	}
}

func TestRuntimeSingletonConcurrentRequestsDoNotCrossTalk(t *testing.T) {
	restore := retrieval.SetHTTPClientForTest(&http.Client{Transport: mockRoundTrip(func(req *http.Request) (*http.Response, error) {
		var body struct {
			Messages []struct {
				Role    string `json:"role"`    // 发送消息的角色
				Content string `json:"content"` // 消息正文或业务内容
			} `json:"messages"` // 请求中发送的模型消息列表
		}
		if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
			return nil, err
		}
		last := body.Messages[len(body.Messages)-1].Content
		// 按用户编号返回不同输出 Token，验证各并发请求的 Observe 回调与正文完全隔离。
		tok := len(last)
		sse := fmt.Sprintf(
			"data: {\"choices\":[{\"delta\":{\"content\":\"回复:%s\"},\"finish_reason\":\"stop\"}]}\ndata: {\"choices\":[],\"usage\":{\"completion_tokens\":%d}}\ndata: [DONE]\n\n",
			last, tok,
		)
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(sse))}, nil
	})})
	t.Cleanup(restore)

	// 全局仅创建一个只读 Runtime 单例，供 8 个并发请求同时复用。
	rt := NewRuntime(
		knowledge.DefaultMind(),
		DefaultSkills(false),
		NewToolRegistry(),
		retrieval.Inference{Provider: "deepseek", Model: "deepseek-flash", APIKey: "k"},
	)

	// workers 并发测试使用的工作协程数量
	const workers = 8
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for i := range workers {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			q := fmt.Sprintf("用户%d-%s", id, strings.Repeat("问", id+1))
			gotTokens := 0
			ans, isFallback, err := rt.Run(t.Context(), Request{
				RequestID:      fmt.Sprintf("r-%04d", id+1),
				Question:       q,
				SessionSummary: fmt.Sprintf("摘要-%d", id),
				UserMemories:   []knowledge.MemoryItem{{Category: "style", Content: fmt.Sprintf("偏好-%d", id)}},
				Observe: func(u retrieval.Usage) {
					gotTokens += u.Output
				},
			}, nil)
			if err != nil || isFallback {
				errs <- fmt.Errorf("worker %d 执行失败: err=%v fallback=%t", id, err, isFallback)
				return
			}
			if ans.Message != "回复:"+q {
				errs <- fmt.Errorf("worker %d 发生正文串台: got=%q want=%q", id, ans.Message, "回复:"+q)
				return
			}
			if gotTokens != len(q) {
				errs <- fmt.Errorf("worker %d 发生 Token 统计串台: got=%d want=%d", id, gotTokens, len(q))
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
}

type stubHistoryStore struct {
	mu          sync.Mutex // 保护模拟摘要和调用次数
	summary     string     // 已写入的滚动摘要
	untilTurn   int        // 摘要覆盖的最后一轮
	updateCalls int        // 摘要更新累计调用次数
}

func (s *stubHistoryStore) Save(context.Context, knowledge.Chat) error { return nil }
func (s *stubHistoryStore) GetChat(context.Context, string) (knowledge.Chat, error) {
	return knowledge.Chat{}, knowledge.ErrMissing
}
func (s *stubHistoryStore) AppendTurn(context.Context, string, knowledge.Turn) (knowledge.Chat, error) {
	return knowledge.Chat{}, nil
}
func (s *stubHistoryStore) AppendTurnForMaster(context.Context, string, string, knowledge.Turn) (knowledge.Chat, error) {
	return knowledge.Chat{}, nil
}
func (s *stubHistoryStore) AppendTurnWithMeta(context.Context, string, string, knowledge.ChatMeta, knowledge.Turn) (knowledge.Chat, error) {
	return knowledge.Chat{}, nil
}
func (s *stubHistoryStore) Rename(context.Context, string, string) error      { return nil }
func (s *stubHistoryStore) History(context.Context) ([]knowledge.Chat, error) { return nil, nil }
func (s *stubHistoryStore) Remove(context.Context, string) error              { return nil }
func (s *stubHistoryStore) UpdateSessionSummary(_ context.Context, _ string, expected, next int, summary string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.updateCalls++
	if s.untilTurn != expected {
		return false, nil
	}
	s.untilTurn = next
	s.summary = summary
	return true, nil
}

func TestContextManagerRollingSummaryAndLazyBatching(t *testing.T) {
	compactCalls := 0
	restore := retrieval.SetHTTPClientForTest(&http.Client{Transport: mockRoundTrip(func(*http.Request) (*http.Response, error) {
		compactCalls++
		sse := "data: {\"choices\":[{\"delta\":{\"content\":\"已讨论300059东方财富，用户半仓成本18.5元偏短线。\"},\"finish_reason\":\"stop\"}]}\ndata: [DONE]\n\n"
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(sse))}, nil
	})})
	t.Cleanup(restore)

	storeStub := &stubHistoryStore{}
	mgr := &ContextManager{
		Store:     storeStub,
		Inference: retrieval.Inference{Provider: "deepseek", Model: "deepseek-flash", APIKey: "k"},
	}

	makeTurns := func(n int) []knowledge.Turn {
		out := make([]knowledge.Turn, n)
		for i := range n {
			out[i] = knowledge.Turn{
				Question: fmt.Sprintf("第%d轮提问", i+1),
				Answer:   knowledge.Answer{Message: fmt.Sprintf("第%d轮回答", i+1)},
			}
		}
		return out
	}

	// 1：总计 7 轮时滑出热窗口仅 3 轮（< 4 轮批次），不触发压缩以保护前缀缓存稳定。
	ctx7 := mgr.PrepareSession(t.Context(), "r-1", knowledge.Chat{ID: "c1", Turns: makeTurns(7)}, nil, "")
	if ctx7.CompressedNow || compactCalls != 0 || ctx7.Summary != "" {
		t.Fatalf("未满批次不应提前触发压缩：%+v calls=%d", ctx7, compactCalls)
	}

	// 2：总计 8 轮时滑出热窗口满 4 轮，触发一次滚动压缩并通过乐观锁落库。
	ctx8 := mgr.PrepareSession(t.Context(), "r-2", knowledge.Chat{ID: "c1", Turns: makeTurns(8)}, nil, "")
	if !ctx8.CompressedNow || compactCalls != 1 || ctx8.SummaryUntilTurn != 4 || !strings.Contains(ctx8.Summary, "300059") {
		t.Fatalf("满批次后滚动压缩未按预期生效：%+v calls=%d", ctx8, compactCalls)
	}
	if len(ctx8.RecentHistory) != 8 { // 热窗口 4 轮 = 8 条消息
		t.Fatalf("压缩后热窗口消息数应为 8，实际 %d", len(ctx8.RecentHistory))
	}

	// 3：第 9 轮（已压缩到第 4 轮，新滑出仅 1 轮）不重复压缩，复用稳定摘要。
	ctx9 := mgr.PrepareSession(t.Context(), "r-3", knowledge.Chat{
		ID:               "c1",
		Summary:          ctx8.Summary,
		SummaryUntilTurn: ctx8.SummaryUntilTurn,
		Turns:            makeTurns(9),
	}, nil, "")
	if ctx9.CompressedNow || compactCalls != 1 || ctx9.Summary != ctx8.Summary {
		t.Fatalf("未到下一批次不应重复压缩：%+v calls=%d", ctx9, compactCalls)
	}
}

func TestLoadSkillsDirOnDemandAndHotReload(t *testing.T) {
	dir := t.TempDir()
	coreDir := filepath.Join(dir, "core")
	optDir := filepath.Join(dir, "stock")
	if err := os.MkdirAll(coreDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(optDir, 0o755); err != nil {
		t.Fatal(err)
	}
	coreFile := filepath.Join(coreDir, "SKILL.md")
	optFile := filepath.Join(optDir, "SKILL.md")
	if err := os.WriteFile(coreFile, []byte("---\nid: core\nname: 核心技能\ndescription: 基础教学\nalways_active: true\ntools: search_knowledge, load_skill\n---\n\n第一版核心正文\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(optFile, []byte("---\nid: stock\nname: 个股技能\ndescription: 个股分析\nalways_active: false\nrequires_market: true\nmatch_stock_code: true\ntools: fetch_stock_snapshot\ncues: 为什么跌\n---\n\n按需加载的个股正文\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// 1：启动扫描仅加载元数据，不提前把正文塞入内存。
	reg, err := LoadSkillsDir(dir, true)
	if err != nil {
		t.Fatal(err)
	}
	coreMeta, ok := reg.Get("core")
	if !ok || coreMeta.Instructions != "" {
		t.Fatalf("第 1 层元数据加载不应预载正文：%+v", coreMeta)
	}

	// 2：按需 Resolve 后读取正文；修改磁盘文件 mtime 后自动热更新。
	resolved1, err := reg.Resolve(coreMeta)
	if err != nil || resolved1.Instructions != "第一版核心正文" {
		t.Fatalf("按需加载正文失败：%+v %v", resolved1, err)
	}
	future := time.Now().Add(2 * time.Second)
	if err := os.WriteFile(coreFile, []byte("---\nid: core\nname: 核心技能\ndescription: 基础教学\nalways_active: true\ntools: search_knowledge, load_skill\n---\n\n第二版热更新正文\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(coreFile, future, future); err != nil {
		t.Fatal(err)
	}
	resolved2, err := reg.Resolve(coreMeta)
	if err != nil || resolved2.Instructions != "第二版热更新正文" {
		t.Fatalf("磁盘 SKILL.md 修改后未触发热更新：%+v %v", resolved2, err)
	}

	// 3：通过 load_skill 工具按需加载未预激活技能并动态解锁其工具白名单。
	loadTool := &LoadSkillTool{skills: reg}
	state := NewRunState(Request{RequestID: "r-skill", Question: "随便聊聊"})
	res, err := loadTool.Execute(t.Context(), json.RawMessage(`{"skill_id":"stock"}`), state)
	if err != nil || !strings.Contains(res.Content, "按需加载的个股正文") {
		t.Fatalf("load_skill 执行失败：%+v %v", res, err)
	}
	if !slices.Contains(state.UnlockedToolsSnapshot(), "fetch_stock_snapshot") {
		t.Fatalf("load_skill 未动态解锁配套工具：%v", state.UnlockedToolsSnapshot())
	}
}

func TestMultiMasterRuntimeIsolationAndHandover(t *testing.T) {
	var mu sync.Mutex
	seenPrompts := map[string]string{}
	restore := retrieval.SetHTTPClientForTest(&http.Client{Transport: mockRoundTrip(func(req *http.Request) (*http.Response, error) {
		var body struct {
			Messages []struct {
				Role    string `json:"role"`    // 发送消息的角色
				Content string `json:"content"` // 消息正文或业务内容
			} `json:"messages"` // 请求中发送的模型消息列表
		}
		if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
			return nil, err
		}
		allSys := ""
		for _, m := range body.Messages {
			if m.Role == "system" {
				allSys += m.Content + "\n"
			}
		}
		userQ := body.Messages[len(body.Messages)-1].Content
		mu.Lock()
		seenPrompts[userQ] = allSys
		mu.Unlock()
		sse := "data: {\"choices\":[{\"delta\":{\"content\":\"收到独立分析\"},\"finish_reason\":\"stop\"}]}\ndata: [DONE]\n\n"
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(sse))}, nil
	})})
	t.Cleanup(restore)

	m1 := knowledge.Master{
		ID:      "laiquyouxin",
		Name:    "来去由心",
		Default: true,
		Mind:    knowledge.Mind{Identity: knowledge.MindIdentity{Name: "来去由心", Role: "短线情绪龙头派"}},
	}
	m2 := knowledge.Master{
		ID:   "trend_master",
		Name: "趋势大师",
		Mind: knowledge.Mind{Identity: knowledge.MindIdentity{Name: "趋势大师", Role: "中线均线波段派"}},
	}
	masters := knowledge.NewMasterRegistry(m1, m2)
	rt := NewMultiMasterRuntime(masters, DefaultSkills(false), NewToolRegistry(), retrieval.Inference{Provider: "deepseek", APIKey: "k"})

	ans1, fb1, err1 := rt.Run(t.Context(), Request{MasterID: "laiquyouxin", Question: "Q1"}, nil)
	ans2, fb2, err2 := rt.Run(t.Context(), Request{
		MasterID:     "trend_master",
		Question:     "Q2",
		HandoverNote: "标的：东方财富（300059），现价 18.20",
	}, nil)
	if err1 != nil || fb1 || err2 != nil || fb2 {
		t.Fatalf("多大师并发/切换执行失败：%v %t / %v %t", err1, fb1, err2, fb2)
	}
	if ans1.Title != "来去由心" || ans2.Title != "趋势大师" {
		t.Fatalf("大师答复抬头未隔离：ans1=%q ans2=%q", ans1.Title, ans2.Title)
	}
	if !strings.Contains(seenPrompts["Q1"], "短线情绪龙头派") || strings.Contains(seenPrompts["Q1"], "中线均线波段派") {
		t.Fatalf("来去由心提示词混入其他大师：%s", seenPrompts["Q1"])
	}
	if !strings.Contains(seenPrompts["Q2"], "中线均线波段派") || !strings.Contains(seenPrompts["Q2"], "东方财富（300059）") {
		t.Fatalf("趋势大师提示词或转问客观背景未注入：%s", seenPrompts["Q2"])
	}
}
