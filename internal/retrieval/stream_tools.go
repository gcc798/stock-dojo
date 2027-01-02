package retrieval

import (
	"bufio"
	"context"
	json "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"stock-dojo/internal/knowledge"
)

// ToolSpec 描述单个可调用函数的标准 OpenAI/DeepSeek 协议定义。
type ToolSpec struct {
	Name        string         `json:"name"`        // 工具唯一名称
	Description string         `json:"description"` // 供模型理解的工具能力与调用时机说明
	Parameters  map[string]any `json:"parameters"`  // JSON Schema 格式的入参定义
}

// ToolCall 表示模型在单轮决策中请求执行的一次工具调用。
type ToolCall struct {
	ID        string `json:"id"`        // 本次工具调用唯一 ID（回传 tool 消息时需原样对应）
	Name      string `json:"name"`      // 模型决定调用的工具名称
	Arguments string `json:"arguments"` // JSON 字符串形式的调用入参
}

// AgentMessage 表示 Agent 工具循环中的消息（支持 system / user / assistant / tool 与 tool_calls）。
type AgentMessage struct {
	Role             string     // 消息角色：system / user / assistant / tool
	Content          string     // 消息文本内容或工具执行结果观察文本
	ReasoningContent string     // DeepSeek 思考链内容（多步工具循环中按规范透传）
	ToolCallID       string     // role 为 tool 时对应的 ToolCall.ID
	ToolCalls        []ToolCall // role 为 assistant 时发出的工具调用列表
}

// StepResult 封装单步流式推理结果：要么触发 tool_calls 进入下一步，要么输出最终正文。
type StepResult struct {
	Content          string     // 本步生成的完整正文内容（已剥离泄漏的 DSML 工具标记）
	ReasoningContent string     // 本步生成的思考过程内容
	ToolCalls        []ToolCall // 本步模型请求并发执行的工具调用列表
	FinishReason     string     // 模型结束原因（stop / tool_calls / length 等）
	Usage            Usage      // 本步返回的 Token 账单计数
	LeakedToolMarkup bool       // 模型是否将底层 DSML 工具调用标记泄漏到了正文流中
}

// StreamToolStep 执行单步支持 Function Calling 的流式推理：若模型决定调工具则收集 tool_calls，若直接作答则实时流式推送正文。
func (m Inference) StreamToolStep(
	ctx context.Context,
	messages []AgentMessage,
	tools []ToolSpec,
	budget int,
	allowThinking bool,
	cb StreamCallbacks,
) (StepResult, error) {
	return m.StreamToolStepWithChoice(ctx, messages, tools, "auto", budget, allowThinking, cb)
}

// StreamToolStepWithChoice 执行单步流式工具推理，并允许显式指定 tool_choice（如 "auto" 或 "none"）。
// 当需要在终态步禁止继续调用工具时，应保留 tools 定义并传入 toolChoice="none"，避免服务端退出工具解析态导致 DSML 标记泄漏。
func (m Inference) StreamToolStepWithChoice(
	ctx context.Context,
	messages []AgentMessage,
	tools []ToolSpec,
	toolChoice string,
	budget int,
	allowThinking bool,
	cb StreamCallbacks,
) (StepResult, error) {
	if len(messages) == 0 {
		return StepResult{}, errors.New("对话消息为空")
	}
	if m.Provider != "deepseek" {
		// 本地 Ollama 降级走纯文本流式生成，由 Agent 运行时通过确定性工具计划完成取证。
		plain := make([]knowledge.ChatMessage, 0, len(messages))
		for _, msg := range messages {
			if msg.Role == "system" || msg.Role == "user" || msg.Role == "assistant" {
				if strings.TrimSpace(msg.Content) != "" {
					plain = append(plain, knowledge.ChatMessage{Role: msg.Role, Content: msg.Content})
				}
			}
		}
		text, err := m.StreamText(ctx, plain, budget, false, cb)
		if err != nil {
			return StepResult{}, err
		}
		return StepResult{Content: text, FinishReason: "stop"}, nil
	}

	wireMsgs := make([]map[string]any, 0, len(messages))
	for _, msg := range messages {
		item := map[string]any{"role": msg.Role}
		switch msg.Role {
		case "tool":
			item["tool_call_id"] = msg.ToolCallID
			item["content"] = msg.Content
		case "assistant":
			if msg.Content != "" {
				item["content"] = msg.Content
			} else {
				item["content"] = nil
			}
			if msg.ReasoningContent != "" {
				item["reasoning_content"] = msg.ReasoningContent
			}
			if len(msg.ToolCalls) > 0 {
				tcs := make([]map[string]any, 0, len(msg.ToolCalls))
				for _, tc := range msg.ToolCalls {
					tcs = append(tcs, map[string]any{
						"id":   tc.ID,
						"type": "function",
						"function": map[string]string{
							"name":      tc.Name,
							"arguments": tc.Arguments,
						},
					})
				}
				item["tool_calls"] = tcs
			}
		default:
			item["content"] = msg.Content
		}
		wireMsgs = append(wireMsgs, item)
	}

	model := m.Model
	if model == "" {
		model = "deepseek-flash"
	}
	thinking := "disabled"
	if allowThinking && m.Thinking {
		thinking = "enabled"
		budget = max(budget, 4096)
	}
	payload := map[string]any{
		"model":          model,
		"messages":       wireMsgs,
		"stream":         true,
		"thinking":       map[string]string{"type": thinking},
		"max_tokens":     budget,
		"stream_options": map[string]bool{"include_usage": true},
	}
	if thinking == "disabled" {
		payload["temperature"] = 0.35
	}
	if len(tools) > 0 {
		wireTools := make([]map[string]any, 0, len(tools))
		for _, t := range tools {
			wireTools = append(wireTools, map[string]any{
				"type": "function",
				"function": map[string]any{
					"name":        t.Name,
					"description": t.Description,
					"parameters":  t.Parameters,
				},
			})
		}
		payload["tools"] = wireTools
		if strings.TrimSpace(toolChoice) == "" {
			toolChoice = "auto"
		}
		payload["tool_choice"] = toolChoice
	}

	res, err := m.postInference(ctx, deepSeekEndpoint, payload)
	if err != nil {
		return StepResult{}, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		errBody, _ := io.ReadAll(io.LimitReader(res.Body, 512))
		return StepResult{}, fmt.Errorf("模型 HTTP %d: %s", res.StatusCode, strings.TrimSpace(string(errBody)))
	}
	return m.readDeepSeekToolStream(res.Body, cb)
}

