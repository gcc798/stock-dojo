package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"stock-dojo/internal/knowledge"
	"stock-dojo/internal/market"
	"stock-dojo/internal/retrieval"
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
// 运行期完全只读，支持多大师、多用户高并发复用同一个全局单例。
type Runtime struct {
	Masters   *knowledge.MasterRegistry // 多大师只读注册表（每轮按 Request.MasterID 解析对应大师思想）
	Mind      knowledge.Mind            // 单大师兼容模式下的兜底思想总纲
	Skills    *SkillRegistry            // 领域技能注册表，负责意图匹配与磁盘按需加载
	Tools     *ToolRegistry             // 原子工具注册表，负责协议导出与执行
	Inference retrieval.Inference       // 底层大模型推理配置
	MaxSteps  int                       // 单轮最大工具循环步数上限（防死循环）
}

// NewRuntime 创建单大师兼容模式的 Agent 运行时。
func NewRuntime(mind knowledge.Mind, skills *SkillRegistry, tools *ToolRegistry, inference retrieval.Inference) *Runtime {
	return &Runtime{
		Mind:      mind,
		Skills:    skills,
		Tools:     tools,
		Inference: inference,
		MaxSteps:  DefaultMaxSteps,
	}
}

// NewMultiMasterRuntime 创建支持多大师按需切换与知识严格隔离的全局只读单例 Agent 运行时。
func NewMultiMasterRuntime(masters *knowledge.MasterRegistry, skills *SkillRegistry, tools *ToolRegistry, inference retrieval.Inference) *Runtime {
	return &Runtime{
		Masters:   masters,
		Mind:      masters.Default().Mind,
		Skills:    skills,
		Tools:     tools,
		Inference: inference,
		MaxSteps:  DefaultMaxSteps,
	}
}

func (rt *Runtime) resolveMaster(masterID string) knowledge.Master {
	if rt.Masters != nil {
		return rt.Masters.Resolve(masterID)
	}
	name := strings.TrimSpace(rt.Mind.Identity.Name)
	if name == "" {
		name = knowledge.DefaultMaster().Name
	}
	return knowledge.Master{
		ID:   knowledge.DefaultMasterID,
		Name: name,
		Mind: rt.Mind,
	}
}

