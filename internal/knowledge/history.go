package knowledge

import "context"

// ChatMeta 描述创建或续聊会话时可选附加的业务元数据（如从实战看板关联股票与规则标题）。
type ChatMeta struct {
	Title       string `json:"title,omitempty"`        // 可选：指定新会话的规则标题（例如 股票简称/代码-实战）
	StockCode   string `json:"stock_code,omitempty"`   // 可选：关联的 6 位 A 股代码
	StockName   string `json:"stock_name,omitempty"`   // 可选：关联的股票简称
	SourceScene string `json:"source_scene,omitempty"` // 可选：触发来源场景（如 radar）
}

// Chat 表示一条持久化的完整会话记录，绑定到单一位大师，支持随时重新打开并继续多轮对话。
type Chat struct {
	ID               string `json:"id"`                           // 会话唯一标识
	MasterID         string `json:"master_id,omitempty"`          // 会话绑定的大师唯一标识（默认 laiquyouxin）
	Title            string `json:"title,omitempty"`              // 会话标题（默认取首轮提问，看板触发按规则命名，可手动重命名）
	StockCode        string `json:"stock_code,omitempty"`         // 可选：关联的 6 位 A 股代码（用于看板与会话双向联动复用）
	StockName        string `json:"stock_name,omitempty"`         // 可选：关联的股票简称
	SourceScene      string `json:"source_scene,omitempty"`       // 可选：会话触发来源（如 radar）
	CreatedAt        int64  `json:"created_at,omitempty"`         // 会话创建时间戳（纳秒）
	UpdatedAt        int64  `json:"updated_at,omitempty"`         // 会话最后更新时间戳（纳秒）
	Summary          string `json:"summary,omitempty"`            // 滚动压缩后的历史会话纪要
	SummaryUntilTurn int    `json:"summary_until_turn,omitempty"` // 摘要已覆盖到的最新轮次序号（从 1 开始，0 表示尚未压缩）
	Turns            []Turn `json:"turns"`                        // 按时间顺序排列的问答轮次列表
}

// Turn 同时保存单轮提问和当时的答复与出处，避免日后索引变更导致历史漂移。
type Turn struct {
	Question string `json:"question"` // 本轮用户提问原文
	Answer   Answer `json:"answer"`   // 本轮系统答复、参考依据与盘面快照
}

// MemoryItem 表示一条跨会话、跨大师全局共享的用户长期画像或交易偏好记忆。
type MemoryItem struct {
	ID        string `json:"id"`                   // 记忆唯一标识
	Category  string `json:"category"`             // 记忆分类（如 style / watchlist / discipline / general）
	Content   string `json:"content"`              // 简洁明确的中文记忆内容
	UpdatedAt int64  `json:"updated_at,omitempty"` // 最近更新时间戳（纳秒）
}

// HistoryStore 独立持久化会话与逐轮内容，知识索引重建不会清空聊天记录。
type HistoryStore interface {
	Save(context.Context, Chat) error
	GetChat(context.Context, string) (Chat, error)
	AppendTurn(context.Context, string, Turn) (Chat, error)
	AppendTurnForMaster(ctx context.Context, chatID, masterID string, turn Turn) (Chat, error)
	AppendTurnWithMeta(ctx context.Context, chatID, masterID string, meta ChatMeta, turn Turn) (Chat, error)
	UpdateSessionSummary(ctx context.Context, chatID string, expectedUntilTurn, newUntilTurn int, summary string) (bool, error)
	Rename(context.Context, string, string) error
	History(context.Context) ([]Chat, error)
	Remove(context.Context, string) error
}

// MemoryStore 管理跨会话的用户长期记忆，支持透明查看、新增、更新与删除。
type MemoryStore interface {
	ListMemories(ctx context.Context) ([]MemoryItem, error)
	UpsertMemory(ctx context.Context, item MemoryItem) (MemoryItem, error)
	DeleteMemory(ctx context.Context, id string) error
}