func (m Inference) readDeepSeekToolStream(body io.Reader, cb StreamCallbacks) (StepResult, error) {
	scanner := bufio.NewScanner(body)
	scanner.Buffer(make([]byte, 0, 64*1024), 2<<20)

	type tcAcc struct {
		id   string          // 模型生成的工具调用ID
		name string          // 由流式分片累积的工具名称
		args strings.Builder // 由流式分片累积的参数正文
	}
	var (
		contentBuf       strings.Builder
		reasoningBuf     strings.Builder
		accByIndex       = map[int]*tcAcc{}
		maxIndex         = -1
		notifiedThinking bool
		finishReason     string
		doneSeen         bool
		stepUsage        Usage
		dsmlFilter       dsmlStreamFilter
	)
	emitClean := func(chunk string) {
		if chunk == "" {
			return
		}
		contentBuf.WriteString(chunk)
		if cb.OnDelta != nil {
			cb.OnDelta(chunk)
		}
	}
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, ":") {
			continue
		}
		data, ok := strings.CutPrefix(line, "data:")
		if !ok {
			continue
		}
		data = strings.TrimSpace(data)
		if data == "[DONE]" {
			doneSeen = true
			break
		}
		var chunk struct {
			Choices []struct {
				FinishReason string `json:"finish_reason"` // 模型给出的停止或工具调用原因
				Delta        struct {
					Content          string `json:"content"`           // 消息正文或业务内容
					ReasoningContent string `json:"reasoning_content"` // 模型流中内部推理增量字段
					ToolCalls        []struct {
						Index    int    `json:"index"` // 上游流帧中工具调用所属的顺序索引
						ID       string `json:"id"`    // 对应记录的稳定标识
						Function struct {
							Name      string `json:"name"`      // 对象名称或证券简称
							Arguments string `json:"arguments"` // 工具参数的JSON文本
						} `json:"function"` // 该工具调用的函数名和参数
					} `json:"tool_calls"` // 助手本步骤请求执行的工具调用列表
				} `json:"delta"` // 本次流帧新增的内容
			} `json:"choices"` // 模型返回的候选回复数组
			Usage *Usage `json:"usage"` // 提供方统计的Token用量
		}
		if err := json.Unmarshal([]byte(data), &chunk, json.MatchCaseInsensitiveNames(true)); err != nil {
			continue
		}
		if chunk.Usage != nil {
			stepUsage = *chunk.Usage
			if m.Observe != nil {
				m.Observe(*chunk.Usage)
			}
		}
		if len(chunk.Choices) == 0 {
			continue
		}
		choice := chunk.Choices[0]
		if choice.Delta.ReasoningContent != "" {
			reasoningBuf.WriteString(choice.Delta.ReasoningContent)
			if !notifiedThinking {
				notifiedThinking = true
				if cb.OnThinking != nil {
					cb.OnThinking()
				}
			}
		}
		if len(choice.Delta.ToolCalls) > 0 {
			for _, part := range choice.Delta.ToolCalls {
				acc, exists := accByIndex[part.Index]
				if !exists {
					acc = &tcAcc{}
					accByIndex[part.Index] = acc
				}
				if part.Index > maxIndex {
					maxIndex = part.Index
				}
				if part.ID != "" {
					acc.id = part.ID
				}
				if part.Function.Name != "" {
					acc.name += part.Function.Name
				}
				if part.Function.Arguments != "" {
					acc.args.WriteString(part.Function.Arguments)
				}
			}
		}
		if choice.Delta.Content != "" {
			emitClean(dsmlFilter.Write(choice.Delta.Content))
		}
		if choice.FinishReason != "" {
			finishReason = choice.FinishReason
		}
	}
	if err := scanner.Err(); err != nil {
		return StepResult{}, err
	}
	emitClean(dsmlFilter.Flush())
	var calls []ToolCall
	for i := 0; i <= maxIndex; i++ {
		if acc, ok := accByIndex[i]; ok && acc.name != "" {
			args := strings.TrimSpace(acc.args.String())
			if args == "" {
				args = "{}"
			}
			calls = append(calls, ToolCall{ID: acc.id, Name: acc.name, Arguments: args})
		}
	}
	text := strings.TrimSpace(contentBuf.String())
	if !doneSeen && finishReason == "" {
		return StepResult{}, errors.New("DeepSeek 工具流式响应未正常结束")
	}
	if len(calls) == 0 && text == "" && !dsmlFilter.leaked {
		return StepResult{}, errors.New("DeepSeek 未返回工具调用或有效正文")
	}
	return StepResult{
		Content:          text,
		ReasoningContent: reasoningBuf.String(),
		ToolCalls:        calls,
		FinishReason:     finishReason,
		Usage:            stepUsage,
		LeakedToolMarkup: dsmlFilter.leaked,
	}, nil
}