// Run 执行完整的单轮 Agent 对话循环，通过 sink 推送状态、元数据、流式增量与终态答复。
// Runtime 本身完全只读，所有请求级状态与回调均隔离在本次调用栈中，支持高并发复用同一全局单例。
func (rt *Runtime) Run(ctx context.Context, req Request, sink EventSink) (knowledge.Answer, bool, error) {
	emit := func(ev Event) {
		if sink != nil {
			sink(ev)
		}
	}
	emit(Event{Kind: EventStatus, Label: "正在思考…"})

	// 1：解析本轮选定的大师配置，按需匹配当前轮技能，仅对命中技能加载磁盘 SKILL.md 正文。
	master := rt.resolveMaster(req.MasterID)
	req.MasterID = master.ID
	state := NewRunState(req)
	state.MasterID = master.ID
	state.MasterName = master.Name
	matchedSkills, allowedTools := rt.Skills.Match(req.Question, req.History)
	// 始终向模型开放本机只读持仓流水工具与看板大局观快照工具（若已注册），支持任意会话自由跨股复盘与对比。
	for _, alwaysTool := range []string{"get_my_portfolio", "get_radar_snapshot"} {
		if _, ok := rt.Tools.Get(alwaysTool); ok && !slices.Contains(allowedTools, alwaysTool) {
			allowedTools = append(allowedTools, alwaysTool)
		}
	}
	activeSkills := make([]Skill, 0, len(matchedSkills))
	activeIDs := map[string]bool{}
	skillNames := make([]string, 0, len(matchedSkills))
	for _, s := range matchedSkills {
		resolved, err := rt.Skills.Resolve(s)
		if err != nil {
			slog.Warn("按需加载技能正文失败，跳过该技能", "req_id", state.RequestID, "skill", s.ID, "error", err)
			continue
		}
		activeSkills = append(activeSkills, resolved)
		activeIDs[resolved.ID] = true
		skillNames = append(skillNames, resolved.Name)
	}
	var inactiveSkills []Skill
	for _, s := range rt.Skills.All() {
		if !activeIDs[s.ID] {
			inactiveSkills = append(inactiveSkills, s)
		}
	}
	slog.Info("技能路由",
		"req_id", state.RequestID,
		"master", master.Name,
		"skills", strings.Join(skillNames, "、"),
		"tools", strings.Join(allowedTools, ","),
	)

	// 2：拼装系统提示词（当前大师思想总纲 + 跨会话长期记忆 + 激活技能正文 + 未激活技能目录），并创建请求栈私有的推理配置副本。
	systemPrompt := buildAgentSystemPrompt(master.Mind, req.UserMemories, activeSkills, inactiveSkills)
	inference := rt.Inference
	inference.Observe = req.Observe

	var recorder *TraceRecorder
	if req.OnTrace != nil {
		recorder = NewTraceRecorder()
		recorder.RecordContext(skillIDs(activeSkills), allowedTools, systemPrompt, req.PortfolioContext, req.SessionSummary, req.HandoverNote)
	}

	// 3：本地 Ollama 模式走确定性工具计划，DeepSeek 模式走流式 Function Calling 循环。
	var (
		answer     knowledge.Answer
		isFallback bool
		runErr     error
	)
	if inference.Provider != "deepseek" {
		answer, isFallback, runErr = rt.runWithDeterministicPlan(ctx, req, state, recorder, systemPrompt, inference, emit)
	} else {
		answer, isFallback, runErr = rt.runToolLoop(ctx, req, state, recorder, systemPrompt, allowedTools, inference, emit)
	}
	if recorder != nil && req.OnTrace != nil {
		model := inference.Model
		if model == "" && inference.Provider != "deepseek" {
			model = retrieval.DefaultLocalModel
		}
		trace, obs := recorder.Build(req, master.ID, inference.Provider, model, inference.Thinking, answer.Message, isFallback, runErr)
		req.OnTrace(trace, obs)
	}
	return answer, isFallback, runErr
}

