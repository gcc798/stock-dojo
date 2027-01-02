package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"stock-dojo/internal/knowledge"
	"stock-dojo/internal/llm"
	"stock-dojo/internal/retrieval"
	"strings"
)

// maxMatchedTopics 限制单次检索关联的专题数量。
const maxMatchedTopics = 3

// SearchKnowledgeTool 在本机多来源知识库与当前大师专题库中执行按大师严格隔离的混合检索。
type SearchKnowledgeTool struct {
	repo    knowledge.Repository      // 本地知识片段检索仓库
	encoder *retrieval.Encoder        // 本机向量编码器（为空时降级全文检索）
	masters *knowledge.MasterRegistry // 多大师只读注册表（非空时按 state.MasterID 严格隔离检索）
	catalog knowledge.Catalog         // 单大师回退用教学卡片与补充要点
	topics  []knowledge.Topic         // 单大师回退用跨来源专题目录
}

// Name 返回知识库检索工具的注册名称。
func (t *SearchKnowledgeTool) Name() string { return "search_knowledge" }

// Description 返回供模型理解知识库检索能力的说明文本。
func (t *SearchKnowledgeTool) Description() string {
	return "在当前大师专属的本机知识库（全文 FTS5 + 语义向量混合检索）与专题目录中，检索与指定战法、交易概念、盘面现象相关的核心逻辑与原文参考依据。"
}

// Parameters 返回知识库检索工具的 JSON Schema 入参定义。
func (t *SearchKnowledgeTool) Parameters() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"query": map[string]any{
				"type":        "string",
				"description": "精炼的中文检索词或短句，包含核心战法、概念或盘面状态（如：炸板六原则 题材分化 后排修复）",
			},
		},
		"required": []string{"query"},
	}
}

// Execute 执行按大师严格隔离的跨来源混合检索并关联专题与核验要点，将可溯源原文写入运行态供前端折叠展示。
func (t *SearchKnowledgeTool) Execute(ctx context.Context, raw json.RawMessage, state *RunState) (ToolResult, error) {
	var args struct {
		Query string `json:"query"` // 用于检索或精确匹配的输入文本
	}
	if err := json.Unmarshal(raw, &args); err != nil {
		return ToolResult{}, fmt.Errorf("参数解析失败: %w", err)
	}
	query := strings.TrimSpace(args.Query)
	if query == "" && state != nil {
		query = state.Question
	}
	if query == "" {
		return ToolResult{}, errors.New("query 不能为空")
	}

	prev := ""
	masterID := ""
	if state != nil {
		prev = state.Previous
		masterID = state.MasterID
	}
	topics := t.topics
	catalog := t.catalog
	if t.masters != nil {
		m := t.masters.Resolve(masterID)
		masterID = m.ID
		topics = m.Topics
		catalog = m.Catalog
	}
	matchedTopics := knowledge.MatchTopics(topics, query, maxMatchedTopics)
	card := knowledge.Match(catalog.Cards, query, prev)

	rows, notice, err := retrieval.SearchDiverseForMaster(ctx, t.repo, t.encoder, masterID, query)
	if err != nil {
		return ToolResult{}, err
	}
	kind := "lexical"
	if strings.Contains(notice, "混合检索") {
		kind = "hybrid"
	}

	bundle, err := llm.PrepareMentorBundle(ctx, t.repo, rows, matchedTopics, card, catalog.Supplements, query)
	if err != nil {
		return ToolResult{}, err
	}
	if state != nil {
		state.AddTopics(bundle.Topics)
		state.AddSources(bundle.Sources, kind)
		if card != nil && state.Card == nil {
			state.Card = card
		}
	}
	topicNames := make([]string, 0, len(bundle.Topics))
	for _, tp := range bundle.Topics {
		topicNames = append(topicNames, tp.Name)
	}
	modeLabel := "关键词检索"
	if kind == "hybrid" {
		modeLabel = "混合检索"
	}
	slog.Info("知识检索",
		"req_id", reqIDOf(state),
		"master", masterID,
		"mode", modeLabel,
		"query", query,
		"hits", len(bundle.Sources),
		"topics", strings.Join(topicNames, "、"),
	)

	var b strings.Builder
	if len(bundle.Topics) > 0 {
		b.WriteString("### 命中的核心专题脉络\n")
		for _, topic := range bundle.Topics {
			fmt.Fprintf(&b, "- **%s（%s）**：%s\n", topic.Name, topic.Category, topic.Summary)
			for _, rule := range topic.Rules {
				fmt.Fprintf(&b, "  - %s\n", rule)
			}
		}
	}
	if card != nil && len(card.Unknown) > 0 {
		fmt.Fprintf(&b, "\n### 需注意的边界\n- 知识库未给出固定数值或未涵盖的部分：%s\n", strings.Join(card.Unknown, "、"))
	}
	if len(bundle.Evidence) > 0 {
		b.WriteString("\n### 检索到的知识参考片段\n")
		for i, item := range bundle.Evidence {
			fmt.Fprintf(&b, "%d. 《%s》\n%s\n\n", i+1, item.Source.Title, item.Text)
		}
	} else {
		b.WriteString("未检索到直接匹配的知识库片段；若是询问未涵盖的虚构概念，请坦诚说明知识库里没有相关内容。")
	}
	return ToolResult{Content: b.String()}, nil
}
