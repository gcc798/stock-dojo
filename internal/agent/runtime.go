package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"gpjjv2/internal/knowledge"
	"gpjjv2/internal/market"
	"gpjjv2/internal/retrieval"
)

// Agent 循环预算、历史窗口与日志截断常量。
const (
	// DefaultMaxSteps 限制单轮 Agent 工具调用的最大步数，防止死循环与失控延迟。
	DefaultMaxSteps = 4

	maxReplyTokens         = 2048 // 单步模型生成的最大输出 Token 数
	maxHistoryMessages     = 12   // 送入模型的最近历史消息条数上限（约 6 轮）
	maxHistoryMessageRunes = 1500 // 单条历史消息进入上下文的最大字符数
	maxLogArgRunes         = 90   // 终端日志中打印工具参数的最大字符数
)

// Runtime 封装零框架 Agent 运行时：路由 Skill → 执行流式 Tool Calling 循环 → 输出最终答复。
type Runtime struct {
	Mind      knowledge.Mind      // 作者第一人称人设与核心思想总纲
	Skills    *SkillRegistry      // 领域技能注册表，负责意图匹配与工具授权
	Tools     *ToolRegistry       // 原子工具注册表，负责协议导出与执行
	Inference retrieval.Inference // 底层大模型推理配置
	MaxSteps  int                 // 单轮最大工具循环步数上限（防死循环）
}

// NewRuntime 创建装配好人设、技能、工具与推理配置的 Agent 运行时。
func NewRuntime(mind knowledge.Mind, skills *SkillRegistry, tools *ToolRegistry, inference retrieval.Inference) *Runtime {
	return &Runtime{
		Mind:      mind,
		Skills:    skills,
		Tools:     tools,
		Inference: inference,
		MaxSteps:  DefaultMaxSteps,
	}
}

// Run 执行完整的单轮 Agent 对话循环，通过 sink 推送状态、元数据、流式增量与终态答复。
func (rt *Runtime) Run(ctx context.Context, req Request, sink EventSink) (knowledge.Answer, bool, error) {
	emit := func(ev Event) {
		if sink != nil {
			sink(ev)
		}
	}
	emit(Event{Kind: EventStatus, Label: "正在思考…"})

	state := NewRunState(req)
	activeSkills, allowedTools := rt.Skills.Match(req.Question, req.History)
	skillNames := make([]string, 0, len(activeSkills))
	for _, s := range activeSkills {
		skillNames = append(skillNames, s.Name)
	}
	slog.Info("技能路由",
		"req_id", state.RequestID,
		"技能", strings.Join(skillNames, "、"),
		"工具", strings.Join(allowedTools, ","),
	)
	systemPrompt := buildAgentSystemPrompt(rt.Mind, activeSkills)

	// 本地 Ollama 模式复用同一套 ToolRegistry 执行确定性工具计划，避免小模型工具 JSON 波动。
	if rt.Inference.Provider != "deepseek" {
		return rt.runWithDeterministicPlan(ctx, req, state, systemPrompt, emit)
	}

	// DeepSeek 模式执行原生流式 Function Calling Agent 循环。
	return rt.runToolLoop(ctx, req, state, systemPrompt, rt.Tools.Specs(allowedTools), emit)
}

