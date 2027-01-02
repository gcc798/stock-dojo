package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"stock-dojo/internal/knowledge"
	"stock-dojo/internal/market"
	"stock-dojo/internal/retrieval"
)

// Agent 循环预算、历史窗口与日志截断常量。
const (
	// DefaultMaxSteps 限制纯知识库/战法问答单轮 Agent 工具调用的最大步数护栏。
	DefaultMaxSteps = 10
	// MarketMaxSteps 限制激活外部行情或实时个股分析等多源取证场景的最大步数护栏。
	MarketMaxSteps = 20

	// maxConsecutiveNoProgressSteps 连续多步全部无进展（失败、去重或空结果）时提前触发终态收口。
	maxConsecutiveNoProgressSteps = 2
	// dsmlShortPrefixRunes 判定 DSML 泄漏前仅为过渡短语（需补发完整收口答复）的字符数上限。
	dsmlShortPrefixRunes = 120

	maxReplyTokens         = 2048 // 单步模型生成的最大输出 Token 数
	maxHistoryMessages     = 12   // 送入模型的最近历史消息条数上限（约 6 轮）
	maxHistoryMessageRunes = 1500 // 单条历史消息进入上下文的最大字符数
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
	for _, alwaysTool := range []string{"get_my_portfolio", "get_radar_snapshot", "get_three_day_pool"} {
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

	// 2：拼装系统提示词（权威时间与交易日历 + 当前大师思想总纲 + 跨会话长期记忆 + 激活技能正文 + 未激活技能目录），并创建请求栈私有的推理配置副本。
	clock := market.ResolveMarketClock(market.ShanghaiNow(), nil)
	if req.MarketClock != nil {
		clock = *req.MarketClock
	}
	systemPrompt := buildAgentSystemPrompt(master.Mind, clock, req.UserMemories, activeSkills, inactiveSkills)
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
		answer, isFallback, runErr = rt.runToolLoop(ctx, req, state, recorder, systemPrompt, activeSkills, allowedTools, inference, emit)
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

// resolveMaxSteps 根据当前激活技能与动态解锁工具确定本轮最大步数护栏。
// 若调用方显式设置了非默认值的 rt.MaxSteps，则优先尊重该自定义上限。
func (rt *Runtime) resolveMaxSteps(activeSkills []Skill, unlockedTools []string) int {
	if rt.MaxSteps > 0 && rt.MaxSteps != DefaultMaxSteps {
		return rt.MaxSteps
	}
	for _, s := range activeSkills {
		if s.RequiresMarket || s.ID == "market-evidence" || s.ID == "stock-analysis" {
			return MarketMaxSteps
		}
	}
	for _, name := range unlockedTools {
		switch name {
		case "get_external_market", "fetch_stock_snapshot", "get_stock_quote", "resolve_stock":
			return MarketMaxSteps
		}
	}
	return DefaultMaxSteps
}

// runToolLoop 执行多步流式 Function Calling 循环；若尚未输出正文时上游失败，自动降级为离线兜底答复。
// 通过“按场景动态步数 + 中尾段软提醒 + 连续无进展熔断 + 终态 tool_choice=none 收口 + DSML 泄漏兜底”保证完整输出。
func (rt *Runtime) runToolLoop(
	ctx context.Context,
	req Request,
	state *RunState,
	recorder *TraceRecorder,
	systemPrompt string,
	activeSkills []Skill,
	baseAllowedTools []string,
	inference retrieval.Inference,
	emit EventSink,
) (knowledge.Answer, bool, error) {
	messages := buildInitialMessages(systemPrompt, req.SessionSummary, req.PortfolioContext, req.HandoverNote, req.History, req.Question)

	var (
		wroteDelta        bool
		streamedPrefix    strings.Builder
		noProgressSteps   int
		forceFinalize     bool
		finalizeReason    string
		dsmlRecoverUsed   bool
		softHintInjected  bool
		finalBudgetHinted bool
	)

	for step := 0; ; step++ {
		maxSteps := rt.resolveMaxSteps(activeSkills, state.UnlockedToolsSnapshot())
		if step >= maxSteps {
			break
		}
		isFinalStep := step == maxSteps-1 || forceFinalize

		// 冻结本步已公开的工具；终态收口时仍保留 tools 定义并设 tool_choice="none"，避免服务端退出工具解析态导致 DSML 泄漏。
		allowed := mergeToolNames(baseAllowedTools, state.UnlockedToolsSnapshot())
		var stepTools []retrieval.ToolSpec
		if len(allowed) > 0 {
			stepTools = rt.Tools.Specs(allowed)
		}
		stepAllowed := make([]string, 0, len(stepTools))
		toolChoice := "auto"
		stepMessages := messages
		if isFinalStep {
			toolChoice = "none"
			reason := finalizeReason
			if reason == "" {
				reason = "本轮工具取证步数已达上限"
			}
			stepMessages = appendToolNotice(messages, fmt.Sprintf("【系统收口提示：%s，本步已禁止继续调用任何工具。请直接基于前文已获取的客观证据给出完整、结构化的最终答复，不要再尝试调用工具或输出任何工具调用标记。】", reason))
		} else {
			for _, spec := range stepTools {
				stepAllowed = append(stepAllowed, spec.Name)
			}
		}

		stepStart := time.Now()
		var stepTTFT int64 = -1
		needSeparator := wroteDelta && streamedPrefix.Len() > 0
		res, err := inference.StreamToolStepWithChoice(ctx, stepMessages, stepTools, toolChoice, maxReplyTokens, true, retrieval.StreamCallbacks{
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
				} else if needSeparator {
					needSeparator = false
					streamedPrefix.WriteString("\n\n")
					emit(Event{Kind: EventDelta, Delta: "\n\n"})
				}
				streamedPrefix.WriteString(chunk)
				emit(Event{Kind: EventDelta, Delta: chunk})
			},
		})
		recorder.RecordLLMStep(step+1, inference.Model, inference.Thinking, stepStart, stepTTFT, stepMessages, res, err)
		if err != nil {
			if ctx.Err() != nil {
				return knowledge.Answer{}, false, ctx.Err()
			}
			if wroteDelta {
				return knowledge.Answer{}, false, err
			}
			slog.Warn("模型调用失败，改走离线兜底", "req_id", state.RequestID, "provider", inference.Provider, "step", step+1, "error", err)
			return rt.fallbackAnswer(ctx, req, state, recorder, emit), true, nil
		}

		// 若本步无工具调用，检查是否发生了 DSML 原始标记泄漏。
		if len(res.ToolCalls) == 0 {
			cleanContent := retrieval.StripDSMLMarkup(res.Content)
			if res.LeakedToolMarkup && !dsmlRecoverUsed && utf8.RuneCountInString(cleanContent) <= dsmlShortPrefixRunes {
				dsmlRecoverUsed = true
				slog.Warn("检测到模型输出原始 DSML 工具标记，触发终态无工具收口补发",
					"req_id", state.RequestID,
					"step", step+1,
					"prefix_chars", utf8.RuneCountInString(cleanContent),
				)
				emit(Event{Kind: EventStatus, Label: "正在整理完整结论…"})
				forceFinalize = true
				finalizeReason = "上一步输出了无效的原始工具调用标记，工具调用已关闭"
				// 若当前已在最后一步，允许追加一次额外的无工具收口步。
				if step == maxSteps-1 {
					maxSteps++
					// 直接在本轮循环外执行一次无工具收口，避免死循环。
					finalMessages := appendToolNotice(messages, "【系统收口提示：本步已禁止调用任何工具，请勿输出任何 DSML 或工具调用标记。请直接基于前文已获取的客观证据给出完整、结构化的最终答复。】")
					recoverStart := time.Now()
					var recoverTTFT int64 = -1
					recoverSep := wroteDelta && streamedPrefix.Len() > 0
					recoverRes, recoverErr := inference.StreamToolStepWithChoice(ctx, finalMessages, stepTools, "none", maxReplyTokens, true, retrieval.StreamCallbacks{
						OnDelta: func(chunk string) {
							if recoverTTFT < 0 {
								recoverTTFT = time.Since(recoverStart).Milliseconds()
								recorder.MarkFirstToken()
							}
							if !wroteDelta {
								wroteDelta = true
								rt.emitMeta(state, emit)
								emit(Event{Kind: EventStatus, Label: ""})
							} else if recoverSep {
								recoverSep = false
								streamedPrefix.WriteString("\n\n")
								emit(Event{Kind: EventDelta, Delta: "\n\n"})
							}
							streamedPrefix.WriteString(chunk)
							emit(Event{Kind: EventDelta, Delta: chunk})
						},
					})
					recorder.RecordLLMStep(step+2, inference.Model, inference.Thinking, recoverStart, recoverTTFT, finalMessages, recoverRes, recoverErr)
					if recoverErr == nil {
						finalText := strings.TrimSpace(streamedPrefix.String())
						if finalText == "" {
							finalText = retrieval.StripDSMLMarkup(recoverRes.Content)
						}
						if !wroteDelta && finalText != "" {
							rt.emitMeta(state, emit)
							emit(Event{Kind: EventStatus, Label: ""})
							emit(Event{Kind: EventDelta, Delta: finalText})
						}
						if finalText != "" {
							answer := rt.assembleAnswer(finalText, state)
							emit(Event{Kind: EventDone, Answer: &answer, Fallback: false})
							return answer, false, nil
						}
					}
					if !wroteDelta {
						return rt.fallbackAnswer(ctx, req, state, recorder, emit), true, nil
					}
				} else {
					continue
				}
			}

			finalText := strings.TrimSpace(streamedPrefix.String())
			if finalText == "" {
				finalText = cleanContent
			}
			slog.Info("模型完成输出",
				"req_id", state.RequestID,
				"step", step+1,
				"duration", fmt.Sprintf("%dms", time.Since(stepStart).Milliseconds()),
				"chars", utf8.RuneCountInString(finalText),
				"leaked_dsml", res.LeakedToolMarkup,
			)
			if !wroteDelta {
				rt.emitMeta(state, emit)
				emit(Event{Kind: EventStatus, Label: ""})
				emit(Event{Kind: EventDelta, Delta: finalText})
			}
			answer := rt.assembleAnswer(finalText, state)
			emit(Event{Kind: EventDone, Answer: &answer, Fallback: false})
			return answer, false, nil
		}

		// 若本步已处于终态收口但模型仍执意返回 tool_calls，不再执行工具，直接进入兜底或收尾。
		if isFinalStep {
			slog.Warn("终态收口步仍收到工具调用，停止循环", "req_id", state.RequestID, "step", step+1)
			break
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

		// 2：按本步白名单执行，回执顺序保持与模型调用一致，并统计是否连续无进展。
		results, allNoProgress := rt.executeModelTools(ctx, res.ToolCalls, stepAllowed, state, recorder)
		if allNoProgress {
			noProgressSteps++
		} else {
			noProgressSteps = 0
		}

		// 根据剩余预算决定是否附加轻量软提醒，引导模型适时收敛而非无止境发散搜索。
		nextMaxSteps := rt.resolveMaxSteps(activeSkills, state.UnlockedToolsSnapshot())
		softNotice := ""
		if noProgressSteps >= maxConsecutiveNoProgressSteps {
			forceFinalize = true
			finalizeReason = "连续多步未取得新的有效证据"
			slog.Info("连续无进展触发提前收口", "req_id", state.RequestID, "step", step+1, "no_progress_steps", noProgressSteps)
		} else if nextMaxSteps >= 4 && step == nextMaxSteps-3 && !finalBudgetHinted {
			finalBudgetHinted = true
			softNotice = "\n\n（系统提示：本轮仅剩最后 1 次工具调用机会，如核心证据已齐请直接整合输出，勿再发散搜索。）"
		} else if nextMaxSteps >= 12 && step == 7 && !softHintInjected {
			softHintInjected = true
			softNotice = "\n\n（系统提示：本轮已执行较多取证步骤，若核心事实已充分请尽快整理最终分析，避免重复检索。）"
		}

		for i, tc := range res.ToolCalls {
			content := results[i]
			if softNotice != "" && i == len(res.ToolCalls)-1 {
				content += softNotice
			}
			messages = append(messages, retrieval.AgentMessage{
				Role:       "tool",
				ToolCallID: tc.ID,
				Content:    content,
			})
		}

		// 3：工具执行完成后立即向前端同步最新盘面快照与参考依据元数据。
		rt.emitMeta(state, emit)
		emit(Event{Kind: EventStatus, Label: "正在思考…"})
	}

	return rt.fallbackAnswer(ctx, req, state, recorder, emit), true, nil
}

// appendToolNotice 在不破坏消息角色交替顺序的前提下，向本步请求的副本末尾附加收口提示。
func appendToolNotice(messages []retrieval.AgentMessage, notice string) []retrieval.AgentMessage {
	cloned := slices.Clone(messages)
	if len(cloned) > 0 && cloned[len(cloned)-1].Role == "tool" {
		cloned[len(cloned)-1].Content += "\n\n" + notice
		return cloned
	}
	return append(cloned, retrieval.AgentMessage{Role: "user", Content: notice})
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
		toolName := "fetch_stock_snapshot"
		if asksOnlyQuote(req.Question) {
			toolName = "get_stock_quote"
		}
		if _, hasFetch := rt.Tools.Get(toolName); hasFetch {
			args, _ := json.Marshal(map[string]string{"code": code})
			res, err := rt.executeTool(ctx, retrieval.ToolCall{Name: toolName, Arguments: string(args)}, state, recorder)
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
	res, err := rt.executeTool(ctx, retrieval.ToolCall{Name: "search_knowledge", Arguments: string(searchArgs)}, state, recorder)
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
		return rt.fallbackAnswer(ctx, req, state, recorder, emit), true, nil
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

// fallbackAnswer 在推理模型异常时使用本地已召回（或补召回）的专题与原文生成可读的离线兜底答复。
func (rt *Runtime) fallbackAnswer(ctx context.Context, req Request, state *RunState, recorder *TraceRecorder, emit EventSink) knowledge.Answer {
	// 若降级前尚未执行过知识检索，补一次本地离线检索确保降级答复仍有依据。
	_, topics, sources, snap := state.SnapshotMeta()
	if len(sources) == 0 && len(topics) == 0 {
		args, _ := json.Marshal(map[string]string{"query": req.Question})
		_, _ = rt.executeTool(ctx, retrieval.ToolCall{Name: "search_knowledge", Arguments: string(args)}, state, recorder)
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

// buildAgentSystemPrompt 将权威时间与交易日历、作者思想总纲、跨会话用户画像、已按需加载的正文技能和未激活技能轻量目录合成为系统提示词。
func buildAgentSystemPrompt(mind knowledge.Mind, clock market.MarketClock, memories []knowledge.MemoryItem, activeSkills, inactiveSkills []Skill) string {
	if strings.TrimSpace(mind.Identity.Name) == "" {
		mind = knowledge.DefaultMind()
	}
	var b strings.Builder
	fmt.Fprintf(&b, "你是“%s”。%s\n\n", mind.Identity.Name, mind.Identity.Role)

	b.WriteString("## 当前权威时间与 A 股交易日历（严格遵守，不得出错）\n")
	b.WriteString(clock.FormatPromptHeader())
	b.WriteString("- 严格区分「当前北京时间」「数据归属交易日」与「采集/快讯时间」：休市日或盘前未开市时，严禁把上一交易日的盘面、涨停数、个股涨跌幅或持仓盈亏表述为“今天开盘/今天收盘/今天在发酵”。\n")
	b.WriteString("- 引用 A 股行情与盘面情绪时必须按数据归属交易日表述，引用外部快讯或跨市场事件时按消息发布时间表述；若工具返回的旧快照日期与权威交易日历冲突，一律以本节权威交易日历为准。\n\n")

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
	b.WriteString("- 当老铁要求复盘具体某笔买卖时机、核对逐笔成交细节时，调用 `get_my_portfolio` 获取精确到秒的交易流水；当需要全市场情绪周期、连板天梯与领涨主线板块时，调用 `get_radar_snapshot`；只问最新价格时调用 `get_stock_quote`；需要某只股票的多维盘面与分时时，调用 `fetch_stock_snapshot`。若最新工具结果与更早轮次盘面存在时间差，一律以最新数据为准。\n")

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
