package lesson

import "context"

// Chat 是用户主动保存的课程问答快照。
type Chat struct {
	ID    string `json:"id"`
	Turns []Turn `json:"turns"`
}

// Turn 同时保存问题和当时的引用，避免日后按新版本重算。
type Turn struct {
	Question string `json:"question"`
	Answer   Answer `json:"answer"`
}

// HistoryStore 独立管理会话，知识重建不改变学习记录。
type HistoryStore interface {
	Save(context.Context, Chat) error
	History(context.Context) ([]Chat, error)
	Remove(context.Context, string) error
}
