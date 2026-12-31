package agent

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"time"
	"unicode/utf8"

	"stock-dojo/internal/knowledge"
	"stock-dojo/internal/retrieval"
	"stock-dojo/internal/tsstore"
)

// 会话热窗口与滚动摘要压缩阈值常量。
const (
	recentVerbatimTurns  = 4                // 热窗口保留的最近完整原文轮次（不压缩，保证紧邻追问细节准确）
	compactBatchTurns    = 4                // 滑出热窗口的未压缩老轮次达到该批次时触发一次滚动压缩（保护前缀缓存稳定）
	compactTriggerRunes  = 6000             // 或未压缩老轮次累计字符数达到该阈值时提前触发压缩
	compactTurnClipRunes = 600              // 参与摘要压缩的单条旧消息最大截断字符数
	compactTimeout       = 15 * time.Second // 单次后台摘要压缩的模型请求超时上限
	maxSummaryTokens     = 600              // 滚动摘要生成的最大输出 Token 预算
	maxSummaryRunes      = 900              // 落库保存的会话摘要最大字符数
)

// SessionContext 表示为单轮对话准备好的完整上下文视图（已压缩历史纪要 + 热窗口原文）。
type SessionContext struct {
	Summary          string                  // 已压缩的历史会话纪要（稳定前缀，利于命中 Prompt Cache）
	RecentHistory    []knowledge.ChatMessage // 热窗口内保留的最近完整对话消息列表
	PreviousTopic    string                  // 上一轮命中的主题或卡片 ID
	TotalTurns       int                     // 该会话当前已持久化的总轮次数
	SummaryUntilTurn int                     // 摘要已覆盖到的最新轮次序号
	CompressedNow    bool                    // 本轮是否新触发并成功落库了一次滚动压缩
}

// ContextManager 负责将持久化会话按“热窗口 + 惰性滚动摘要”装配为模型上下文；本身无可变状态，可全局并发复用。
type ContextManager struct {
	Store     knowledge.HistoryStore                           // 会话历史与乐观锁摘要更新存储
	Inference retrieval.Inference                              // 用于执行低成本非思考摘要压缩的推理配置
	OnTrace   func(tsstore.LLMTrace, []tsstore.LLMObservation) // 可选的摘要压缩追踪落库回调
}

// PrepareSession 加载会话上下文；当滑出热窗口的旧轮次攒满批次或字数超限时自动触发增量滚动压缩。
// 压缩失败时仅记录警告并退回旧摘要与热窗口，绝不阻断用户当前轮对话。
func (m *ContextManager) PrepareSession(
	ctx context.Context,
	reqID string,
	chat knowledge.Chat,
	clientHistory []knowledge.ChatMessage,
	previous string,
) SessionContext {
	if len(chat.Turns) == 0 {
		return SessionContext{
			RecentHistory: clientHistory,
			PreviousTopic: previous,
		}
	}

	lastTopic := previous
	if topic := chat.Turns[len(chat.Turns)-1].Answer.Topic; topic != "" {
		lastTopic = topic
	}

	summary := strings.TrimSpace(chat.Summary)
	untilTurn := max(0, min(chat.SummaryUntilTurn, len(chat.Turns)))
	cutoff := max(0, len(chat.Turns)-recentVerbatimTurns)
	compressedNow := false

	// 1：判断是否达到惰性滚动压缩阈值（攒满批次轮次或字数超限），避免每轮重写前缀破坏模型缓存命中率。
	if cutoff > untilTurn {
		pendingTurns := chat.Turns[untilTurn:cutoff]
		pendingRunes := countTurnsRunes(pendingTurns)
		if len(pendingTurns) >= compactBatchTurns || pendingRunes >= compactTriggerRunes {
			if newSummary, ok := m.compactTurns(ctx, reqID, chat, summary, untilTurn, cutoff, pendingTurns, pendingRunes); ok {
				summary = newSummary
				untilTurn = cutoff
				compressedNow = true
			}
		}
	}

	// 2：组装热窗口内的最近原始问答；若摘要尚未覆盖到 cutoff，尽量在上下文允许范围内保留更近的轮次。
	windowStart := untilTurn
	if maxKeep := len(chat.Turns) - (recentVerbatimTurns + compactBatchTurns - 1); windowStart < maxKeep {
		windowStart = maxKeep
	}
	recent := make([]knowledge.ChatMessage, 0, (len(chat.Turns)-windowStart)*2)
	for _, turn := range chat.Turns[windowStart:] {
		if q := strings.TrimSpace(turn.Question); q != "" {
			recent = append(recent, knowledge.ChatMessage{Role: "user", Content: q})
		}
		if a := strings.TrimSpace(turn.Answer.Message); a != "" {
			recent = append(recent, knowledge.ChatMessage{Role: "assistant", Content: a})
		}
	}

	return SessionContext{
		Summary:          summary,
		RecentHistory:    recent,
		PreviousTopic:    lastTopic,
		TotalTurns:       len(chat.Turns),
		SummaryUntilTurn: untilTurn,
		CompressedNow:    compressedNow,
	}
}

