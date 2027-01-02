// Package agent 提供零框架的垂直领域 Agent 核心范式：Skill 路由、Tool 注册表与多步流式循环。
package agent

import (
	"context"
	"encoding/json"
	"slices"
	"sync"
	"time"

	"stock-dojo/internal/knowledge"
	"stock-dojo/internal/market"
	"stock-dojo/internal/retrieval"
	"stock-dojo/internal/tsstore"
)

// Tool 定义 Agent 可调用的单一原子能力；实现方应保持无状态与可独立复用。
type Tool interface {
	Name() string
	Description() string
	Parameters() map[string]any
	Execute(ctx context.Context, args json.RawMessage, state *RunState) (ToolResult, error)
}

// ToolResult 表示单次工具执行返回给模型的结构化观察摘要。
type ToolResult struct {
	Content    string // 注入给大模型阅读的结构化事实文本
	NoProgress bool   // 本次调用是否未取得有效新证据（如空搜索结果），供无进展熔断参考
}

// Skill 封装一类业务场景的思维指引与授权工具集，支持从磁盘 SKILL.md 按需加载正文并热更新。
type Skill struct {
	ID             string                                                      // 技能唯一标识（如 stock-analysis）
	Name           string                                                      // 技能中文显示名称
	Description    string                                                      // 技能职责说明（第 1 层目录索引展示用）
	FilePath       string                                                      // 对应的磁盘 SKILL.md 文件路径（为空时使用内联 Instructions）
	AlwaysActive   bool                                                        // 是否在每轮对话中默认激活
	RequiresMarket bool                                                        // 是否依赖行情数据源（禁用行情时自动跳过）
	MatchStockCode bool                                                        // 是否在出现 6 位 A 股代码时自动激活
	ToolNames      []string                                                    // 该技能授权调用的原子工具白名单
	Cues           []string                                                    // 触发该技能激活的关键词列表
	ExcludeCues    []string                                                    // 命中这些纯理论关键词时不触发激活
	Instructions   string                                                      // 注入系统提示词的领域分析步骤与红线指引（磁盘技能按需加载）
	Match          func(question string, history []knowledge.ChatMessage) bool // 条件激活判定函数
}

// Request 封装单轮用户对话输入及本轮私有的大师选择、记忆上下文与用量观测回调。
type Request struct {
	RequestID        string                                           // 单次请求链路追踪号（如 r-0001）
	MasterID         string                                           // 本轮对话选定的大师唯一标识（空时回退默认大师）
	Question         string                                           // 本轮用户提问内容
	Previous         string                                           // 上一轮主题标识，用于简短追问承接
	HandoverNote     string                                           // 跨大师转问或看板带入的纯客观背景（不含前一位大师观点）
	PortfolioContext string                                           // 每轮实时读取的用户账户总资金、持仓 T+1 仓位、双成本、盈亏与自选摘要（可选）
	SessionSummary   string                                           // 当前会话已滚动压缩的历史纪要（可选）
	MarketClock      *market.MarketClock                              // 本轮对话的权威北京时间与 A 股交易日历状态（为空时自动按本地时钟兜底）
	UserMemories     []knowledge.MemoryItem                           // 跨会话、跨大师共享的用户长期画像与交易偏好列表（可选）
	History          []knowledge.ChatMessage                          // 热窗口内保留的近期对话消息列表
	Observe          func(retrieval.Usage)                            // 本轮私有的大模型 Token 用量观测回调（避免写入单例 Runtime）
	ChatID           string                                           // 关联会话 ID（供观测台按会话聚合）
	ChatTitle        string                                           // 关联会话标题（供观测台展示）
	StockCode        string                                           // 关联 6 位标的（可选）
	StockName        string                                           // 关联标的名称（可选）
	SourceScene      string                                           // 触发来源场景（radar_card / direct 等）
	OnTrace          func(tsstore.LLMTrace, []tsstore.LLMObservation) // 本轮结束后的全链路追踪落库回调（可选）
}

// EventKind 标识 Agent 运行过程中对外发出的事件类型，与传输协议（SSE/JSON）解耦。
type EventKind string

const (
	EventStatus EventKind = "status" // 运行状态提示（如正在思考）
	EventMeta   EventKind = "meta"   // 元数据更新（参考依据、命中专题、盘面快照）
	EventDelta  EventKind = "delta"  // 流式生成的正文增量片段
	EventDone   EventKind = "done"   // 本轮对话最终完成事件
)

// Event 是 Agent 向调用层输出的不可变状态或增量事件。
type Event struct {
	Kind      EventKind             // 事件类型
	Label     string                // 状态提示文案（EventStatus 时有效）
	Retrieval string                // 知识检索模式：hybrid 或 lexical（EventMeta 时有效）
	Topics    []string              // 命中的专题名称列表（EventMeta 时有效）
	Sources   []knowledge.Source    // 收集到的知识库参考依据（EventMeta 时有效）
	Market    *market.StockSnapshot // 最新拉取的个股客观盘面快照（EventMeta 时有效）
	Delta     string                // 单次推送的正文增量文本（EventDelta 时有效）
	Answer    *knowledge.Answer     // 最终封装好的完整答复对象（EventDone 时有效）
	Fallback  bool                  // 是否因模型异常走了离线降级兜底（EventDone 时有效）
}

// EventSink 接收 Agent 实时产出的事件。
type EventSink func(Event)