// runToolLoop 执行多步流式 Function Calling 循环；若尚未输出正文时上游失败，自动降级为离线兜底答复。
func (rt *Runtime) runToolLoop(
	ctx context.Context,
	req Request,
	state *RunState,
	recorder *TraceRecorder,
	systemPrompt string,
	baseAllowedTools []string,
	inference retrieval.Inference,
	emit EventSink,
) (knowledge.Answer, bool, error) {
	messages := buildInitialMessages(systemPrompt, req.SessionSummary, req.PortfolioContext, req.HandoverNote, req.History, req.Question)
	maxSteps := rt.MaxSteps
	if maxSteps <= 0 {
		maxSteps = DefaultMaxSteps
	}

	wroteDelta := false
	for step := range maxSteps {
		isLastStep := step == maxSteps-1
		var stepTools []retrieval.ToolSpec
		if !isLastStep {
			// 合并初始技能授权的工具与本轮 load_skill 动态解锁的工具。
			allowed := mergeToolNames(baseAllowedTools, state.UnlockedToolsSnapshot())
			stepTools = rt.Tools.Specs(allowed)
		}

		stepStart := time.Now()
		var stepTTFT int64 = -1
		res, err := inference.StreamToolStep(ctx, messages, stepTools, maxReplyTokens, true, retrieval.StreamCallbacks{
			OnThinking: func() {
				if !wroteDelta {
					emit(Event{Kind: EventStatus, Label: "正在思考…"})
				}
			},
			OnDelta: func(chunk string) {
				if stepTTFT < 0 {
					stepTTFT = time.Since(stepStart).Milliseconds()
					recorder.MarkFirstToken()
				}
				if !wroteDelta {
					wroteDelta = true
					rt.emitMeta(state, emit)
					emit(Event{Kind: EventStatus, Label: ""})
				}
				emit(Event{Kind: EventDelta, Delta: chunk})
			},
		})
		recorder.RecordLLMStep(step+1, inference.Model, inference.Thinking, stepStart, stepTTFT, messages, res, err)
		if err != nil {
			if ctx.Err() != nil {
				return knowledge.Answer{}, false, ctx.Err()
			}
			if wroteDelta {
				return knowledge.Answer{}, false, err
			}
			slog.Warn("模型调用失败，改走离线兜底", "req_id", state.RequestID, "provider", inference.Provider, "step", step+1, "error", err)
			return rt.fallbackAnswer(ctx, req, state, emit), true, nil
		}

		// 若本步无工具调用，说明模型已输出最终回答，直接收尾。
		if len(res.ToolCalls) == 0 {
			slog.Info("模型完成输出",
				"req_id", state.RequestID,
				"step", step+1,
				"duration", fmt.Sprintf("%dms", time.Since(stepStart).Milliseconds()),
				"chars", utf8.RuneCountInString(res.Content),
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
			"step", step+1,
			"duration", fmt.Sprintf("%dms", time.Since(stepStart).Milliseconds()),
			"tools", strings.Join(callNames, ","),
		)

		// 1：记录 assistant 工具调用意图（按 DeepSeek 规范保留 reasoning_content）。
		messages = append(messages, retrieval.AgentMessage{
			Role:             "assistant",
			Content:          res.Content,
			ReasoningContent: res.ReasoningContent,
			ToolCalls:        res.ToolCalls,
		})

		// 2：并发执行本步请求的全部原子工具，提升多源行情与知识库联动速度。
		results := rt.executeToolCallsParallel(ctx, res.ToolCalls, state, recorder)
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
func (rt *Runtime) executeToolCallsParallel(ctx context.Context, calls []retrieval.ToolCall, state *RunState, recorder *TraceRecorder) []string {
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
				slog.Warn("工具执行失败", "req_id", state.RequestID, "tool", call.Name, "duration", fmt.Sprintf("%dms", elapsed), "args", compactArgs(call.Arguments), "error", err)
				errText := fmt.Sprintf("工具 %s 执行失败：%v", call.Name, err)
				out[idx] = errText
				recorder.RecordToolCall(call.Name, started, call.Arguments, errText, err)
				return
			}
			slog.Info("工具执行完成", "req_id", state.RequestID, "tool", call.Name, "duration", fmt.Sprintf("%dms", elapsed), "args", compactArgs(call.Arguments), "result_chars", utf8.RuneCountInString(res.Content))
			out[idx] = res.Content
			recorder.RecordToolCall(call.Name, started, call.Arguments, res.Content, nil)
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
	recorder *TraceRecorder,
	systemPrompt string,
	inference retrieval.Inference,
	emit EventSink,
) (knowledge.Answer, bool, error) {
	var observations []string

	// 1：若存在明确 6 位股票代码且注册了行情工具，先走 fetch_stock_snapshot。
	if code := market.ExtractCode(req.Question); code != "" {
		if _, hasFetch := rt.Tools.Get("fetch_stock_snapshot"); hasFetch {
			args, _ := json.Marshal(map[string]string{"code": code})
			tStart := time.Now()
			res, err := rt.Tools.Execute(ctx, "fetch_stock_snapshot", args, state)
			recorder.RecordToolCall("fetch_stock_snapshot", tStart, string(args), res.Content, err)
			if err == nil && res.Content != "" {
				observations = append(observations, res.Content)
			}
		}
	}

	// 2：使用增强检索词调用 search_knowledge。
	searchQuery := inference.RewriteSearchQuery(ctx, req.Question, req.History)
	if searchQuery == "" {
		searchQuery = req.Question
	}
	if snap := state.LatestMarket(); snap != nil {
		searchQuery = market.BuildKnowledgeQuery(searchQuery, snap)
	}
	searchArgs, _ := json.Marshal(map[string]string{"query": searchQuery})
	kStart := time.Now()
	res, err := rt.Tools.Execute(ctx, "search_knowledge", searchArgs, state)
	recorder.RecordToolCall("search_knowledge", kStart, string(searchArgs), res.Content, err)
	if err == nil && res.Content != "" {
		observations = append(observations, res.Content)
	}

	rt.emitMeta(state, emit)

	chatMsgs := make([]knowledge.ChatMessage, 0, len(req.History)+3)
	chatMsgs = append(chatMsgs, knowledge.ChatMessage{Role: "system", Content: systemPrompt})
	if summary := strings.TrimSpace(req.SessionSummary); summary != "" {
		chatMsgs = append(chatMsgs, knowledge.ChatMessage{
			Role:    "system",
			Content: "【本会话更早轮次的历史纪要（已压缩保留关键锚点）】\n" + summary,
		})
	}
	if pf := strings.TrimSpace(req.PortfolioContext); pf != "" {
		chatMsgs = append(chatMsgs, knowledge.ChatMessage{
			Role:    "system",
			Content: pf,
		})
	}
	if note := strings.TrimSpace(req.HandoverNote); note != "" {
		chatMsgs = append(chatMsgs, knowledge.ChatMessage{
			Role:    "system",
			Content: "【用户从其他大师转问过来的纯客观盘面与背景（请完全按你自己的思想体系独立分析）】\n" + note,
		})
	}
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

	stepStart := time.Now()
	var stepTTFT int64 = -1
	wroteDelta := false
	text, err := inference.StreamText(ctx, chatMsgs, maxReplyTokens, false, retrieval.StreamCallbacks{
		OnDelta: func(chunk string) {
			if stepTTFT < 0 {
				stepTTFT = time.Since(stepStart).Milliseconds()
				recorder.MarkFirstToken()
			}
			if !wroteDelta {
				wroteDelta = true
				emit(Event{Kind: EventStatus, Label: ""})
			}
			emit(Event{Kind: EventDelta, Delta: chunk})
		},
	})
	if recorder != nil {
		traceMsgs := make([]retrieval.AgentMessage, 0, len(chatMsgs))
		for _, m := range chatMsgs {
			traceMsgs = append(traceMsgs, retrieval.AgentMessage{Role: m.Role, Content: m.Content})
		}
		model := inference.Model
		if model == "" {
			model = retrieval.DefaultLocalModel
		}
		recorder.RecordLLMStep(1, model, false, stepStart, stepTTFT, traceMsgs, retrieval.StepResult{Content: text, FinishReason: "stop"}, err)
	}
	if err != nil {
		if ctx.Err() != nil {
			return knowledge.Answer{}, false, ctx.Err()
		}
		if wroteDelta {
			return knowledge.Answer{}, false, err
		}
		slog.Warn("本地模型失败，改走离线兜底", "req_id", state.RequestID, "provider", inference.Provider, "error", err)
		return rt.fallbackAnswer(ctx, req, state, emit), true, nil
	}
	answer := rt.assembleAnswer(text, state)
	emit(Event{Kind: EventDone, Answer: &answer, Fallback: false})
	return answer, false, nil
}

func skillIDs(skills []Skill) []string {
	out := make([]string, 0, len(skills))
	for _, sk := range skills {
		if strings.TrimSpace(sk.ID) != "" {
			out = append(out, sk.ID)
		}
	}
	return out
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
			slog.Warn("离线兜底知识检索失败", "req_id", state.RequestID, "error", err)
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
	title := state.MasterName
	if strings.TrimSpace(title) == "" {
		title = knowledge.DefaultMaster().Name
	}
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

func mergeToolNames(base, extra []string) []string {
	if len(extra) == 0 {
		return base
	}
	merged := slices.Clone(base)
	for _, name := range extra {
		if name != "" && !slices.Contains(merged, name) {
			merged = append(merged, name)
		}
	}
	return merged
}

func buildInitialMessages(systemPrompt, sessionSummary, portfolioContext, handoverNote string, history []knowledge.ChatMessage, question string) []retrieval.AgentMessage {
	msgs := make([]retrieval.AgentMessage, 0, len(history)+5)
	msgs = append(msgs, retrieval.AgentMessage{Role: "system", Content: systemPrompt})
	// 将稳定滚动的会话历史纪要紧跟系统提示词放置，最大化命中 DeepSeek 前缀缓存。
	if summary := strings.TrimSpace(sessionSummary); summary != "" {
		msgs = append(msgs, retrieval.AgentMessage{
			Role:    "system",
			Content: "【本会话更早轮次的历史纪要（已压缩保留关键锚点）】\n" + summary,
		})
	}
	// 每轮注入本机最新账户、持仓 T+1 仓位与自选观察实时快照，避免大师反问或使用过期数据。
	if pf := strings.TrimSpace(portfolioContext); pf != "" {
		msgs = append(msgs, retrieval.AgentMessage{
			Role:    "system",
			Content: pf,
		})
	}
	// 跨大师转问或看板带入时仅注入纯客观背景，绝不引入前一位大师的主观观点。
	if note := strings.TrimSpace(handoverNote); note != "" {
		msgs = append(msgs, retrieval.AgentMessage{
			Role:    "system",
			Content: "【用户希望你独立点评的客观盘面与背景（请完全按你自己的交易思想体系作答）】\n" + note,
		})
	}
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

// buildAgentSystemPrompt 将作者思想总纲、跨会话用户画像、已按需加载的正文技能和未激活技能轻量目录合成为系统提示词。
func buildAgentSystemPrompt(mind knowledge.Mind, memories []knowledge.MemoryItem, activeSkills, inactiveSkills []Skill) string {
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

	if len(memories) > 0 {
		b.WriteString("\n## 这位老铁的长期画像与偏好（跨会话记忆，请自然贴合回复）\n")
		for _, mem := range memories {
			fmt.Fprintf(&b, "- [%s] %s\n", memoryCategoryLabel(mem.Category), mem.Content)
		}
	}

	if len(activeSkills) > 0 {
		b.WriteString("\n## 当前激活的领域技能与工具规范\n")
		for _, s := range activeSkills {
			fmt.Fprintf(&b, "### %s\n%s\n\n", s.Name, s.Instructions)
		}
	}

	if len(inactiveSkills) > 0 {
		b.WriteString("## 其他可按需加载的技能目录（需要时可调用 load_skill 加载正文与配套工具）\n")
		for _, s := range inactiveSkills {
			fmt.Fprintf(&b, "- `%s`（%s）：%s\n", s.ID, s.Name, s.Description)
		}
		b.WriteString("\n")
	}

	if len(mind.Guardrails) > 0 {
		b.WriteString("## 必须守住的底线\n")
		for _, rule := range mind.Guardrails {
			fmt.Fprintf(&b, "- %s\n", rule)
		}
	}

	b.WriteString("\n## 实盘账户与跨股对话准则\n")
	b.WriteString("- 若上下文已提供「用户真实实盘账户与持仓/自选实时快照」，代表你已准确掌握老铁当前的账户总资金、持仓股、T+1 可用/锁仓手数、持仓均价/含费摊薄成本及自选列表，请直接基于这些真实数据作答，严禁反问老铁是否持仓、成本多少或能不能卖。\n")
	b.WriteString("- 即使本会话由实战看板某只股票发起，也绝不局限于单只股票：老铁随时可以在同一会话中追问其他持仓、自选观察、今日已清仓标的或跨股对比仓位，请结合完整账户组合视角给出建议。\n")
	b.WriteString("- 当老铁要求复盘具体某笔买卖时机、核对逐笔成交细节时，调用 `get_my_portfolio` 获取精确到秒的交易流水；当需要全市场情绪周期、连板天梯与领涨主线板块时，调用 `get_radar_snapshot`；当需要某只股票当下最新盘面与分时时，调用 `fetch_stock_snapshot`。若最新工具结果与更早轮次盘面存在时间差，一律以最新数据为准。\n")

	b.WriteString("\n## 输出格式\n")
	b.WriteString("- 直接用自然流畅的第一人称中文回答，可适当使用小标题、加粗和简洁列表；不要输出 JSON，不要在正文中写片段编号或机械提及工具名称。\n")
	b.WriteString("- 参考依据与盘面快照会由页面折叠展示在标题旁供老铁核对，你的正文应当逻辑自足、清晰透彻。\n")
	return b.String()
}

func memoryCategoryLabel(category string) string {
	switch category {
	case "style":
		return "交易风格"
	case "watchlist":
		return "关注标的"
	case "discipline":
		return "风控纪律"
	default:
		return "个人画像"
	}
}
