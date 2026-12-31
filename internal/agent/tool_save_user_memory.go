package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"stock-dojo/internal/knowledge"
)

// SaveUserMemoryTool 将用户明确表达的长期交易偏好、盯盘条件或自选关注方向沉淀到跨会话记忆库。
type SaveUserMemoryTool struct {
	store knowledge.MemoryStore // 跨会话用户长期记忆存储
}

// Name 返回长期记忆写入工具的注册名称。
func (t *SaveUserMemoryTool) Name() string { return "save_user_memory" }

// Description 返回供模型理解何时沉淀跨会话长期记忆的说明文本。
func (t *SaveUserMemoryTool) Description() string {
	return "当用户明确表达长期稳定的个人交易画像（如偏短线低吸/波段、能否全天盯盘、固定仓位风控纪律、长期关注板块或自选方向）时，保存为跨会话长期记忆。不要保存一次性闲聊或单日行情噪音。"
}

// Parameters 返回长期记忆写入工具的 JSON Schema 入参定义。
func (t *SaveUserMemoryTool) Parameters() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"category": map[string]any{
				"type":        "string",
				"description": "记忆分类：style（交易风格）、watchlist（关注标的/方向）、discipline（风控纪律）、general（通用画像）",
			},
			"content": map[string]any{
				"type":        "string",
				"description": "简洁明确的一句话长期记忆内容（不超过 120 字）",
			},
		},
		"required": []string{"content"},
	}
}

// Execute 将新识别的长期用户画像写入 SQLite，并返回确认结果供模型自然告知用户。
func (t *SaveUserMemoryTool) Execute(ctx context.Context, raw json.RawMessage, state *RunState) (ToolResult, error) {
	var args struct {
		Category string `json:"category"` // 记录所属的业务类别
		Content  string `json:"content"`  // 消息正文或业务内容
	}
	if err := json.Unmarshal(raw, &args); err != nil {
		return ToolResult{}, fmt.Errorf("参数解析失败: %w", err)
	}
	saved, err := t.store.UpsertMemory(ctx, knowledge.MemoryItem{
		Category: args.Category,
		Content:  args.Content,
	})
	if err != nil {
		return ToolResult{}, err
	}
	slog.Info("长期记忆落库", "req_id", reqIDOf(state), "category", saved.Category, "content", saved.Content)
	return ToolResult{Content: fmt.Sprintf("已写入长期记忆（%s）：%s", saved.Category, saved.Content)}, nil
}
