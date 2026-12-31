package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
)

// LoadSkillTool 支持模型看到第 1 层轻量技能目录后，按需加载未预激活技能的完整 SKILL.md 指引并解锁其工具白名单。
type LoadSkillTool struct {
	skills *SkillRegistry // 领域技能注册表与按需正文加载器
}

// Name 返回技能按需加载工具的注册名称。
func (t *LoadSkillTool) Name() string { return "load_skill" }

// Description 返回供模型理解渐进式按需加载领域技能的说明文本。
func (t *LoadSkillTool) Description() string {
	return "按技能 ID 从本地技能目录按需加载尚未激活的领域技能完整操作指南，并自动解锁该技能所需的配套工具。"
}

// Parameters 返回技能按需加载工具的 JSON Schema 入参定义。
func (t *LoadSkillTool) Parameters() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"skill_id": map[string]any{
				"type":        "string",
				"description": "技能目录中列出的 skill_id（例如 stock-analysis）",
			},
		},
		"required": []string{"skill_id"},
	}
}

// Execute 按技能 ID 加载磁盘 SKILL.md 完整正文，并将该技能授权的工具追加到本轮运行态的动态白名单中。
func (t *LoadSkillTool) Execute(_ context.Context, raw json.RawMessage, state *RunState) (ToolResult, error) {
	var args struct {
		SkillID string `json:"skill_id"` // 需要加载的技能唯一标识
	}
	if err := json.Unmarshal(raw, &args); err != nil {
		return ToolResult{}, fmt.Errorf("参数解析失败: %w", err)
	}
	id := strings.TrimSpace(args.SkillID)
	skill, ok := t.skills.Get(id)
	if !ok {
		return ToolResult{Content: fmt.Sprintf("未找到编号为 %q 的领域技能。", id)}, nil
	}
	resolved, err := t.skills.Resolve(skill)
	if err != nil {
		return ToolResult{}, err
	}
	if state != nil && len(resolved.ToolNames) > 0 {
		state.UnlockTools(resolved.ToolNames)
	}
	slog.Info("模型按需加载技能", "req_id", reqIDOf(state), "skill", resolved.ID, "tools", strings.Join(resolved.ToolNames, ","))
	return ToolResult{Content: fmt.Sprintf("### 技能：%s（%s）\n%s", resolved.Name, resolved.ID, resolved.Instructions)}, nil
}
