package agent

import (
	"crypto/rand"
	"encoding/hex"
	json "encoding/json/v2"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"stock-dojo/internal/retrieval"
	"stock-dojo/internal/tsstore"
)

// TraceRecorder 线程安全地记录单轮 Agent 执行过程中的上下文注入、每步 LLM 推理与并发工具调用明细。
type TraceRecorder struct {
	mu           sync.Mutex
	traceID      string
	startedAt    time.Time
	firstTokenMS int64
	skills       []string
	tools        []string
	llmSteps     int
	toolCalls    int
	hitTokens    int
	missTokens   int
	outTokens    int
	observations []tsstore.LLMObservation
}

// NewTraceRecorder 为单轮请求初始化全链路追踪记录器。
func NewTraceRecorder() *TraceRecorder {
	return &TraceRecorder{
		traceID:      newTraceID("tr"),
		startedAt:    time.Now(),
		firstTokenMS: -1,
	}
}

func newTraceID(prefix string) string {
	var b [6]byte
	_, _ = rand.Read(b[:])
	return fmt.Sprintf("%s-%d-%s", prefix, time.Now().UnixMilli(), hex.EncodeToString(b[:]))
}

// MarkFirstToken 记录本轮首次吐字（TTFT）相对起始时间的毫秒数。
func (r *TraceRecorder) MarkFirstToken() {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.firstTokenMS < 0 {
		r.firstTokenMS = time.Since(r.startedAt).Milliseconds()
	}
}

// RecordContext 记录本轮激活的 Skill、授权 Tool、系统提示词与实盘持仓上下文快照。
func (r *TraceRecorder) RecordContext(skills []string, allowedTools []string, systemPrompt, portfolioContext, sessionSummary, handoverNote string) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.skills = slices.Clone(skills)

	var out strings.Builder
	fmt.Fprintf(&out, "激活技能：%s\n授权工具：%s\n", strings.Join(skills, "、"), strings.Join(allowedTools, ", "))
	if strings.TrimSpace(sessionSummary) != "" {
		fmt.Fprintf(&out, "\n=== 会话历史纪要 ===\n%s\n", strings.TrimSpace(sessionSummary))
	}
	if strings.TrimSpace(portfolioContext) != "" {
		fmt.Fprintf(&out, "\n=== 实盘账户与持仓上下文 ===\n%s\n", strings.TrimSpace(portfolioContext))
	}
	if strings.TrimSpace(handoverNote) != "" {
		fmt.Fprintf(&out, "\n=== 看板/跨大师交接背景 ===\n%s\n", strings.TrimSpace(handoverNote))
	}

	r.observations = append(r.observations, tsstore.LLMObservation{
		Kind:            "context",
		Name:            "技能路由与实盘上下文",
		StartedOffsetMS: 0,
		DurationMS:      time.Since(r.startedAt).Milliseconds(),
		Status:          "ok",
		InputText:       systemPrompt,
		OutputText:      out.String(),
	})
}

// RecordLLMStep 记录单步大模型推理的完整输入消息、思考链、响应文本、Token 与耗时。
func (r *TraceRecorder) RecordLLMStep(
	step int,
	model string,
	thinking bool,
	stepStart time.Time,
	stepTTFT int64,
	messages []retrieval.AgentMessage,
	res retrieval.StepResult,
	err error,
) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()

	r.llmSteps++
	r.hitTokens += res.Usage.CacheHit
	r.missTokens += res.Usage.CacheMiss
	r.outTokens += res.Usage.Output

	inputJSON := formatMessagesForTrace(messages)
	outputText := res.Content
	if len(res.ToolCalls) > 0 {
		var b strings.Builder
		if strings.TrimSpace(res.Content) != "" {
			b.WriteString(res.Content)
			b.WriteString("\n\n")
		}
		b.WriteString("【模型请求调用工具】\n")
		for _, tc := range res.ToolCalls {
			fmt.Fprintf(&b, "- %s(%s)\n", tc.Name, strings.TrimSpace(tc.Arguments))
		}
		outputText = b.String()
	}

	status := "ok"
	errMsg := ""
	if err != nil {
		status = "error"
		errMsg = err.Error()
	}
	offset := stepStart.Sub(r.startedAt).Milliseconds()
	if offset < 0 {
		offset = 0
	}

	r.observations = append(r.observations, tsstore.LLMObservation{
		Kind:            "llm",
		Name:            fmt.Sprintf("LLM Step %d", step),
		Model:           model,
		Thinking:        thinking,
		StartedOffsetMS: offset,
		DurationMS:      time.Since(stepStart).Milliseconds(),
		TTFTMS:          max(0, stepTTFT),
		CacheHitTokens:  res.Usage.CacheHit,
		CacheMissTokens: res.Usage.CacheMiss,
		OutputTokens:    res.Usage.Output,
		FinishReason:    res.FinishReason,
		Status:          status,
		ErrorMsg:        errMsg,
		InputText:       inputJSON,
		ReasoningText:   res.ReasoningContent,
		OutputText:      outputText,
	})
}

