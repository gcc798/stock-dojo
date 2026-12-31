package retrieval

import (
	"bytes"
	"context"
	json "encoding/json/v2"
	"net/http"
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

const (
	// deepSeekEndpoint DeepSeek结构化与流式推理地址
	deepSeekEndpoint = "https://api.deepseek.com/chat/completions"
	// ollamaEndpoint 本机Ollama推理地址
	ollamaEndpoint = "http://127.0.0.1:11434/api/chat"
)

var inferenceHTTP = &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error {
	return http.ErrUseLastResponse
}}

// SetHTTPClientForTest 允许跨包单元测试注入自定义 HTTP Transport，并返回恢复函数。
func SetHTTPClientForTest(client *http.Client) func() {
	prev := inferenceHTTP
	inferenceHTTP = client
	return func() { inferenceHTTP = prev }
}

// postInference 统一发送模型请求。响应状态、读取方式和响应体生命周期由各推理入口负责。
func (m Inference) postInference(ctx context.Context, endpoint string, payload map[string]any) (*http.Response, error) {
	raw, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if m.Provider == "deepseek" {
		req.Header.Set("Authorization", "Bearer "+m.APIKey)
	}
	return inferenceHTTP.Do(req)
}