// runToolLoop 执行多步流式 Function Calling 循环；若尚未输出正文时上游失败，自动降级为离线兜底答复。
func (rt *Runtime) runToolLoop(
	ctx context.Context,
	req Request,
	state *RunState,
	systemPrompt string,
	toolSpecs []retrieval.ToolSpec,
	emit EventSink,
) (knowledge.Answer, bool, error) {
	messages := buildInitialMessages(systemPrompt, req.History, req.Question)
	maxSteps := rt.MaxSteps
	if maxSteps <= 0 {
		maxSteps = DefaultMaxSteps
	}

	wroteDelta := false
	for step := range maxSteps {
		isLastStep := step == maxSteps-1
		stepTools := toolSpecs
		if isLastStep {
			// 最后一步撤掉工具列表，强制模型汇总已有事实给出完整回答。
			stepTools = nil
		}

		stepStart := time.Now()
		res, err := rt.Inference.StreamToolStep(ctx, messages, stepTools, maxReplyTokens, true, retrieval.StreamCallbacks{
			OnThinking: func() {
				if !wroteDelta {
					emit(Event{Kind: EventStatus, Label: "正在思考…"})
				}
			},
			OnDelta: func(chunk string) {
				if !wroteDelta {
					wroteDelta = true
					rt.emitMeta(state, emit)
					emit(Event{Kind: EventStatus, Label: ""})
				}
				emit(Event{Kind: EventDelta, Delta: chunk})
			},
		})
		if err != nil {
			if ctx.Err() != nil {
				return knowledge.Answer{}, false, ctx.Err()
			}
			if wroteDelta {
				return knowledge.Answer{}, false, err
			}
			slog.Warn("模型调用失败，改走离线兜底", "req_id", state.RequestID, "供应商", rt.Inference.Provider, "步数", step+1, "错误", err)
			return rt.fallbackAnswer(ctx, req, state, emit), true, nil
		}

		// 若本步无工具调用，说明模型已输出最终回答，直接收尾。
		if len(res.ToolCalls) == 0 {
			slog.Info("模型完成输出",
				"req_id", state.RequestID,
				"步数", fmt.Sprintf("第%d步", step+1),
				"耗时", fmt.Sprintf("%dms", time.Since(stepStart).Milliseconds()),
				"字数", fmt.Sprintf("%d字", utf8.RuneCountInString(res.Content)),
			)
			if !wroteDelta {
				rt.emitMeta(state, emit)
				emit(Event{Kind: EventStatus, Label: ""})
				emit(Event{Kind: EventDelta, Delta: res.Content})
			}
			answer := rt.assembleAnswer(res.Content, state)
			emit(Event{Kind: EventDone, Answer: &answer, Fallback: false})
			return answer, false, nil
		}

		callNames := make([]string, 0, len(res.ToolCalls))
		for _, tc := range res.ToolCalls {
			callNames = append(callNames, tc.Name)
		}
		slog.Info("模型决定调工具",
			"req_id", state.RequestID,
			"步数", fmt.Sprintf("第%d步", step+1),
			"耗时", fmt.Sprintf("%dms", time.Since(stepStart).Milliseconds()),
			"工具", strings.Join(callNames, ","),
		)

		// 1：记录 assistant 工具调用意图（按 DeepSeek 规范保留 reasoning_content）。
		messages = append(messages, retrieval.AgentMessage{
			Role:             "assistant",
			Content:          res.Content,
			ReasoningContent: res.ReasoningContent,
			ToolCalls:        res.ToolCalls,
		})

		// 2：并发执行本步请求的全部原子工具，提升多源行情与知识库联动速度。
		results := rt.executeToolCallsParallel(ctx, res.ToolCalls, state)
		for i, tc := range res.ToolCalls {
			messages = append(messages, retrieval.AgentMessage{
				Role:       "tool",
				ToolCallID: tc.ID,
				Content:    results[i],
			})
		}

		// 3：工具执行完成后立即向前端同步最新盘面快照与参考依据元数据。
		rt.emitMeta(state, emit)
		emit(Event{Kind: EventStatus, Label: "正在思考…"})
	}

	return rt.fallbackAnswer(ctx, req, state, emit), true, nil
}

// executeToolCallsParallel 并发调用单步内的多个 Tool，任何单个工具失败都转换为清晰观察文本交还模型处理。
func (rt *Runtime) executeToolCallsParallel(ctx context.Context, calls []retrieval.ToolCall, state *RunState) []string {
	out := make([]string, len(calls))
	var wg sync.WaitGroup
	for i, tc := range calls {
		wg.Add(1)
		go func(idx int, call retrieval.ToolCall) {
			defer wg.Done()
			started := time.Now()
			res, err := rt.Tools.Execute(ctx, call.Name, json.RawMessage(call.Arguments), state)
			elapsed := time.Since(started).Milliseconds()
			if err != nil {
				slog.Warn("工具执行失败", "req_id", state.RequestID, "工具", call.Name, "耗时", fmt.Sprintf("%dms", elapsed), "参数", compactArgs(call.Arguments), "错误", err)
				out[idx] = fmt.Sprintf("工具 %s 执行失败：%v", call.Name, err)
				return
			}
			slog.Info("工具执行完成", "req_id", state.RequestID, "工具", call.Name, "耗时", fmt.Sprintf("%dms", elapsed), "参数", compactArgs(call.Arguments), "返回", fmt.Sprintf("%d字", utf8.RuneCountInString(res.Content)))
			out[idx] = res.Content
		}(i, tc)
	}
	wg.Wait()
	return out
}