// RecordToolCall 记录单次原子工具调用的入参、结果文本、耗时与状态。
func (r *TraceRecorder) RecordToolCall(name string, started time.Time, argsJSON, outputText string, err error) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()

	r.toolCalls++
	if name != "" && !slices.Contains(r.tools, name) {
		r.tools = append(r.tools, name)
	}
	status := "ok"
	errMsg := ""
	if err != nil {
		status = "error"
		errMsg = err.Error()
	}
	offset := started.Sub(r.startedAt).Milliseconds()
	if offset < 0 {
		offset = 0
	}
	r.observations = append(r.observations, tsstore.LLMObservation{
		Kind:            "tool",
		Name:            name,
		StartedOffsetMS: offset,
		DurationMS:      time.Since(started).Milliseconds(),
		Status:          status,
		ErrorMsg:        errMsg,
		InputText:       strings.TrimSpace(argsJSON),
		OutputText:      outputText,
	})
}

// Build 汇总生成可直接落库 DuckDB 的顶层 LLMTrace 与按序编号的 Observations。
func (r *TraceRecorder) Build(req Request, masterID, provider, model string, thinking bool, answerText string, isFallback bool, runErr error) (tsstore.LLMTrace, []tsstore.LLMObservation) {
	r.mu.Lock()
	defer r.mu.Unlock()

	status := "ok"
	errMsg := ""
	if runErr != nil {
		status = "error"
		errMsg = runErr.Error()
	} else if isFallback {
		status = "fallback"
		errMsg = "模型异常，已自动降级为离线知识库兜底"
	}

	ttft := r.firstTokenMS
	if ttft < 0 {
		ttft = 0
	}
	totalTokens := r.hitTokens + r.missTokens + r.outTokens
	trace := tsstore.LLMTrace{
		TraceID:         r.traceID,
		ReqID:           req.RequestID,
		Scene:           "chat",
		MasterID:        masterID,
		ChatID:          req.ChatID,
		ChatTitle:       req.ChatTitle,
		StockCode:       req.StockCode,
		StockName:       req.StockName,
		SourceScene:     req.SourceScene,
		Provider:        provider,
		Model:           model,
		Thinking:        thinking,
		Skills:          slices.Clone(r.skills),
		Tools:           slices.Clone(r.tools),
		LLMStepCnt:      r.llmSteps,
		ToolCallCnt:     r.toolCalls,
		TTFTMS:          ttft,
		TotalMS:         time.Since(r.startedAt).Milliseconds(),
		CacheHitTokens:  r.hitTokens,
		CacheMissTokens: r.missTokens,
		OutputTokens:    r.outTokens,
		TotalTokens:     totalTokens,
		EstCostRMB:      tsstore.EstimateLLMCostRMB(provider, model, r.hitTokens, r.missTokens, r.outTokens),
		Status:          status,
		ErrorMsg:        errMsg,
		InputPreview:    strings.TrimSpace(req.Question),
		OutputPreview:   strings.TrimSpace(answerText),
		CreatedNS:       r.startedAt.UnixNano(),
	}

	obs := make([]tsstore.LLMObservation, len(r.observations))
	copy(obs, r.observations)
	for i := range obs {
		obs[i].TraceID = r.traceID
		obs[i].Seq = i + 1
		obs[i].ObsID = fmt.Sprintf("%s-ob-%d", r.traceID, i+1)
	}
	return trace, obs
}

func formatMessagesForTrace(messages []retrieval.AgentMessage) string {
	type slimMsg struct {
		Role       string               `json:"role"`
		Content    string               `json:"content,omitempty"`
		ToolCallID string               `json:"tool_call_id,omitempty"`
		ToolCalls  []retrieval.ToolCall `json:"tool_calls,omitempty"`
	}
	out := make([]slimMsg, 0, len(messages))
	for _, m := range messages {
		out = append(out, slimMsg{
			Role:       m.Role,
			Content:    m.Content,
			ToolCallID: m.ToolCallID,
			ToolCalls:  m.ToolCalls,
		})
	}
	raw, err := json.Marshal(out)
	if err != nil {
		return ""
	}
	return string(raw)
}
