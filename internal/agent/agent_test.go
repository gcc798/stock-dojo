package agent

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"

	"gpjjv2/internal/knowledge"
	"gpjjv2/internal/market"
	"gpjjv2/internal/retrieval"
)

type stubTool struct {
	name string
	run  func(ctx context.Context, args json.RawMessage, state *RunState) (ToolResult, error)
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
	restore := retrieval.SetHTTPClientForTest(&http.Client{Transport: mockRoundTrip(func(req *http.Request) (*http.Response, error) {
		var body map[string]any
		_ = json.NewDecoder(req.Body).Decode(&body)
		calls++
		if calls == 2 {
			_, finalStepHasTools = body["tools"]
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
	if err != nil || isFallback || finalStepHasTools || ans.Message != "收尾总结完毕。" {
		t.Fatalf("MaxSteps 步数护栏未生效：calls=%d finalHasTools=%t ans=%+v err=%v", calls, finalStepHasTools, ans, err)
	}
}

type memStockRegistry struct {
	stocks map[string]market.StockInfo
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
