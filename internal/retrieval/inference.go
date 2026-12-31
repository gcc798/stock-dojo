package retrieval

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"stock-dojo/internal/utils"
	"strings"
	"time"
	"unicode/utf8"

	"stock-dojo/internal/knowledge"
)

// DefaultLocalModel 是本机 Ollama 推理的默认模型。
const DefaultLocalModel = "qwen3.5:9b-q4_K_M"

// Inference 保存后端推理配置及可选的单请求用量观察函数。
type Inference struct {
	Provider string      // 推理供应商：deepseek 或 ollama
	Model    string      // 使用的模型名称（如 deepseek-flash / qwen3.5:9b-q4_K_M）
	APIKey   string      // 云端供应商鉴权密钥（严禁写入日志）
	Thinking bool        // 是否启用云端深度思考模式
	Observe  func(Usage) // 可选的单次请求 Token 用量观测回调
}

// Usage 是 DeepSeek 返回的 token 账单计数。
type Usage struct {
	CacheHit  int `json:"prompt_cache_hit_tokens"`  // 命中前缀缓存的输入 Token 数
	CacheMiss int `json:"prompt_cache_miss_tokens"` // 未命中缓存的输入 Token 数
	Output    int `json:"completion_tokens"`        // 模型生成的输出 Token 数
}

// StreamCallbacks 定义流式生成过程中的状态与增量回调。
type StreamCallbacks struct {
	OnThinking func()             // 模型进入思考阶段时触发的回调
	OnDelta    func(chunk string) // 收到正文增量分片时触发的回调
}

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
	Content          string     // 本步生成的完整正文内容
	ReasoningContent string     // 本步生成的思考过程内容
	ToolCalls        []ToolCall // 本步模型请求并发执行的工具调用列表
	FinishReason     string     // 模型结束原因（stop / tool_calls / length 等）
	Usage            Usage      // 本步返回的 Token 账单计数
}

var inferenceHTTP = &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error {
	return http.ErrUseLastResponse
}}

// SetHTTPClientForTest 允许跨包单元测试注入自定义 HTTP Transport，并返回恢复函数。
func SetHTTPClientForTest(client *http.Client) func() {
	prev := inferenceHTTP
	inferenceHTTP = client
	return func() { inferenceHTTP = prev }
}

var errInvalidAnswerJSON = errors.New("模型 JSON 答复格式无效")

// CompleteJSON 以 JSON 模式调用大模型并反序列化到 result，供实战看板等结构化研判场景复用。
func (m Inference) CompleteJSON(ctx context.Context, system, input string, budget int, allowThinking bool, result any) error {
	return m.chat(ctx, system, input, budget, allowThinking, result)
}

func (m Inference) chat(ctx context.Context, system, input string, budget int, allowThinking bool, result any) error {
	_, _, _, err := m.CompleteJSONDetailed(ctx, system, input, budget, allowThinking, result)
	return err
}

// CompleteJSONDetailed 在 CompleteJSON 基础上返回原始模型文本、累计 Token 用量与是否触发 JSON 格式补发重试，供观测追踪记录。
func (m Inference) CompleteJSONDetailed(ctx context.Context, system, input string, budget int, allowThinking bool, result any) (string, Usage, bool, error) {
	var totalUsage Usage
	origObserve := m.Observe
	local := m
	local.Observe = func(u Usage) {
		totalUsage.CacheHit += u.CacheHit
		totalUsage.CacheMiss += u.CacheMiss
		totalUsage.Output += u.Output
		if origObserve != nil {
			origObserve(u)
		}
	}
	content, err := local.complete(ctx, system, input, budget, allowThinking)
	if err != nil {
		return content, totalUsage, false, err
	}
	retried := false
	// 只在云端返回无效 JSON 时补一次请求。限流、网络错误和取消维持原有回退。
	if local.Provider == "deepseek" && !jsontext.Value(content).IsValid() {
		retried = true
		content, err = local.complete(ctx, system+"\n只返回 JSON 对象，不要添加 Markdown、注释或前后说明。", input, budget, false)
		if err != nil {
			return content, totalUsage, retried, err
		}
	}
	if err := json.Unmarshal([]byte(content), result, json.MatchCaseInsensitiveNames(true)); err != nil {
		return content, totalUsage, retried, errInvalidAnswerJSON
	}
	return content, totalUsage, retried, nil
}

