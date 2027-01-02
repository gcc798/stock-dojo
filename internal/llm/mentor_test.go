package llm

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"stock-dojo/internal/knowledge"
	"stock-dojo/internal/retrieval"
)

type fakeRepo struct {
	rows map[string]knowledge.Source // 按原段ID索引的查找结果
	hits []knowledge.Source          // 模拟全文查询的有序命中
}

func (f fakeRepo) Lookup(_ context.Context, id string) (knowledge.Source, error) {
	row, ok := f.rows[id]
	if !ok {
		return knowledge.Source{}, knowledge.ErrMissing
	}
	return row, nil
}

func (f fakeRepo) Search(_ context.Context, _ string) ([]knowledge.Source, error) {
	return f.hits, nil
}

func (f fakeRepo) SearchCourse(_ context.Context, _ string, course string) ([]knowledge.Source, error) {
	var out []knowledge.Source
	for _, row := range f.hits {
		if course == "" || strings.HasPrefix(row.ID, course+":") {
			out = append(out, row)
		}
	}
	return out, nil
}

func TestSearchDiverseDeduplicatesSameTitleCoursesAndKeepsMultiCourse(t *testing.T) {
	rows := []knowledge.Source{
		{ID: "c1:0", Title: "2025年3月29日 竞价三一战法", Text: "第一段"},
		{ID: "c2:0", Title: "竞价三一战法", Text: "同课无日期副本"},
		{ID: "c1:1", Title: "2025年3月29日 竞价三一战法", Text: "第二段"},
		{ID: "c3:5", Title: "2025年12月14日 看盘、复盘串讲", Text: "隔夜单逻辑"},
		{ID: "c4:2", Title: "2025年6月4日 开盘一分钟", Text: "题材持续性"},
	}
	byID := map[string]knowledge.Source{}
	for _, row := range rows {
		byID[row.ID] = row
	}
	got, _, err := retrieval.SearchDiverse(t.Context(), fakeRepo{rows: byID, hits: rows}, nil, "竞价三一和隔夜单怎么结合看？")
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range got {
		if row.ID == "c2:0" {
			t.Fatalf("同课无日期副本不应重复占用跨课名额：%+v", got)
		}
	}
	if len(got) != 4 {
		t.Fatalf("应跨多门课程返回 4 段，实际 %d：%+v", len(got), got)
	}
}

type mockTransport func(*http.Request) (*http.Response, error)

func (fn mockTransport) RoundTrip(req *http.Request) (*http.Response, error) { return fn(req) }

func TestClipPassageTextKeepsEndOfLongOriginal(t *testing.T) {
	body := strings.Repeat("前面举了一个观察过程。", 95) + "最后说明适用条件和例外。"
	if len([]rune(body)) < 900 || !strings.HasSuffix(retrieval.ClipPassageText(body), "最后说明适用条件和例外。") {
		t.Fatal("长片段后部的条件被错误截断")
	}
}

func TestStreamTextSendsHistoryAndParsesDeepSeekSSE(t *testing.T) {
	original := inferenceHTTP
	t.Cleanup(func() { inferenceHTTP = original })

	var captured struct {
		Stream   bool                `json:"stream"`   // 请求是否启用流式输出
		Messages []map[string]string `json:"messages"` // 请求中发送的模型消息列表
	}
	inferenceHTTP = &http.Client{Transport: mockTransport(func(req *http.Request) (*http.Response, error) {
		if err := json.NewDecoder(req.Body).Decode(&captured); err != nil {
			t.Fatal(err)
		}
		sse := strings.Join([]string{
			`data: {"choices":[{"delta":{"reasoning_content":"先看情绪和地位"}}]}`,
			`data: {"choices":[{"delta":{"content":"老铁，这票先别急。"}}]}`,
			`data: {"choices":[{"delta":{"content":"题材分化时后排拉升大多是出局点。"},"finish_reason":"stop"}]}`,
			`data: {"choices":[],"usage":{"prompt_cache_hit_tokens":100,"prompt_cache_miss_tokens":200,"completion_tokens":30}}`,
			`data: [DONE]`,
			"",
		}, "\n")
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(sse))}, nil
	})}

	var observed Usage
	model := Inference{
		Provider: "deepseek",
		Model:    "deepseek-flash",
		APIKey:   "test-key",
		Thinking: true,
		Observe:  func(u Usage) { observed = u },
	}
	messages := []knowledge.ChatMessage{
		{Role: "system", Content: "你是来去由心"},
		{Role: "user", Content: "今天主线科技高潮后开始分化"},
		{Role: "assistant", Content: "那你手里拿的是前排核心还是后排跟风？"},
		{Role: "user", Content: "我拿的是后排，现在拉升了怎么办？"},
	}
	thinkingSeen := false
	var streamed strings.Builder
	reply, err := model.StreamText(t.Context(), messages, 512, true, StreamCallbacks{
		OnThinking: func() { thinkingSeen = true },
		OnDelta:    func(chunk string) { streamed.WriteString(chunk) },
	})
	if err != nil {
		t.Fatal(err)
	}
	if !captured.Stream || len(captured.Messages) != 4 {
		t.Fatalf("应启用流式并携带 4 条消息，实际 stream=%t count=%d", captured.Stream, len(captured.Messages))
	}
	if !thinkingSeen {
		t.Fatal("未触发思考状态回调")
	}
	want := "老铁，这票先别急。题材分化时后排拉升大多是出局点。"
	if reply != want || streamed.String() != want {
		t.Fatalf("流式拼装不一致：reply=%q streamed=%q", reply, streamed.String())
	}
	if observed.Output != 30 {
		t.Fatalf("Token 用量观测异常：usage=%+v", observed)
	}
}

func TestStreamTextRejectsTruncatedSSEWithoutDone(t *testing.T) {
	original := inferenceHTTP
	t.Cleanup(func() { inferenceHTTP = original })
	inferenceHTTP = &http.Client{Transport: mockTransport(func(*http.Request) (*http.Response, error) {
		body := "data: {\"choices\":[{\"delta\":{\"content\":\"说到一半断了\"}}]}\n"
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
	})}
	model := Inference{Provider: "deepseek", Model: "deepseek-flash", APIKey: "k"}
	if _, err := model.StreamText(t.Context(), []knowledge.ChatMessage{{Role: "user", Content: "hi"}}, 128, false, StreamCallbacks{}); err == nil {
		t.Fatal("中途断流的 SSE 不应判定为成功")
	}
}

func TestCompactSearchQueryAppendsPreviousUserTurnForShortFollowUp(t *testing.T) {
	history := []knowledge.ChatMessage{
		{Role: "user", Content: "竞价三一战法在弱势环境下怎么用？"},
		{Role: "assistant", Content: "环境弱势时竞价强反而可能是分歧。"},
	}
	got := compactSearchQuery("那反例呢？", history)
	if !strings.Contains(got, "竞价三一") || !strings.Contains(got, "反例") {
		t.Fatalf("简短追问未拼接上一轮用户主题：%q", got)
	}
}