// compactTurns 调用非思考轻量模型将旧摘要与新增滑出轮次合并为结构化股票会话纪要，并通过乐观锁落库。
func (m *ContextManager) compactTurns(
	ctx context.Context,
	reqID string,
	chat knowledge.Chat,
	oldSummary string,
	fromTurn, toTurn int,
	turns []knowledge.Turn,
	rawRunes int,
) (string, bool) {
	chatID := chat.ID
	if m.Inference.Provider == "" || (m.Inference.Provider == "deepseek" && m.Inference.APIKey == "") {
		return "", false
	}

	started := time.Now()
	compactCtx, cancel := context.WithTimeout(ctx, compactTimeout)
	defer cancel()

	// 1：构造股票场景专用压缩提示词，强制锚定标的代码、持仓成本、周期与核心判断。
	const summarySystem = `你是股票研习室的会话纪要压缩器。请将已有纪要和新增对话轮次合并为一份精炼、客观的中文会话纪要（控制在 250~450 字）。
必须优先保留以下股票与学习关键锚点，绝不编造未提及的数据：
1. 讨论过的具体标的（名称与 6 位代码）
2. 用户明确交代的持仓状态、成本价、仓位、操作周期（短线/波段/日内）或盯盘条件
3. 已达成共识的核心判断、关键强弱分水岭或学过的战法要点
4. 尚未展开或待后续跟踪的追问方向
直接输出简洁分点文本，不要寒暄，不要输出 JSON 或 Markdown 代码块。`

	var input strings.Builder
	if oldSummary != "" {
		fmt.Fprintf(&input, "【已有历史纪要（截至第 %d 轮）】\n%s\n\n", fromTurn, oldSummary)
	}
	fmt.Fprintf(&input, "【新增需压缩的对话（第 %d~%d 轮）】\n", fromTurn+1, toTurn)
	for i, turn := range turns {
		fmt.Fprintf(&input, "第%d轮-用户：%s\n", fromTurn+i+1, clipCompactText(turn.Question, compactTurnClipRunes))
		fmt.Fprintf(&input, "第%d轮-大师：%s\n", fromTurn+i+1, clipCompactText(turn.Answer.Message, compactTurnClipRunes))
	}

	var compactUsage retrieval.Usage
	inf := m.Inference
	inf.Observe = func(u retrieval.Usage) {
		compactUsage.CacheHit += u.CacheHit
		compactUsage.CacheMiss += u.CacheMiss
		compactUsage.Output += u.Output
	}
	userPrompt := input.String()
	newSummary, err := inf.StreamText(compactCtx, []knowledge.ChatMessage{
		{Role: "system", Content: summarySystem},
		{Role: "user", Content: userPrompt},
	}, maxSummaryTokens, false, retrieval.StreamCallbacks{})
	if m.OnTrace != nil {
		status := "ok"
		errMsg := ""
		if err != nil {
			status = "error"
			errMsg = err.Error()
		}
		model := inf.Model
		if model == "" && inf.Provider != "deepseek" {
			model = retrieval.DefaultLocalModel
		}
		traceID := newTraceID("cmp")
		elapsed := time.Since(started).Milliseconds()
		m.OnTrace(tsstore.LLMTrace{
			TraceID:         traceID,
			ReqID:           reqID,
			Scene:           "compact",
			MasterID:        chat.MasterID,
			ChatID:          chatID,
			ChatTitle:       fmt.Sprintf("%s（压缩第%d~%d轮）", strings.TrimSpace(chat.Title), fromTurn+1, toTurn),
			StockCode:       chat.StockCode,
			StockName:       chat.StockName,
			SourceScene:     "auto_compact",
			Provider:        inf.Provider,
			Model:           model,
			Thinking:        false,
			LLMStepCnt:      1,
			TotalMS:         elapsed,
			CacheHitTokens:  compactUsage.CacheHit,
			CacheMissTokens: compactUsage.CacheMiss,
			OutputTokens:    compactUsage.Output,
			TotalTokens:     compactUsage.CacheHit + compactUsage.CacheMiss + compactUsage.Output,
			Status:          status,
			ErrorMsg:        errMsg,
			InputPreview:    fmt.Sprintf("压缩第 %d~%d 轮（原始 %d 字）", fromTurn+1, toTurn, rawRunes),
			OutputPreview:   strings.TrimSpace(newSummary),
			CreatedNS:       started.UnixNano(),
		}, []tsstore.LLMObservation{
			{
				Seq:             1,
				Kind:            "llm",
				Name:            "会话滚动摘要压缩",
				Model:           model,
				Thinking:        false,
				StartedOffsetMS: 0,
				DurationMS:      elapsed,
				CacheHitTokens:  compactUsage.CacheHit,
				CacheMissTokens: compactUsage.CacheMiss,
				OutputTokens:    compactUsage.Output,
				FinishReason:    "stop",
				Status:          status,
				ErrorMsg:        errMsg,
				InputText:       "【System】\n" + summarySystem + "\n\n【User】\n" + userPrompt,
				OutputText:      strings.TrimSpace(newSummary),
			},
		})
	}
	if err != nil {
		slog.Warn("会话上下文压缩失败，沿用现有窗口", "req_id", reqID, "chat_id", chatID, "turns", fmt.Sprintf("%d-%d", fromTurn+1, toTurn), "error", err)
		return "", false
	}
	newSummary = clipCompactText(strings.TrimSpace(newSummary), maxSummaryRunes)
	if newSummary == "" {
		return "", false
	}

	// 2：使用乐观锁落库，防止同会话并发请求写入旧版摘要覆盖更新版本。
	if m.Store != nil && chatID != "" {
		updated, saveErr := m.Store.UpdateSessionSummary(ctx, chatID, fromTurn, toTurn, newSummary)
		if saveErr != nil {
			slog.Warn("会话摘要落库失败", "req_id", reqID, "chat_id", chatID, "error", saveErr)
			return "", false
		}
		if !updated {
			slog.Debug("会话摘要已被并发请求更新，跳过覆盖", "req_id", reqID, "chat_id", chatID, "expected_turn", fromTurn)
			return "", false
		}
	}

	slog.Info("会话上下文压缩完成",
		"req_id", reqID,
		"chat_id", chatID,
		"turns", fmt.Sprintf("%d-%d", fromTurn+1, toTurn),
		"before_chars", rawRunes,
		"after_chars", utf8.RuneCountInString(newSummary),
		"duration", fmt.Sprintf("%dms", time.Since(started).Milliseconds()),
	)
	return newSummary, true
}

func countTurnsRunes(turns []knowledge.Turn) int {
	total := 0
	for _, t := range turns {
		total += utf8.RuneCountInString(t.Question) + utf8.RuneCountInString(t.Answer.Message)
	}
	return total
}

func clipCompactText(text string, limit int) string {
	cleaned := strings.TrimSpace(text)
	runes := []rune(cleaned)
	if len(runes) <= limit {
		return cleaned
	}
	return string(runes[:limit]) + "…"
}
