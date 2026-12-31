package jin10

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
)

func TestMCPHandshakeDiscoveryAndStructuredPagination(t *testing.T) {
	var mu sync.Mutex
	var messages []string
	var expireSession atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer test-token" {
			t.Error("缺少请求认证")
		}
		if r.Method == http.MethodDelete {
			w.WriteHeader(http.StatusOK)
			return
		}
		var req struct {
			ID     json.RawMessage `json:"id"`     // 对应记录的稳定标识
			Method string          `json:"method"` // MCP请求的方法名
			Params map[string]any  `json:"params"` // MCP请求的参数对象
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		mu.Lock()
		messages = append(messages, req.Method)
		mu.Unlock()
		if req.Method != "initialize" && (r.Header.Get("MCP-Session-Id") != "test-session" || r.Header.Get("MCP-Protocol-Version") != "2025-11-25") {
			t.Errorf("缺少会话或协议头: %s", req.Method)
		}
		var result any
		w.Header().Set("Content-Type", "application/json")
		switch req.Method {
		case "initialize":
			if req.Params["protocolVersion"] != "2025-11-25" {
				t.Error("握手使用了错误版本")
			}
			w.Header().Set("MCP-Session-Id", "test-session")
			result = map[string]any{"protocolVersion": "2025-11-25", "capabilities": map[string]any{"tools": map[string]any{}, "resources": map[string]any{}}, "serverInfo": map[string]string{"name": "jin10-test", "version": "1"}}
		case "notifications/initialized":
			w.WriteHeader(http.StatusAccepted)
			return
		case "tools/list":
			result = map[string]any{"tools": []map[string]any{{"name": "list_flash", "inputSchema": map[string]string{"type": "object"}}}}
		case "resources/list":
			result = map[string]any{"resources": []map[string]string{{"name": "目录", "uri": "quote://codes"}}}
		case "resources/read":
			result = map[string]any{"contents": []map[string]string{{"uri": "quote://codes", "text": "XAUUSD"}}}
		case "tools/call":
			if expireSession.Swap(false) {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			args, _ := req.Params["arguments"].(map[string]any)
			if req.Params["name"] != "list_flash" || args["cursor"] != "opaque-1" || args["offset"] != nil {
				t.Errorf("分页协议不符：%v", args)
			}
			result = map[string]any{"content": []map[string]string{{"type": "text", "text": "此处不是 JSON"}},
				"structuredContent": map[string]any{"status": 200, "data": map[string]any{"items": []any{}, "next_cursor": "opaque-2", "has_more": true}}}
		default:
			t.Errorf("意外的方法 %s", req.Method)
		}
		if err := json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": result}); err != nil {
			t.Error(err)
		}
	}))
	defer server.Close()
	client := newClient(server.URL, "test-token")
	defer client.Close()
	body, err := client.call(t.Context(), "list_flash", map[string]any{"cursor": "opaque-1"}, false)
	if err != nil {
		t.Fatal(err)
	}
	var page Page[Story]
	if err := json.Unmarshal(body, &page); err != nil || page.NextCursor != "opaque-2" || !page.HasMore {
		t.Fatalf("结构化数据异常: %s %v", body, err)
	}
	mu.Lock()
	expected := []string{"initialize", "notifications/initialized", "tools/list", "resources/list", "resources/read", "tools/call"}
	if !reflect.DeepEqual(messages, expected) {
		mu.Unlock()
		t.Fatalf("MCP 会话顺序不符: %v", messages)
	}
	mu.Unlock()
	expireSession.Store(true)
	if _, err := client.call(t.Context(), "list_flash", map[string]any{"cursor": "opaque-1"}, false); err != nil {
		t.Fatalf("过期会话应重新发现并完成原请求: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	wantAfterExpiry := append([]string{"tools/call"}, expected...)
	if !reflect.DeepEqual(messages[len(expected):], wantAfterExpiry) {
		t.Fatalf("会话重连应只重新发现一次: %v", messages)
	}
}

func TestMCPDailyLimitStaysScopedToTool(t *testing.T) {
	c := newClient("http://localhost", "test-token")
	if err := c.reserve("list_flash", false, true); err != nil {
		t.Fatal(err)
	}
	if err := c.reserve("list_flash", false, false); !errors.Is(err, errDailyLimit) {
		t.Fatalf("应拒绝耗尽工具: %v", err)
	}
	if err := c.reserve("list_calendar", false, false); err != nil {
		t.Fatalf("日历不应被快讯额度影响: %v", err)
	}
}
