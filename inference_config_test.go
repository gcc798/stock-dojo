package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestInferenceConfigFileAndEnvOverrides(t *testing.T) {
	file := filepath.Join(t.TempDir(), ".env")
	t.Setenv("INFERENCE_PROVIDER", "deepseek")
	t.Setenv("DEEPSEEK_API_KEY", "test-key")
	t.Setenv("DEEPSEEK_MODEL", "deepseek-v4-pro")
	if err := os.WriteFile(file, []byte("INFERENCE_PROVIDER=ollama\nDEEPSEEK_THINKING='true'\n"), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := inferenceConfig(file)
	if err != nil || cfg.Provider != "deepseek" || cfg.Model != "deepseek-v4-pro" || !cfg.Thinking {
		t.Fatalf("配置覆盖或思考开关无效，错误 %v", err)
	}
	t.Setenv("DEEPSEEK_API_KEY", "")
	if _, err := inferenceConfig(file); err == nil {
		t.Fatal("接受了空的 DeepSeek 密钥")
	}
}
