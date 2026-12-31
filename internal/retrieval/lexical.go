package retrieval

import (
	"context"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"stock-dojo/internal/knowledge"
)

// searchLexicalForMaster 优先使用存储提供的按大师全文查询。旧存储由后续阶段过滤可识别的跨大师证据。
func searchLexicalForMaster(ctx context.Context, db knowledge.Repository, masterID, q string) ([]knowledge.Source, error) {
	if mr, ok := db.(knowledge.MasterRepository); ok && masterID != "" {
		return mr.SearchForMaster(ctx, masterID, q)
	}
	return db.Search(ctx, q)
}

// RewriteSearchQuery 在多轮追问或粘贴长盘面描述时提炼精炼检索词；失败时自动退回启发式截断。
func (m Inference) RewriteSearchQuery(ctx context.Context, question string, history []knowledge.ChatMessage) string {
	trimmed := strings.TrimSpace(question)
	if trimmed == "" {
		return ""
	}
	// 单轮短问题直接检索，避免额外一次模型延迟。
	if len(history) == 0 && utf8.RuneCountInString(trimmed) <= 140 {
		return trimmed
	}
	// 显式点名某堂课且篇幅不长时保留原文，方便路由到指定课程和日期。
	if title, _ := knowledge.CourseReference(trimmed); title != "" && utf8.RuneCountInString(trimmed) <= 180 {
		return trimmed
	}
	fallback := compactSearchQuery(trimmed, history)
	if m.Provider == "" || (m.Provider == "deepseek" && m.APIKey == "") {
		return fallback
	}
	rewriteCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	var buf strings.Builder
	start := max(0, len(history)-4)
	for _, msg := range history[start:] {
		role := "用户"
		if msg.Role == "assistant" {
			role = "我"
		}
		fmt.Fprintf(&buf, "%s：%s\n", role, truncateRunes(msg.Content, 160))
	}
	fmt.Fprintf(&buf, "当前输入：%s", truncateRunes(trimmed, 800))

	// rewritePrompt 提炼追问检索词时使用的模型指令
	const rewritePrompt = `你是股票课程知识库的检索词提炼助手。根据对话上下文和用户当前输入（可能是追问，也可能是一段大盘/板块/个股盘面描述），提炼一句 12 到 60 字的中文检索词，覆盖最核心的战法、盘面状态或交易问题（如指数预案、情绪周期、题材分化、竞价三一、炸板回封、低吸、趋势平台修复、量价背离、不及预期卖点等）。只返回 JSON 对象 {"query":"检索词"}。`
	var res struct {
		Query string `json:"query"` // 用于检索或精确匹配的输入文本
	}
	if err := m.CompleteJSON(rewriteCtx, rewritePrompt, buf.String(), 96, false, &res); err != nil {
		return fallback
	}
	query := strings.TrimSpace(res.Query)
	if query == "" || utf8.RuneCountInString(query) > 200 {
		return fallback
	}
	return query
}

// compactSearchQuery 在无模型改写时将长输入或简短追问压成适合本地编码器的检索文本。
func compactSearchQuery(question string, history []knowledge.ChatMessage) string {
	trimmed := strings.TrimSpace(question)
	if utf8.RuneCountInString(trimmed) <= 24 && len(history) > 0 {
		for i := len(history) - 1; i >= 0; i-- {
			if history[i].Role == "user" && strings.TrimSpace(history[i].Content) != "" {
				return truncateRunes(strings.TrimSpace(history[i].Content)+" "+trimmed, 180)
			}
		}
	}
	return truncateRunes(trimmed, 180)
}

func truncateRunes(text string, limit int) string {
	runes := []rune(strings.TrimSpace(text))
	if len(runes) <= limit {
		return string(runes)
	}
	return string(runes[:limit])
}
