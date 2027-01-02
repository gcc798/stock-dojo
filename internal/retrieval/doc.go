// Package retrieval 负责多大师知识库的混合检索（SQLite FTS5 关键词 + 本机 Jina 语义向量编码）、
// 倒数排名融合（RRF）、跨来源多样性去重与邻段补齐。
//
// 本包专注知识检索与证据截断，不包含大模型推理客户端（见 internal/llm）。
package retrieval