// RunState 保存单次 Agent 执行过程中各工具并发沉淀的参考依据、专题、盘面快照与动态解锁工具。
type RunState struct {
	mu            sync.Mutex              // 并发工具回写状态时的互斥锁
	RequestID     string                  // 单次请求链路追踪号
	MasterID      string                  // 本轮生效的大师唯一标识（用于工具层知识库严格隔离）
	MasterName    string                  // 本轮生效的大师显示名称
	Question      string                  // 当前轮用户原始提问
	Previous      string                  // 上一轮主题标识
	History       []knowledge.ChatMessage // 当前轮输入的历史对话
	RetrievalKind string                  // 实际生效的知识检索模式（hybrid / lexical）
	Card          *knowledge.Card         // 命中的单篇教学卡片（可选）
	Topics        []knowledge.Topic       // 本轮累计命中的跨来源专题（已去重）
	Sources       []knowledge.Source      // 本轮累计召回的知识参考依据（已去重）
	Markets       []*market.StockSnapshot // 本轮拉取到的个股盘面快照列表
	ToolTrace     []string                // 本轮实际执行过的工具名称轨迹
	UnlockedTools []string                // 本轮通过 load_skill 按需动态解锁的额外工具白名单
	seenCalls     map[string]time.Time    // 本轮已执行的工具调用键及最近执行时间，用于按数据窗口去重
}

// NewRunState 初始化单次运行的并发安全状态容器。
func NewRunState(req Request) *RunState {
	return &RunState{
		RequestID:     req.RequestID,
		MasterID:      req.MasterID,
		Question:      req.Question,
		Previous:      req.Previous,
		History:       req.History,
		RetrievalKind: "lexical",
	}
}

// RecordToolTrace 记录本轮调用过的工具轨迹，便于排查与验收。
func (s *RunState) RecordToolTrace(entry string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ToolTrace = append(s.ToolTrace, entry)
}

// CheckAndRecordToolCall 检查同轮工具调用是否仍在有效去重窗口内；
// 若已命中窗口则返回 true（视为重复调用），否则记录本次时间并返回 false。
func (s *RunState) CheckAndRecordToolCall(key string, window time.Duration, now time.Time) bool {
	if s == nil || key == "" || window <= 0 {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.seenCalls == nil {
		s.seenCalls = map[string]time.Time{}
	}
	if prev, ok := s.seenCalls[key]; ok && now.Sub(prev) < window {
		return true
	}
	s.seenCalls[key] = now
	return false
}

// AddSources 合并去重工具检索到的参考依据片段。
func (s *RunState) AddSources(rows []knowledge.Source, retrievalKind string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if retrievalKind == "hybrid" {
		s.RetrievalKind = "hybrid"
	}
	for _, row := range rows {
		if row.ID == "" {
			continue
		}
		if !slices.ContainsFunc(s.Sources, func(existing knowledge.Source) bool { return existing.ID == row.ID }) {
			s.Sources = append(s.Sources, row)
		}
	}
	if len(s.Sources) > 10 {
		s.Sources = s.Sources[:10]
	}
}

// AddTopics 合并去重命中的跨来源专题。
func (s *RunState) AddTopics(topics []knowledge.Topic) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, topic := range topics {
		if topic.ID == "" {
			continue
		}
		if !slices.ContainsFunc(s.Topics, func(existing knowledge.Topic) bool { return existing.ID == topic.ID }) {
			s.Topics = append(s.Topics, topic)
		}
	}
}

// AddMarket 记录本轮拉取到的个股盘面快照（同代码覆盖为最新）。
func (s *RunState) AddMarket(snap *market.StockSnapshot) {
	if snap == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, existing := range s.Markets {
		if existing.Stock.Code == snap.Stock.Code {
			s.Markets[i] = snap
			return
		}
	}
	s.Markets = append(s.Markets, snap)
}

// LatestMarket 返回本轮最近拉取的一份个股盘面快照（前端折叠面板展示用）。
func (s *RunState) LatestMarket() *market.StockSnapshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.Markets) == 0 {
		return nil
	}
	return s.Markets[len(s.Markets)-1]
}

// UnlockTools 记录本轮通过按需加载技能而新解锁的工具名称，供下一步模型循环生效。
func (s *RunState) UnlockTools(names []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, name := range names {
		if name != "" && !slices.Contains(s.UnlockedTools, name) {
			s.UnlockedTools = append(s.UnlockedTools, name)
		}
	}
}

// UnlockedToolsSnapshot 并发安全地复制当前已动态解锁的工具名称列表。
func (s *RunState) UnlockedToolsSnapshot() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.UnlockedTools)
}

// SnapshotMeta 安全复制当前已收集的元数据，供流式事件推送或最终封装使用。
func (s *RunState) SnapshotMeta() (retrievalKind string, topics []knowledge.Topic, sources []knowledge.Source, latest *market.StockSnapshot) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.Markets) > 0 {
		latest = s.Markets[len(s.Markets)-1]
	}
	return s.RetrievalKind, slices.Clone(s.Topics), slices.Clone(s.Sources), latest
}

// toToolSpec 将内部 Tool 接口转换为推理层协议结构。
func toToolSpec(t Tool) retrieval.ToolSpec {
	return retrieval.ToolSpec{
		Name:        t.Name(),
		Description: t.Description(),
		Parameters:  t.Parameters(),
	}
}
