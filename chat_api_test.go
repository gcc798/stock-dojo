package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"stock-dojo/internal/agent"
	"stock-dojo/internal/knowledge"
	"stock-dojo/internal/retrieval"
	"stock-dojo/internal/store"
)

func TestChatJSONAndSSEContracts(t *testing.T) {
	db, err := store.Open(t.Context(), ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	defaultMaster := knowledge.DefaultMaster()
	alternate := defaultMaster
	alternate.ID, alternate.Name, alternate.Default = "alternate", "测试大师", false
	masters := knowledge.NewMasterRegistry(defaultMaster, alternate)

	var truncate bool
	restore := retrieval.SetHTTPClientForTest(&http.Client{Transport: testRoundTripper(func(req *http.Request) (*http.Response, error) {
		if err := req.Context().Err(); err != nil {
			return nil, err
		}
		if req.Method != http.MethodPost || req.URL.Path != "/chat/completions" {
			return nil, fmt.Errorf("意外模型请求: %s %s", req.Method, req.URL.Path)
		}
		body := "data: {\"choices\":[{\"delta\":{\"content\":\"测试回答\"}}]}\n\n"
		body += "data: {\"choices\":[],\"usage\":{\"prompt_cache_hit_tokens\":8,\"prompt_cache_miss_tokens\":5,\"completion_tokens\":2}}\n\n"
		if !truncate {
			body += "data: [DONE]\n\n"
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}, nil
	})})
	defer restore()
	handler := newRouter(serverDeps{
		Store: db, Masters: masters, Tools: agent.NewToolRegistry(), Skills: agent.DefaultSkills(false),
		Inference: retrieval.Inference{Provider: "deepseek", Model: "mock", APIKey: "test"},
	})
	post := func(path, body string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, req)
		return res
	}

	sync := post("/api/ask", `{"mode":"study","master_id":"alternate","chat_id":"shared","title":"看板会话","stock_code":"SH600000","stock_name":"浦发银行","source_scene":"radar","question":"第一轮"}`)
	var answer knowledge.Answer
	if sync.Code != http.StatusOK || json.Unmarshal(sync.Body.Bytes(), &answer) != nil ||
		answer.Message != "测试回答" || answer.Title != alternate.Name {
		t.Fatalf("同步答复异常: %d %s", sync.Code, sync.Body.String())
	}
	for key, want := range map[string]string{
		"X-Chat-Retrieval": "lexical", "X-Chat-Result": "generated", "X-Chat-Billed-Calls": "1",
		"X-Chat-Cache-Hit": "8", "X-Chat-Cache-Miss": "5", "X-Chat-Output-Tokens": "2",
	} {
		if got := sync.Header().Get(key); got != want {
			t.Errorf("同步响应头 %s: 得到 %q，预期 %q", key, got, want)
		}
	}

	stream := post("/api/chat/stream", `{"mode":"search","master_id":"laiquyouxin","chat_id":"shared","question":"第二轮"}`)
	if stream.Code != http.StatusOK || !stream.Flushed {
		t.Fatalf("SSE 状态或 Flush 异常: %d %v", stream.Code, stream.Flushed)
	}
	for key, want := range map[string]string{
		"Content-Type": "text/event-stream; charset=utf-8", "Cache-Control": "no-cache, no-store",
		"Connection": "keep-alive", "X-Accel-Buffering": "no",
	} {
		if got := stream.Header().Get(key); got != want {
			t.Errorf("SSE 响应头 %s: 得到 %q，预期 %q", key, got, want)
		}
	}
	events, payloads := readChatEvents(t, stream.Body.String())
	if !slices.Equal(events, []string{"status", "meta", "status", "delta", "done"}) {
		t.Fatalf("SSE 事件次序异常: %v", events)
	}
	if string(payloads[3]) != `{"text":"测试回答"}` {
		t.Fatalf("SSE 正文增量异常: %s", payloads[3])
	}
	var done struct {
		Answer    knowledge.Answer `json:"answer"`    // 完成事件中的答复结构
		ChatID    string           `json:"chat_id"`   // 持久化会话标识
		MasterID  string           `json:"master_id"` // 绑定或指定的大师标识
		Persisted bool             `json:"persisted"` // 本轮是否已写入历史
		Fallback  bool             `json:"fallback"`  // 本轮是否使用离线兜底
		knowledge.ChatMeta
	}
	if err := json.Unmarshal(payloads[4], &done); err != nil || done.Answer.Message != answer.Message ||
		done.ChatID != "shared" || done.MasterID != alternate.ID || !done.Persisted || done.Fallback ||
		done.Title != "看板会话" || done.StockCode != "600000" || done.StockName != "浦发银行" || done.SourceScene != "radar" {
		t.Fatalf("SSE 完成消息未沿用原答复或已存会话元数据: %s", payloads[4])
	}

	truncate = true
	failed := post("/api/chat/stream", `{"chat_id":"shared","question":"截断的流式回复"}`)
	events, payloads = readChatEvents(t, failed.Body.String())
	if failed.Code != http.StatusOK || !slices.Equal(events, []string{"status", "meta", "status", "delta", "error"}) ||
		string(payloads[len(payloads)-1]) != `{"error":"回复传输中途中断，请重新发送或稍后再试。"}` {
		t.Fatalf("传输中断后的 SSE 消息异常: %d %s", failed.Code, failed.Body.String())
	}
	failedJSON := post("/api/ask", `{"mode":"chat","chat_id":"shared","question":"截断的同步回复"}`)
	if failedJSON.Code != http.StatusInternalServerError || failedJSON.Body.String() != `{"error":"知识库查询或校验失败"}` {
		t.Fatalf("传输中断后的同步响应异常: %d %s", failedJSON.Code, failedJSON.Body.String())
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/api/chat/stream", strings.NewReader(`{"chat_id":"shared","question":"已取消的回复"}`))
	req.Header.Set("Content-Type", "application/json")
	canceled := httptest.NewRecorder()
	handler.ServeHTTP(canceled, req)
	events, _ = readChatEvents(t, canceled.Body.String())
	if canceled.Code != http.StatusOK || !slices.Equal(events, []string{"status"}) {
		t.Fatalf("已取消的 SSE 请求应直接结束: %d %s", canceled.Code, canceled.Body.String())
	}

	saved, err := db.GetChat(t.Context(), "shared")
	if err != nil || len(saved.Turns) != 2 || saved.Turns[0].Question != "第一轮" || saved.Turns[1].Question != "第二轮" {
		t.Fatalf("只应保存完整回复且各写入一次: %+v %v", saved, err)
	}
}

func readChatEvents(t *testing.T, body string) ([]string, []json.RawMessage) {
	t.Helper()
	var events []string
	var payloads []json.RawMessage
	if !strings.HasSuffix(body, "\n\n") {
		t.Fatalf("SSE 事件缺少帧结束符: %q", body)
	}
	for _, frame := range strings.Split(strings.TrimSuffix(body, "\n\n"), "\n\n") {
		event, data, ok := strings.Cut(frame, "\n")
		kind, eventOK := strings.CutPrefix(event, "event: ")
		payload, dataOK := strings.CutPrefix(data, "data: ")
		if !ok || !eventOK || !dataOK || !json.Valid([]byte(payload)) {
			t.Fatalf("无效 SSE 帧: %q", frame)
		}
		events = append(events, kind)
		payloads = append(payloads, json.RawMessage(payload))
	}
	return events, payloads
}
