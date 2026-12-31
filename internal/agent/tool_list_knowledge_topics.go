package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"stock-dojo/internal/knowledge"
	"strings"
)

// ListTopicsTool 返回当前大师完整的核心思想框架和全部专题目录，适用于体系总览与新手入门规划。
type ListTopicsTool struct {
	masters *knowledge.MasterRegistry // 多大师只读注册表
	mind    knowledge.Mind            // 单大师回退用核心思想总纲
	topics  []knowledge.Topic         // 单大师回退用专题目录
}

// Name 返回知识体系导航工具的注册名称。
func (t *ListTopicsTool) Name() string { return "list_knowledge_topics" }

// Description 返回供模型理解体系目录查询能力的说明文本。
func (t *ListTopicsTool) Description() string {
	return "读取当前大师完整的核心炒股思想框架与全部已整理的专题目录，适合回答“你会什么”“从哪里开始学”“整套体系包含哪些战法”等全局导航问题。"
}

// Parameters 返回知识体系导航工具的空入参 JSON Schema 定义。
func (t *ListTopicsTool) Parameters() map[string]any {
	return map[string]any{
		"type":       "object",
		"properties": map[string]any{},
	}
}

// Execute 返回当前大师的思想框架与全部专题目录，并将前若干专题写入运行态元数据。
func (t *ListTopicsTool) Execute(_ context.Context, _ json.RawMessage, state *RunState) (ToolResult, error) {
	mind := t.mind
	topics := t.topics
	if t.masters != nil {
		masterID := ""
		if state != nil {
			masterID = state.MasterID
		}
		m := t.masters.Resolve(masterID)
		mind = m.Mind
		topics = m.Topics
	}
	if state != nil && len(topics) > 0 {
		state.AddTopics(topics[:min(maxMatchedTopics, len(topics))])
	}
	var b strings.Builder
	b.WriteString("### 核心思想框架\n")
	for _, layer := range mind.Framework {
		fmt.Fprintf(&b, "- **%s**：%s\n", layer.Layer, layer.Summary)
	}
	b.WriteString("\n### 全部专题目录\n")
	for i, topic := range topics {
		fmt.Fprintf(&b, "%d. **%s**（%s）：%s\n", i+1, topic.Name, topic.Category, topic.Summary)
	}
	return ToolResult{Content: b.String()}, nil
}