func (m Inference) complete(ctx context.Context, system, input string, budget int, allowThinking bool) (string, error) {
	messages := []map[string]string{{"role": "system", "content": system}, {"role": "user", "content": input}}
	endpoint := "http://127.0.0.1:11434/api/chat"
	model := m.Model
	if model == "" {
		model = DefaultLocalModel
	}
	payload := map[string]any{"model": model, "messages": messages, "stream": false}
	if m.Provider == "deepseek" {
		endpoint = "https://api.deepseek.com/chat/completions"
		// DeepSeek 的 JSON 模式要求提示词明确出现 JSON。
		messages[0]["content"] += "\n仅输出有效的 JSON 对象。"
		thinking := "disabled"
		if allowThinking && m.Thinking {
			thinking = "enabled"
			budget = max(budget, 3072)
		}
		payload["thinking"] = map[string]string{"type": thinking}
		payload["response_format"] = map[string]string{"type": "json_object"}
		payload["temperature"] = 0
		payload["max_tokens"] = budget
	} else {
		payload["think"] = false
		payload["keep_alive"] = "3m"
		payload["format"] = "json"
		payload["options"] = map[string]int{"num_ctx": 8192, "num_predict": budget, "temperature": 0, "seed": 42}
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(raw))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	if m.Provider == "deepseek" {
		req.Header.Set("Authorization", "Bearer "+m.APIKey)
	}
	res, err := inferenceHTTP.Do(req)
	if err != nil {
		return "", err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return "", utils.StatusError(res)
	}
	var response struct {
		Done       bool
		DoneReason string `json:"done_reason"`
		Message    struct{ Content string }
		Choices    []struct {
			FinishReason string `json:"finish_reason"`
			Message      struct{ Content string }
		}
		Usage *Usage
	}
	if err := json.UnmarshalRead(io.LimitReader(res.Body, 1<<20), &response, json.MatchCaseInsensitiveNames(true)); err != nil {
		return "", errors.New("模型响应格式无效")
	}
	content := response.Message.Content
	if m.Provider == "deepseek" {
		if response.Usage != nil && m.Observe != nil {
			m.Observe(*response.Usage)
		}
		if len(response.Choices) == 0 || response.Choices[0].FinishReason != "stop" {
			return "", errors.New("DeepSeek 未完成回答")
		}
		content = response.Choices[0].Message.Content
	} else if !response.Done || response.DoneReason != "stop" {
		return "", errors.New("本地模型未完成回答")
	}
	return content, nil
}

// StreamText 发送多轮自由文本对话请求并流式返回增量内容；遇到异常中断时返回明确错误。
func (m Inference) StreamText(ctx context.Context, messages []knowledge.ChatMessage, budget int, allowThinking bool, cb StreamCallbacks) (string, error) {
	if len(messages) == 0 {
		return "", errors.New("对话消息为空")
	}
	wire := make([]map[string]string, 0, len(messages))
	for _, msg := range messages {
		wire = append(wire, map[string]string{"role": msg.Role, "content": msg.Content})
	}
	endpoint := "http://127.0.0.1:11434/api/chat"
	model := m.Model
	if model == "" {
		model = DefaultLocalModel
	}
	payload := map[string]any{"model": model, "messages": wire, "stream": true}
	if m.Provider == "deepseek" {
		endpoint = "https://api.deepseek.com/chat/completions"
		thinking := "disabled"
		if allowThinking && m.Thinking {
			thinking = "enabled"
			budget = max(budget, 4096)
		}
		payload["thinking"] = map[string]string{"type": thinking}
		payload["max_tokens"] = budget
		payload["stream_options"] = map[string]bool{"include_usage": true}
		// 非思考模式下使用温和采样温度，使第一人称口语表达更自然。
		if thinking == "disabled" {
			payload["temperature"] = 0.45
		}
	} else {
		payload["think"] = false
		payload["keep_alive"] = "5m"
		payload["options"] = map[string]any{"num_ctx": 8192, "num_predict": budget, "temperature": 0.4}
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(raw))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	if m.Provider == "deepseek" {
		req.Header.Set("Authorization", "Bearer "+m.APIKey)
	}
	res, err := inferenceHTTP.Do(req)
	if err != nil {
		return "", err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return "", utils.StatusError(res)
	}
	if m.Provider == "deepseek" {
		return m.readDeepSeekStream(res.Body, cb)
	}
	return m.readOllamaStream(res.Body, cb)
}

