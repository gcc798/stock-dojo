package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"

	"gpjjv2/internal/knowledge"
	"gpjjv2/internal/retrieval"
)

// ToolRegistry 管理所有已注册原子工具，统一负责查找、协议导出与安全执行。
type ToolRegistry struct {
	order []string        // 保持注册顺序的工具名列表，确保导出协议稳定
	tools map[string]Tool // 工具名到具体实现的映射表
}

// NewToolRegistry 创建一个空的工具注册表。
func NewToolRegistry() *ToolRegistry {
	return &ToolRegistry{tools: map[string]Tool{}}
}

// Register 注册一个工具；同名工具会覆盖旧实现，便于测试替换。
func (r *ToolRegistry) Register(t Tool) {
	if t == nil || t.Name() == "" {
		return
	}
	if _, exists := r.tools[t.Name()]; !exists {
		r.order = append(r.order, t.Name())
	}
	r.tools[t.Name()] = t
}

// Get 按名称查找已注册工具。
func (r *ToolRegistry) Get(name string) (Tool, bool) {
	t, ok := r.tools[name]
	return t, ok
}

// Specs 按指定白名单导出工具定义；白名单为空时导出全部已注册工具。
func (r *ToolRegistry) Specs(allow []string) []retrieval.ToolSpec {
	var specs []retrieval.ToolSpec
	for _, name := range r.order {
		if len(allow) > 0 && !slices.Contains(allow, name) {
			continue
		}
		specs = append(specs, toToolSpec(r.tools[name]))
	}
	return specs
}

// Execute 按名称执行指定工具并记录调用轨迹。
func (r *ToolRegistry) Execute(ctx context.Context, name string, args json.RawMessage, state *RunState) (ToolResult, error) {
	tool, ok := r.tools[name]
	if !ok {
		return ToolResult{}, fmt.Errorf("未注册的工具: %s", name)
	}
	if len(args) == 0 {
		args = json.RawMessage(`{}`)
	}
	if state != nil {
		state.RecordToolTrace(name)
	}
	return tool.Execute(ctx, args, state)
}

// SkillRegistry 管理领域技能，按用户意图选择本轮激活的技能集合与工具白名单。
type SkillRegistry struct {
	skills []Skill // 已注册的全部领域技能列表
}

// NewSkillRegistry 创建技能注册表。
func NewSkillRegistry(skills ...Skill) *SkillRegistry {
	return &SkillRegistry{skills: append([]Skill(nil), skills...)}
}

// Register 追加一个领域技能。
func (r *SkillRegistry) Register(s Skill) {
	r.skills = append(r.skills, s)
}

// Match 根据本轮问题和对话历史筛选激活的技能，并汇总去重后的授权工具名列表。
func (r *SkillRegistry) Match(question string, history []knowledge.ChatMessage) ([]Skill, []string) {
	var active []Skill
	var toolNames []string
	for _, s := range r.skills {
		if s.AlwaysActive || (s.Match != nil && s.Match(question, history)) {
			active = append(active, s)
			for _, name := range s.ToolNames {
				if !slices.Contains(toolNames, name) {
					toolNames = append(toolNames, name)
				}
			}
		}
	}
	return active, toolNames
}
