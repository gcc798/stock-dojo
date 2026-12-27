package retrieval

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
)

// StudyModel 是课程问答默认的本地模型。
const StudyModel = "qwen3.5:9b-q4_K_M"

// Inference 保存后端推理配置及可选的单请求用量观察函数。
type Inference struct {
	Provider, Model, APIKey string
	Thinking                bool
	Observe                 func(Usage)
}

// Usage 是 DeepSeek 返回的 token 账单计数。
type Usage struct {
	CacheHit  int `json:"prompt_cache_hit_tokens"`
	CacheMiss int `json:"prompt_cache_miss_tokens"`
	Output    int `json:"completion_tokens"`
}

var inferenceHTTP = &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error {
	return http.ErrUseLastResponse
}}

var errInvalidAnswerJSON = errors.New("模型 JSON 答复格式无效")

// chat 统一返回供应商生成的 JSON，并拒绝截断或不完整的答复。
func (m Inference) chat(ctx context.Context, system, input string, budget int, allowThinking bool, result any) error {
	content, err := m.complete(ctx, system, input, budget, allowThinking)
	if err != nil {
		return err
	}
	// 只在云端返回无效 JSON 时补一次请求。限流、网络错误和取消维持原有回退。
	if m.Provider == "deepseek" && !jsontext.Value(content).IsValid() {
		content, err = m.complete(ctx, system+"\n只返回 JSON 对象，不要添加 Markdown、注释或前后说明。", input, budget, false)
		if err != nil {
			return err
		}
	}
	if err := json.Unmarshal([]byte(content), result, json.MatchCaseInsensitiveNames(true)); err != nil {
		return errInvalidAnswerJSON
	}
	return nil
}

func (m Inference) complete(ctx context.Context, system, input string, budget int, allowThinking bool) (string, error) {
	messages := []map[string]string{{"role": "system", "content": system}, {"role": "user", "content": input}}
	endpoint := "http://127.0.0.1:11434/api/chat"
	model := m.Model
	if model == "" {
		model = StudyModel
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
		return "", fmt.Errorf("模型 HTTP %d", res.StatusCode)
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