// readDeepSeekStream 解析 OpenAI 兼容 SSE 流，隐藏内部思考文本仅触发状态回调。
func (m Inference) readDeepSeekStream(body io.Reader, cb StreamCallbacks) (string, error) {
	scanner := bufio.NewScanner(body)
	scanner.Buffer(make([]byte, 0, 64*1024), 2<<20)
	var out strings.Builder
	notifiedThinking := false
	finished := false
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
			finished = true
			break
		}
		var chunk struct {
			Choices []struct {
				FinishReason string `json:"finish_reason"`
				Delta        struct {
					Content          string `json:"content"`
					ReasoningContent string `json:"reasoning_content"`
				} `json:"delta"`
			} `json:"choices"`
			Usage *Usage `json:"usage"`
		}
		if err := json.Unmarshal([]byte(data), &chunk, json.MatchCaseInsensitiveNames(true)); err != nil {
			continue
		}
		if chunk.Usage != nil && m.Observe != nil {
			m.Observe(*chunk.Usage)
		}
		if len(chunk.Choices) == 0 {
			continue
		}
		choice := chunk.Choices[0]
		if choice.Delta.ReasoningContent != "" && !notifiedThinking {
			notifiedThinking = true
			if cb.OnThinking != nil {
				cb.OnThinking()
			}
		}
		if choice.Delta.Content != "" {
			out.WriteString(choice.Delta.Content)
			if cb.OnDelta != nil {
				cb.OnDelta(choice.Delta.Content)
			}
		}
		if choice.FinishReason == "stop" || choice.FinishReason == "length" {
			finished = true
		}
	}
	if err := scanner.Err(); err != nil {
		return out.String(), err
	}
	text := strings.TrimSpace(out.String())
	if !finished || text == "" {
		return text, errors.New("DeepSeek 流式响应未正常结束")
	}
	return text, nil
}

// readOllamaStream 解析 Ollama 逐行 JSON 流，逐块回调生成正文。
func (m Inference) readOllamaStream(body io.Reader, cb StreamCallbacks) (string, error) {
	scanner := bufio.NewScanner(body)
	scanner.Buffer(make([]byte, 0, 64*1024), 2<<20)
	var out strings.Builder
	done := false
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var chunk struct {
			Done    bool `json:"done"`
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		}
		if err := json.Unmarshal([]byte(line), &chunk, json.MatchCaseInsensitiveNames(true)); err != nil {
			return out.String(), errors.New("本地模型流式响应格式无效")
		}
		if chunk.Message.Content != "" {
			out.WriteString(chunk.Message.Content)
			if cb.OnDelta != nil {
				cb.OnDelta(chunk.Message.Content)
			}
		}
		if chunk.Done {
			done = true
			break
		}
	}
	if err := scanner.Err(); err != nil {
		return out.String(), err
	}
	text := strings.TrimSpace(out.String())
	if !done || text == "" {
		return text, errors.New("本地模型流式响应未正常结束")
	}
	return text, nil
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

	const rewritePrompt = `你是股票课程知识库的检索词提炼助手。根据对话上下文和用户当前输入（可能是追问，也可能是一段大盘/板块/个股盘面描述），提炼一句 12 到 60 字的中文检索词，覆盖最核心的战法、盘面状态或交易问题（如指数预案、情绪周期、题材分化、竞价三一、炸板回封、低吸、趋势平台修复、量价背离、不及预期卖点等）。只返回 JSON 对象 {"query":"检索词"}。`
	var res struct {
		Query string `json:"query"`
	}
	if err := m.chat(rewriteCtx, rewritePrompt, buf.String(), 96, false, &res); err != nil {
		return fallback
	}
	query := strings.TrimSpace(res.Query)
	if query == "" || utf8.RuneCountInString(query) > 200 {
		return fallback
	}
	return query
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
		payload["tool_choice"] = "auto"
	}

	raw, err := json.Marshal(payload)
	if err != nil {
		return StepResult{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://api.deepseek.com/chat/completions", bytes.NewReader(raw))
	if err != nil {
		return StepResult{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+m.APIKey)
	res, err := inferenceHTTP.Do(req)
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
		id   string
		name string
		args strings.Builder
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
	)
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
				FinishReason string `json:"finish_reason"`
				Delta        struct {
					Content          string `json:"content"`
					ReasoningContent string `json:"reasoning_content"`
					ToolCalls        []struct {
						Index    int    `json:"index"`
						ID       string `json:"id"`
						Function struct {
							Name      string `json:"name"`
							Arguments string `json:"arguments"`
						} `json:"function"`
					} `json:"tool_calls"`
				} `json:"delta"`
			} `json:"choices"`
			Usage *Usage `json:"usage"`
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
			contentBuf.WriteString(choice.Delta.Content)
			if cb.OnDelta != nil {
				cb.OnDelta(choice.Delta.Content)
			}
		}
		if choice.FinishReason != "" {
			finishReason = choice.FinishReason
		}
	}
	if err := scanner.Err(); err != nil {
		return StepResult{}, err
	}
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
	if len(calls) == 0 && text == "" {
		return StepResult{}, errors.New("DeepSeek 未返回工具调用或有效正文")
	}
	return StepResult{
		Content:          text,
		ReasoningContent: reasoningBuf.String(),
		ToolCalls:        calls,
		FinishReason:     finishReason,
		Usage:            stepUsage,
	}, nil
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
