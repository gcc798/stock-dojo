package retrieval

import (
	"bufio"
	"context"
	json "encoding/json/v2"
	"errors"
	"io"
	"net/http"
	"strings"

	"stock-dojo/internal/knowledge"
	"stock-dojo/internal/utils"
)

// StreamCallbacks 定义流式生成过程中的状态与增量回调。
type StreamCallbacks struct {
	OnThinking func()             // 模型进入思考阶段时触发的回调
	OnDelta    func(chunk string) // 收到正文增量分片时触发的回调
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
	endpoint := ollamaEndpoint
	model := m.Model
	if model == "" {
		model = DefaultLocalModel
	}
	payload := map[string]any{"model": model, "messages": wire, "stream": true}
	if m.Provider == "deepseek" {
		endpoint = deepSeekEndpoint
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
	res, err := m.postInference(ctx, endpoint, payload)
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
				FinishReason string `json:"finish_reason"` // 模型给出的停止或工具调用原因
				Delta        struct {
					Content          string `json:"content"`           // 消息正文或业务内容
					ReasoningContent string `json:"reasoning_content"` // 模型流中内部推理增量字段
				} `json:"delta"` // 本次流帧新增的内容
			} `json:"choices"` // 模型返回的候选回复数组
			Usage *Usage `json:"usage"` // 提供方统计的Token用量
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
			Done    bool `json:"done"` // 模型是否已发送流式结束标记
			Message struct {
				Content string `json:"content"` // 消息正文或业务内容
			} `json:"message"` // 服务或模型返回的消息体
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
