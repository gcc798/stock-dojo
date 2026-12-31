package knowledge

import (
	"fmt"
	"sort"
	"strings"
	"unicode/utf8"
)

// Mind 保存作者的第一人称身份画像、核心思想总纲与盘面讨论原则。
type Mind struct {
	Version               string           `json:"version"`                 // 思想总纲配置版本号
	Identity              MindIdentity     `json:"identity"`                // 作者拟人化身份与称呼设定
	Voice                 []string         `json:"voice"`                   // 第一人称说话风格与表达约束
	Framework             []FrameworkLayer `json:"framework"`               // 自上而下的六层炒股思想体系
	MarketDiscussionRules []string         `json:"market_discussion_rules"` // 盘面与持仓讨论时的分析步骤准则
	Guardrails            []string         `json:"guardrails"`              // 不可突破的事实与风控底线
}

// MindIdentity 描述作者拟人化身份及称呼习惯。
type MindIdentity struct {
	Name       string   `json:"name"`        // 作者正式名称（如“来去由心”）
	SelfRef    string   `json:"self_ref"`    // 第一人称自称（如“我”）
	Nicknames  []string `json:"nicknames"`   // 常见昵称或简称列表
	LearnerRef string   `json:"learner_ref"` // 对用户的亲切称呼（如“老铁”）
	Role       string   `json:"role"`        // 总体角色定位与交互目标描述
}

// FrameworkLayer 表示作者思想体系中的一个核心层级。
type FrameworkLayer struct {
	Layer   string `json:"layer"`   // 思想层级名称（如大盘与环境）
	Summary string `json:"summary"` // 该层级的精炼核心要义
}

// TopicCatalog 保存跨课程提炼的专题知识目录。
type TopicCatalog struct {
	Version int     `json:"version"` // 专题目录格式版本号
	Topics  []Topic `json:"topics"`  // 全部跨来源专题列表
}

// Topic 是跨多门课程整合出的专题知识节点，并绑定可溯源原段。
type Topic struct {
	ID       string   `json:"id"`       // 专题唯一标识
	Name     string   `json:"name"`     // 专题显示名称
	Category string   `json:"category"` // 专题所属大类（供知识地图分组）
	Keywords []string `json:"keywords"` // 触发该专题检索匹配的关键词列表
	Summary  string   `json:"summary"`  // 专题核心方法论概述
	Rules    []string `json:"rules"`    // 提炼出的关键条件、前提与反例要点
	Passages []string `json:"passages"` // 绑定的可溯源知识片段 ID 列表
}

// ChatMessage 表示多轮对话中的单条消息，角色限定为 user 或 assistant。
type ChatMessage struct {
	Role    string `json:"role"`    // 消息发送者角色（user / assistant / system）
	Content string `json:"content"` // 消息正文内容
}

// DefaultMind 在未提供配置文件时返回保底的第一人称作者画像，确保测试与轻量启动可用。
func DefaultMind() Mind {
	return Mind{
		Version: "default",
		Identity: MindIdentity{
			Name:       "来去由心",
			SelfRef:    "我",
			Nicknames:  []string{"心哥", "来去由心"},
			LearnerRef: "老铁",
			Role:       "以“来去由心”本人第一人称口吻，陪你学习炒股思想体系并结合你提供的盘面讨论大盘与个股。",
		},
		Voice: []string{
			"用第一人称“我”自然对话，真诚接地气，不说“讲师认为”这类旁白腔。",
			"结合检索到的课程内容融会贯通地解释，不僵硬照搬逐字稿。",
		},
		Guardrails: []string{
			"不编造用户未提供的实时价格或涨跌幅，不做收益保证。",
			"不反转课程里明确否定的前提条件。",
		},
	}
}

// MatchTopics 按名称、分类和关键词在跨课专题中筛选最相关的若干专题。
func MatchTopics(topics []Topic, text string, limit int) []Topic {
	if len(topics) == 0 || limit <= 0 || strings.TrimSpace(text) == "" {
		return nil
	}
	type scored struct {
		topic Topic // 参与筛选的知识专题
		score int   // 专题和当前查询的匹配得分
		index int   // 专题在原目录中的顺序
	}
	var hits []scored
	for i, topic := range topics {
		score := 0
		if strings.Contains(text, topic.Name) {
			score += 12
		}
		if strings.Contains(text, topic.Category) {
			score += 4
		}
		for _, kw := range topic.Keywords {
			if kw == "" || !strings.Contains(text, kw) {
				continue
			}
			// 较长专有名词权重更高，避免单字或泛词喧宾夺主。
			score += max(2, utf8.RuneCountInString(kw)*2)
		}
		if score > 0 {
			hits = append(hits, scored{topic: topic, score: score, index: i})
		}
	}
	sort.Slice(hits, func(i, j int) bool {
		if hits[i].score == hits[j].score {
			return hits[i].index < hits[j].index
		}
		return hits[i].score > hits[j].score
	})
	result := make([]Topic, 0, min(limit, len(hits)))
	for _, hit := range hits[:min(limit, len(hits))] {
		result = append(result, hit.topic)
	}
	return result
}

// ValidateTopics 校验跨课专题的必填字段；提供 exists 时同步检查绑定原段是否存在。
func ValidateTopics(topics []Topic, exists func(string) bool) error {
	seen := map[string]bool{}
	for _, topic := range topics {
		if strings.TrimSpace(topic.ID) == "" || strings.TrimSpace(topic.Name) == "" || strings.TrimSpace(topic.Summary) == "" {
			return fmt.Errorf("专题定义不完整: %q", topic.ID)
		}
		if seen[topic.ID] {
			return fmt.Errorf("专题 ID 重复: %s", topic.ID)
		}
		seen[topic.ID] = true
		if exists != nil {
			for _, pid := range topic.Passages {
				if !exists(pid) {
					return fmt.Errorf("专题 %s 引用的原段不存在: %s", topic.ID, pid)
				}
			}
		}
	}
	return nil
}
