package retrieval

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
)

func TestCompleteJSONRetriesInvalidCloudJSONAndAccumulatesUsage(t *testing.T) {
	var attempts int
	var observed []Usage
	restore := SetHTTPClientForTest(&http.Client{Transport: mockTransport(func(req *http.Request) (*http.Response, error) {
		attempts++
		var payload struct {
			Thinking  map[string]string // 证明首轮及重试思考模式的配置
			MaxTokens int               `json:"max_tokens"` // 请求允许模型输出的最大Token数
		}
		if err := json.NewDecoder(req.Body).Decode(&payload); err != nil {
			return nil, err
		}
		content := "非 JSON"
		switch attempts {
		case 1:
			if payload.Thinking["type"] != "enabled" || payload.MaxTokens != 3072 {
				t.Errorf("首轮结构化推理参数异常: %+v", payload)
			}
		case 2:
			if payload.Thinking["type"] != "disabled" || payload.MaxTokens != 64 {
				t.Errorf("补发应关闭思考并复用调用预算: %+v", payload)
			}
			content = `{"value":"有效"}`
		default:
			return nil, fmt.Errorf("不应再次请求模型")
		}
		body := fmt.Sprintf(`{"choices":[{"finish_reason":"stop","message":{"content":%q}}],"usage":{"prompt_cache_hit_tokens":2,"completion_tokens":3}}`, content)
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}, nil
	})})
	defer restore()

	model := Inference{Provider: "deepseek", APIKey: "test", Thinking: true, Observe: func(usage Usage) {
		observed = append(observed, usage)
	}}
	var result struct {
		Value string // 用于断言模型JSON解码的测试值
	}
	raw, usage, retried, err := model.CompleteJSONDetailed(t.Context(), "规则", "输入", 64, true, &result)
	if err != nil || raw != `{"value":"有效"}` || result.Value != "有效" || !retried || attempts != 2 ||
		usage != (Usage{CacheHit: 4, Output: 6}) || !slices.Equal(observed, []Usage{{CacheHit: 2, Output: 3}, {CacheHit: 2, Output: 3}}) {
		t.Fatalf("补发或用量契约异常: %s %+v %+v %t %d %+v %v", raw, result, usage, retried, attempts, observed, err)
	}
}

func TestLocalToolStepRetainsTextStreamFallback(t *testing.T) {
	for _, tc := range []struct {
		name string // 供应商或任务的内部来源标识
		end  string // 测试用于模拟正常结束或截断的尾帧
	}{
		{"complete", "\n{\"done\":true}\n"},
		{"truncated", "\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			restore := SetHTTPClientForTest(&http.Client{Transport: mockTransport(func(req *http.Request) (*http.Response, error) {
				var payload struct {
					Stream   bool                // 请求是否启用流式输出
					Messages []map[string]string // 请求中发送的模型消息列表
					Tools    []json.RawMessage   // 实际随请求发送的模型工具声明
				}
				if err := json.NewDecoder(req.Body).Decode(&payload); err != nil {
					return nil, err
				}
				if req.URL.Path != "/api/chat" || !payload.Stream || len(payload.Tools) != 0 ||
					len(payload.Messages) != 1 || payload.Messages[0]["content"] != "你好" {
					t.Errorf("本地工具步骤应按纯文本协议发送: %+v", payload)
				}
				body := `{"message":{"content":"你好"}}` + tc.end
				return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}, nil
			})})
			defer restore()
			model := Inference{Provider: "ollama"}
			var chunks []string
			result, err := model.StreamToolStep(t.Context(), []AgentMessage{
				{Role: "user", Content: "你好"}, {Role: "tool", Content: "本地执行结果"},
			}, []ToolSpec{{Name: "test"}}, 32, true, StreamCallbacks{OnDelta: func(chunk string) { chunks = append(chunks, chunk) }})
			if !slices.Equal(chunks, []string{"你好"}) {
				t.Fatalf("流式增量异常: %v", chunks)
			}
			if tc.end == "\n" {
				if err == nil || result.Content != "" || result.FinishReason != "" {
					t.Fatalf("本地未终止流应保留错误: %+v %v", result, err)
				}
			} else if err != nil || result.Content != "你好" || result.FinishReason != "stop" || len(result.ToolCalls) != 0 {
				t.Fatalf("本地正常终止流异常: %+v %v", result, err)
			}
		})
	}
}