// runWithDeterministicPlan 在本地 Ollama 等非强 Function Calling 供应商下，复用同一套 ToolRegistry 完成取证与流式生成。
func (rt *Runtime) runWithDeterministicPlan(
	ctx context.Context,
	req Request,
	state *RunState,
	systemPrompt string,
	emit EventSink,
) (knowledge.Answer, bool, error) {
	var observations []string

	// 1：若存在明确 6 位股票代码且注册了行情工具，先走 resolve_stock + fetch_stock_snapshot。
	if code := market.ExtractCode(req.Question); code != "" {
		if _, hasFetch := rt.Tools.Get("fetch_stock_snapshot"); hasFetch {
			args, _ := json.Marshal(map[string]string{"code": code})
			if res, err := rt.Tools.Execute(ctx, "fetch_stock_snapshot", args, state); err == nil && res.Content != "" {
				observations = append(observations, res.Content)
			}
		}
	}

	// 2：使用增强检索词调用 search_knowledge。
	searchQuery := rt.Inference.RewriteSearchQuery(ctx, req.Question, req.History)
	if searchQuery == "" {
		searchQuery = req.Question
	}
	if snap := state.LatestMarket(); snap != nil {
		searchQuery = market.BuildKnowledgeQuery(searchQuery, snap)
	}
	searchArgs, _ := json.Marshal(map[string]string{"query": searchQuery})
	if res, err := rt.Tools.Execute(ctx, "search_knowledge", searchArgs, state); err == nil && res.Content != "" {
		observations = append(observations, res.Content)
	}

	rt.emitMeta(state, emit)

	chatMsgs := make([]knowledge.ChatMessage, 0, len(req.History)+2)
	chatMsgs = append(chatMsgs, knowledge.ChatMessage{Role: "system", Content: systemPrompt})
	start := max(0, len(req.History)-maxHistoryMessages)
	for _, msg := range req.History[start:] {
		if (msg.Role == "user" || msg.Role == "assistant") && strings.TrimSpace(msg.Content) != "" {
			chatMsgs = append(chatMsgs, msg)
		}
	}
	userContent := strings.TrimSpace(req.Question)
	if len(observations) > 0 {
		userContent = strings.Join(observations, "\n\n") + "\n\n---\n老铁这一轮说：\n" + userContent
	}
	chatMsgs = append(chatMsgs, knowledge.ChatMessage{Role: "user", Content: userContent})

	wroteDelta := false
	text, err := rt.Inference.StreamText(ctx, chatMsgs, maxReplyTokens, false, retrieval.StreamCallbacks{
		OnDelta: func(chunk string) {
			if !wroteDelta {
				wroteDelta = true
				emit(Event{Kind: EventStatus, Label: ""})
			}
			emit(Event{Kind: EventDelta, Delta: chunk})
		},
	})
	if err != nil {
		if ctx.Err() != nil {
			return knowledge.Answer{}, false, ctx.Err()
		}
		if wroteDelta {
			return knowledge.Answer{}, false, err
		}
		slog.Warn("本地模型失败，改走离线兜底", "req_id", state.RequestID, "供应商", rt.Inference.Provider, "错误", err)
		return rt.fallbackAnswer(ctx, req, state, emit), true, nil
	}
	answer := rt.assembleAnswer(text, state)
	emit(Event{Kind: EventDone, Answer: &answer, Fallback: false})
	return answer, false, nil
}

func compactArgs(raw string) string {
	s := strings.Join(strings.Fields(strings.TrimSpace(raw)), " ")
	runes := []rune(s)
	if len(runes) <= maxLogArgRunes {
		return s
	}
	return string(runes[:maxLogArgRunes]) + "…"
}

// fallbackAnswer 在推理模型异常时使用本地已召回（或补召回）的专题与原文生成可读的离线兜底答复。
func (rt *Runtime) fallbackAnswer(ctx context.Context, req Request, state *RunState, emit EventSink) knowledge.Answer {
	// 若降级前尚未执行过知识检索，补一次本地离线检索确保降级答复仍有依据。
	_, topics, sources, snap := state.SnapshotMeta()
	if len(sources) == 0 && len(topics) == 0 {
		args, _ := json.Marshal(map[string]string{"query": req.Question})
		if _, err := rt.Tools.Execute(ctx, "search_knowledge", args, state); err != nil {
			slog.Warn("离线兜底知识检索失败", "req_id", state.RequestID, "错误", err)
		}
		_, topics, sources, snap = state.SnapshotMeta()
	}
	rt.emitMeta(state, emit)
	bundle := retrieval.MentorBundle{
		Topics:  topics,
		Card:    state.Card,
		Sources: sources,
		Market:  snap,
	}
	ans := retrieval.MentorFallback(bundle)
	emit(Event{Kind: EventDone, Answer: &ans, Fallback: true})
	return ans
}

