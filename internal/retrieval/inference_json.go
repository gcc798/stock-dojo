package retrieval

import (
	"context"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"errors"
	"io"
	"net/http"

	"stock-dojo/internal/utils"
)

var errInvalidAnswerJSON = errors.New("模型 JSON 答复格式无效")

// CompleteJSON 以 JSON 模式调用大模型并反序列化到 result，供实战看板等结构化研判场景复用。
func (m Inference) CompleteJSON(ctx context.Context, system, input string, budget int, allowThinking bool, result any) error {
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
	endpoint := ollamaEndpoint
	model := m.Model
	if model == "" {
		model = DefaultLocalModel
	}
	payload := map[string]any{"model": model, "messages": messages, "stream": false}
	if m.Provider == "deepseek" {
		endpoint = deepSeekEndpoint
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
	res, err := m.postInference(ctx, endpoint, payload)
	if err != nil {
		return "", err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return "", utils.StatusError(res)
	}
	var response struct {
		Done       bool   // 模型是否已发送流式结束标记
		DoneReason string `json:"done_reason"` // 模型提供的本轮结束原因
		Message    struct {
			Content string // 消息正文或业务内容
		} // 服务或模型返回的消息体
		Choices []struct {
			FinishReason string `json:"finish_reason"` // 模型给出的停止或工具调用原因
			Message      struct {
				Content string // 消息正文或业务内容
			} // 服务或模型返回的消息体
		} // 模型返回的候选回复数组
		Usage *Usage // 提供方统计的Token用量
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