func TestCloudToolStreamPreservesFragmentOrderAndUsage(t *testing.T) {
	var observed []Usage
	restore := SetHTTPClientForTest(&http.Client{Transport: mockTransport(func(req *http.Request) (*http.Response, error) {
		if req.URL.Path != "/chat/completions" || req.Header.Get("Authorization") != "Bearer test" {
			t.Errorf("云端工具请求未使用原有端点或鉴权")
		}
		body := strings.Join([]string{
			`data: {"choices":[{"delta":{"reasoning_content":"先","tool_calls":[{"index":1,"id":"second","function":{"name":"search","arguments":"{"}},{"index":0,"id":"first","function":{"name":"lookup"}}]}}]}`,
			`data: {"choices":[{"delta":{"reasoning_content":"查","tool_calls":[{"index":1,"function":{"arguments":"\"q\":\"样本\"}"}},{"index":0,"function":{"name":"_stock"}}]},"finish_reason":"tool_calls"}]}`,
			`data: {"choices":[],"usage":{"prompt_cache_miss_tokens":8,"completion_tokens":3}}`,
			`data: [DONE]`,
		}, "\n")
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}, nil
	})})
	defer restore()

	model := Inference{Provider: "deepseek", APIKey: "test", Observe: func(usage Usage) {
		observed = append(observed, usage)
	}}
	var thinking int
	var chunks []string
	result, err := model.StreamToolStep(t.Context(), []AgentMessage{{Role: "user", Content: "样本"}}, nil, 128, false, StreamCallbacks{
		OnThinking: func() { thinking++ },
		OnDelta:    func(chunk string) { chunks = append(chunks, chunk) },
	})
	want := []ToolCall{
		{ID: "first", Name: "lookup_stock", Arguments: "{}"},
		{ID: "second", Name: "search", Arguments: `{"q":"样本"}`},
	}
	usage := Usage{CacheMiss: 8, Output: 3}
	if err != nil || !slices.Equal(result.ToolCalls, want) || result.FinishReason != "tool_calls" ||
		result.ReasoningContent != "先查" || thinking != 1 || len(chunks) != 0 ||
		result.Usage != usage || !slices.Equal(observed, []Usage{usage}) {
		t.Fatalf("云端工具流的片段顺序或终态异常: %+v thinking=%d chunks=%v usage=%v err=%v", result, thinking, chunks, observed, err)
	}
}

func TestCloudToolStreamChoiceNoneAndDSMLFilter(t *testing.T) {
	var gotToolChoice string
	var gotToolCount int
	restore := SetHTTPClientForTest(&http.Client{Transport: mockTransport(func(req *http.Request) (*http.Response, error) {
		var payload struct {
			Tools      []json.RawMessage `json:"tools"`
			ToolChoice string            `json:"tool_choice"`
		}
		if err := json.NewDecoder(req.Body).Decode(&payload); err != nil {
			return nil, err
		}
		gotToolCount = len(payload.Tools)
		gotToolChoice = payload.ToolChoice
		// 模拟跨分片出现普通比较符 "< 3%" 以及原始 DSML 工具标记泄漏。
		body := strings.Join([]string{
			`data: {"choices":[{"delta":{"content":"涨幅 < 3%，先看盘面。"}}]}`,
			`data: {"choices":[{"delta":{"content":"\n< | | DS"}}]}`,
			`data: {"choices":[{"delta":{"content":"ML | | calls>< | | DSML | | invoke name=\"get_external_market\">"},"finish_reason":"stop"}]}`,
			`data: [DONE]`,
		}, "\n")
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}, nil
	})})
	defer restore()

	model := Inference{Provider: "deepseek", APIKey: "test"}
	var streamed strings.Builder
	res, err := model.StreamToolStepWithChoice(
		t.Context(),
		[]AgentMessage{{Role: "user", Content: "总结"}},
		[]ToolSpec{{Name: "get_external_market", Description: "金十"}},
		"none",
		128,
		false,
		StreamCallbacks{OnDelta: func(chunk string) { streamed.WriteString(chunk) }},
	)
	if err != nil {
		t.Fatalf("流式调用失败: %v", err)
	}
	if gotToolCount != 1 || gotToolChoice != "none" {
		t.Fatalf("终态收口应保留 tools 并传 tool_choice=none: tools=%d choice=%q", gotToolCount, gotToolChoice)
	}
	if !res.LeakedToolMarkup {
		t.Fatalf("未检测到 DSML 标记泄漏: %+v", res)
	}
	want := "涨幅 < 3%，先看盘面。"
	if res.Content != want || strings.TrimSpace(streamed.String()) != want {
		t.Fatalf("DSML 过滤结果异常: content=%q streamed=%q", res.Content, streamed.String())
	}
	if ContainsDSMLMarkup(streamed.String()) {
		t.Fatalf("前端流式输出不应包含 DSML 原始标记: %q", streamed.String())
	}
}