// ContainsDSMLMarkup 判断文本中是否包含 DeepSeek 原始 DSML 工具调用泄漏标记。
func ContainsDSMLMarkup(text string) bool {
	return findDSMLStart(text) >= 0
}

// StripDSMLMarkup 截断并返回 DSML 工具调用标记之前的合法正文。
func StripDSMLMarkup(text string) string {
	idx := findDSMLStart(text)
	if idx < 0 {
		return strings.TrimSpace(text)
	}
	return strings.TrimSpace(text[:idx])
}

// dsmlStreamFilter 在流式推送正文时拦截跨分片的 DeepSeek 原始 DSML 工具标记，防止脏标签透传给前端。
type dsmlStreamFilter struct {
	pending string // 暂存尾部可能是 DSML 起始前缀的短片段
	leaked  bool   // 一旦检测到 DSML 起点即置为 true 并丢弃后续内容
}

func (f *dsmlStreamFilter) Write(chunk string) string {
	if f.leaked || chunk == "" {
		return ""
	}
	f.pending += chunk
	if idx := findDSMLStart(f.pending); idx >= 0 {
		safe := f.pending[:idx]
		f.pending = ""
		f.leaked = true
		return safe
	}
	lastLT := strings.LastIndexByte(f.pending, '<')
	if lastLT < 0 {
		safe := f.pending
		f.pending = ""
		return safe
	}
	suffix := f.pending[lastLT:]
	if couldBeDSMLPrefix(suffix) {
		safe := f.pending[:lastLT]
		f.pending = suffix
		return safe
	}
	safe := f.pending
	f.pending = ""
	return safe
}

func (f *dsmlStreamFilter) Flush() string {
	if f.leaked || f.pending == "" {
		f.pending = ""
		return ""
	}
	if idx := findDSMLStart(f.pending); idx >= 0 {
		safe := f.pending[:idx]
		f.pending = ""
		f.leaked = true
		return safe
	}
	safe := f.pending
	f.pending = ""
	return safe
}

// findDSMLStart 查找文本中 DeepSeek DSML 工具调用标记（如 "<｜DSML｜" 或 "< | | DSML"）的起始字节下标。
func findDSMLStart(s string) int {
	for i := 0; i < len(s); i++ {
		if s[i] != '<' {
			continue
		}
		j := i + 1
		hasBar := false
		for j < len(s) {
			if s[j] == ' ' || s[j] == '\t' || s[j] == '|' {
				if s[j] == '|' {
					hasBar = true
				}
				j++
				continue
			}
			if strings.HasPrefix(s[j:], "｜") {
				hasBar = true
				j += len("｜")
				continue
			}
			break
		}
		if hasBar && strings.HasPrefix(s[j:], "DSML") {
			return i
		}
	}
	return -1
}

// couldBeDSMLPrefix 判断以 '<' 开头的短尾串是否可能与后续分片拼出 DSML 标记。
func couldBeDSMLPrefix(suffix string) bool {
	if len(suffix) == 0 || suffix[0] != '<' || len(suffix) > 24 {
		return false
	}
	j := 1
	hasBar := false
	for j < len(suffix) {
		if suffix[j] == ' ' || suffix[j] == '\t' || suffix[j] == '|' {
			if suffix[j] == '|' {
				hasBar = true
			}
			j++
			continue
		}
		if strings.HasPrefix(suffix[j:], "｜") {
			hasBar = true
			j += len("｜")
			continue
		}
		break
	}
	rest := suffix[j:]
	if rest == "" {
		return true
	}
	return hasBar && strings.HasPrefix("DSML", rest)
}
