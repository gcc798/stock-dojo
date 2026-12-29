package knowledge

import "context"

// Chat 表示一条持久化的完整会话记录，支持随时重新打开并继续多轮对话。
type Chat struct {
	ID        string `json:"id"`                   // 会话唯一标识
	Title     string `json:"title,omitempty"`      // 会话标题（默认取首轮提问，可手动重命名）
	CreatedAt int64  `json:"created_at,omitempty"` // 会话创建时间戳（毫秒）
	UpdatedAt int64  `json:"updated_at,omitempty"` // 会话最后更新时间戳（毫秒）
	Turns     []Turn `json:"turns"`                // 按时间顺序排列的问答轮次列表
}

// Turn 同时保存单轮提问和当时的答复与出处，避免日后索引变更导致历史漂移。
type Turn struct {
	Question string `json:"question"` // 本轮用户提问原文
	Answer   Answer `json:"answer"`   // 本轮系统答复、参考依据与盘面快照
}

// HistoryStore 独立持久化会话与逐轮内容，知识索引重建不会清空聊天记录。
type HistoryStore interface {
	Save(context.Context, Chat) error
	GetChat(context.Context, string) (Chat, error)
	AppendTurn(context.Context, string, Turn) (Chat, error)
	Rename(context.Context, string, string) error
	History(context.Context) ([]Chat, error)
	Remove(context.Context, string) error
}
