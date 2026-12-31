package main

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"

	"stock-dojo/internal/retrieval"
)

// marketEnvConfig 保存行情客户端从 .env 或进程环境变量加载的外部接口配置。
type marketEnvConfig struct {
	Provider    string // 行情源模式：auto / fuyao / free
	FuyaoAPIKey string // 同花顺扶摇 API Key（仅内存持有，严禁写入日志或返回前端）
}

// loadDotEnv 解析本机 .env 键值对，并返回带环境变量优先级的读取函数。
func loadDotEnv(path string) (func(name, fallback string) string, error) {
	values := map[string]string{}
	raw, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	for line := range strings.SplitSeq(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		name, value, ok := strings.Cut(line, "=")
		if !ok || strings.TrimSpace(name) == "" {
			return nil, errors.New(".env 需要使用 KEY=VALUE 格式")
		}
		value = strings.TrimSpace(value)
		if strings.HasPrefix(value, "\"") {
			value, err = strconv.Unquote(value)
			if err != nil {
				return nil, errors.New(".env 双引号值格式无效")
			}
		} else if strings.HasPrefix(value, "'") {
			if len(value) < 2 || !strings.HasSuffix(value, "'") {
				return nil, errors.New(".env 单引号值格式无效")
			}
			value = value[1 : len(value)-1]
		}
		values[strings.TrimSpace(name)] = value
	}
	return func(name, fallback string) string {
		if value, ok := os.LookupEnv(name); ok {
			return strings.TrimSpace(value)
		}
		if value, ok := values[name]; ok {
			return value
		}
		return fallback
	}, nil
}

// marketConfig 读取本机 .env 中的行情源与同花顺扶摇密钥配置。
func marketConfig(path string) (marketEnvConfig, error) {
	get, err := loadDotEnv(path)
	if err != nil {
		return marketEnvConfig{}, err
	}
	provider := strings.ToLower(get("MARKET_PROVIDER", "auto"))
	key := get("FUYAO_API_KEY", "")
	if key == "" {
		key = get("HITHINK_FINANCE_API_KEY", "")
	}
	return marketEnvConfig{
		Provider:    provider,
		FuyaoAPIKey: key,
	}, nil
}

// inferenceConfig 读取本机 .env；显式进程环境覆盖文件。
func inferenceConfig(path string) (retrieval.Inference, error) {
	get, err := loadDotEnv(path)
	if err != nil {
		return retrieval.Inference{}, err
	}
	switch provider := get("INFERENCE_PROVIDER", "ollama"); provider {
	case "ollama":
		return retrieval.Inference{Provider: provider, Model: get("OLLAMA_MODEL", retrieval.DefaultLocalModel)}, nil
	case "deepseek":
		key := get("DEEPSEEK_API_KEY", "")
		if key == "" {
			return retrieval.Inference{}, errors.New("DeepSeek 需要 DEEPSEEK_API_KEY")
		}
		thinking, err := strconv.ParseBool(get("DEEPSEEK_THINKING", "false"))
		if err != nil {
			return retrieval.Inference{}, errors.New("DEEPSEEK_THINKING 需要 true 或 false")
		}
		model := get("DEEPSEEK_MODEL", "deepseek-flash")
		if model == "" {
			return retrieval.Inference{}, errors.New("DEEPSEEK_MODEL 不能为空")
		}
		return retrieval.Inference{Provider: provider, Model: model, APIKey: key, Thinking: thinking}, nil
	default:
		return retrieval.Inference{}, fmt.Errorf("INFERENCE_PROVIDER 需为 ollama 或 deepseek")
	}
}