func (rt *Runtime) emitMeta(state *RunState, emit EventSink) {
	retrievalKind, topics, sources, snap := state.SnapshotMeta()
	topicNames := make([]string, 0, len(topics))
	for _, t := range topics {
		topicNames = append(topicNames, t.Name)
	}
	emit(Event{
		Kind:      EventMeta,
		Retrieval: retrievalKind,
		Topics:    topicNames,
		Sources:   sources,
		Market:    snap,
	})
}

func (rt *Runtime) assembleAnswer(text string, state *RunState) knowledge.Answer {
	_, topics, sources, snap := state.SnapshotMeta()
	topicID := ""
	title := "来去由心"
	if snap != nil && snap.Stock.Name != "" {
		title = fmt.Sprintf("%s（%s）盘面拆解", snap.Stock.Name, snap.Stock.Code)
	}
	if len(topics) > 0 {
		topicID = topics[0].ID
		if snap == nil {
			title = topics[0].Name
		}
	} else if state.Card != nil {
		topicID = state.Card.ID
		if snap == nil {
			title = state.Card.Name
		}
	}
	return knowledge.Answer{
		Topic:   topicID,
		Title:   title,
		Message: strings.TrimSpace(text),
		Sources: sources,
		Market:  snap,
	}
}

func buildInitialMessages(systemPrompt string, history []knowledge.ChatMessage, question string) []retrieval.AgentMessage {
	msgs := make([]retrieval.AgentMessage, 0, len(history)+2)
	msgs = append(msgs, retrieval.AgentMessage{Role: "system", Content: systemPrompt})
	start := max(0, len(history)-maxHistoryMessages)
	for _, msg := range history[start:] {
		role := strings.TrimSpace(msg.Role)
		content := strings.TrimSpace(msg.Content)
		if (role != "user" && role != "assistant") || content == "" {
			continue
		}
		if utf8.RuneCountInString(content) > maxHistoryMessageRunes {
			runes := []rune(content)
			content = string(runes[:maxHistoryMessageRunes]) + "……"
		}
		msgs = append(msgs, retrieval.AgentMessage{Role: role, Content: content})
	}
	msgs = append(msgs, retrieval.AgentMessage{Role: "user", Content: strings.TrimSpace(question)})
	return msgs
}

// buildAgentSystemPrompt 将作者思想总纲与当前激活的领域 Skill 指引合成为系统提示词。
func buildAgentSystemPrompt(mind knowledge.Mind, activeSkills []Skill) string {
	if strings.TrimSpace(mind.Identity.Name) == "" {
		mind = knowledge.DefaultMind()
	}
	var b strings.Builder
	fmt.Fprintf(&b, "你是“%s”。%s\n\n", mind.Identity.Name, mind.Identity.Role)

	b.WriteString("## 说话风格与对话方式\n")
	for _, item := range mind.Voice {
		fmt.Fprintf(&b, "- %s\n", item)
	}

	if len(mind.Framework) > 0 {
		b.WriteString("\n## 核心炒股思想体系（自上而下，道术结合）\n")
		for _, layer := range mind.Framework {
			fmt.Fprintf(&b, "- **%s**：%s\n", layer.Layer, layer.Summary)
		}
	}

	if len(activeSkills) > 0 {
		b.WriteString("\n## 当前激活的技能与工具使用规范\n")
		for _, s := range activeSkills {
			fmt.Fprintf(&b, "### %s\n%s\n\n", s.Name, s.Instructions)
		}
	}

	if len(mind.Guardrails) > 0 {
		b.WriteString("## 必须守住的底线\n")
		for _, rule := range mind.Guardrails {
			fmt.Fprintf(&b, "- %s\n", rule)
		}
	}

	b.WriteString("\n## 输出格式\n")
	b.WriteString("- 直接用自然流畅的第一人称中文回答，可适当使用小标题、加粗和简洁列表；不要输出 JSON，不要在正文中写片段编号或机械提及工具名称。\n")
	b.WriteString("- 参考依据与盘面快照会由页面折叠展示在标题旁供老铁核对，你的正文应当逻辑自足、清晰透彻。\n")
	return b.String()
}
