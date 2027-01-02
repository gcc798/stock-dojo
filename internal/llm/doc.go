// Package llm 封装大模型推理客户端与协议适配，支持 DeepSeek（原生流式 Tool Calling、
// 思考链与前缀缓存统计）与本地 Ollama，以及流式文本、结构化 JSON、追问检索词改写与离线降级。
//
// 本包不负责知识库全文/向量检索（见 internal/retrieval），仅提供无状态推理调用能力。
package llm
