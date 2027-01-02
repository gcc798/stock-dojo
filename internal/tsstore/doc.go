// Package tsstore 封装本地 DuckDB 分析型时序存储，保存当日有效分时曲线、
// 外围行情样本、每轮看板大盘与候选快照、第三方接口耗时指标、
// 两层 LLM 调用追踪（llm_traces / llm_observations），以及决策信号与后验绩效表。
package tsstore
