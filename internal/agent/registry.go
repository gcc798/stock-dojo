package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sync"
	"time"

	"stock-dojo/internal/knowledge"
	"stock-dojo/internal/retrieval"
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

type cachedSkillBody struct {
	body    string    // 从磁盘读取并去除 Frontmatter 的技能正文
	modTime time.Time // 磁盘文件的最近修改时间，用于判断热更新
}

// SkillRegistry 管理领域技能元数据目录，并在命中时按需加载（及热更新）磁盘 SKILL.md 正文。
type SkillRegistry struct {
	mu        sync.RWMutex               // 保护技能列表与磁盘正文缓存的读写锁
	skills    []Skill                    // 已注册的全部领域技能元数据列表
	bodyCache map[string]cachedSkillBody // 按技能 ID 缓存的磁盘正文及文件修改时间
}

// NewSkillRegistry 创建技能注册表。
func NewSkillRegistry(skills ...Skill) *SkillRegistry {
	return &SkillRegistry{
		skills:    append([]Skill(nil), skills...),
		bodyCache: map[string]cachedSkillBody{},
	}
}

// Register 追加一个领域技能。
func (r *SkillRegistry) Register(s Skill) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.skills = append(r.skills, s)
}

// All 返回已注册的全部技能元数据副本，供第 1 层轻量目录展示与启动统计使用。
func (r *SkillRegistry) All() []Skill {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return slices.Clone(r.skills)
}

// Get 按 ID 查找已注册技能的元数据。
func (r *SkillRegistry) Get(id string) (Skill, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	for _, s := range r.skills {
		if s.ID == id {
			return s, true
		}
	}
	return Skill{}, false
}

// Resolve 按需加载指定技能的完整操作指引正文；磁盘文件修改时自动热加载最新内容。
func (r *SkillRegistry) Resolve(s Skill) (Skill, error) {
	body, err := r.loadSkillInstructionsCached(s)
	if err != nil {
		return Skill{}, err
	}
	s.Instructions = body
	return s, nil
}

// Match 根据本轮问题和对话历史筛选激活的技能，并汇总去重后的授权工具名列表。
func (r *SkillRegistry) Match(question string, history []knowledge.ChatMessage) ([]Skill, []string) {
	r.mu.RLock()
	skills := slices.Clone(r.skills)
	r.mu.RUnlock()

	var active []Skill
	var toolNames []string
	for _, s := range skills {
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
