package tsstore

import (
	"context"
	json "encoding/json/v2"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

// MaxObservationBytes 限制单条观测节点原文（Prompt / Reasoning / Tool 输出）的最大字节数，避免极端文本撑爆库体积。
const MaxObservationBytes = 64 * 1024

// LLMTrace 记录一次完整的顶层大模型调用链路（一次对话提问、一次大师重评、一次长会话压缩或一次原文摘录）。
type LLMTrace struct {
	TraceID         string   `json:"trace_id"`          // 唯一追踪 ID
	ReqID           string   `json:"req_id"`            // 关联 HTTP 请求 ID
	Scene           string   `json:"scene"`             // 场景：chat / radar_ai / pool_ai / compact / extract
	MasterID        string   `json:"master_id"`         // 大师标识
	ChatID          string   `json:"chat_id"`           // 关联会话 ID（对话类场景）
	ChatTitle       string   `json:"chat_title"`        // 会话标题或看板批次标题
	StockCode       string   `json:"stock_code"`        // 关联 6 位标的（可选）
	StockName       string   `json:"stock_name"`        // 关联标的名称（可选）
	SourceScene     string   `json:"source_scene"`      // 来源场景（radar_card / direct / auto_refresh 等）
	Provider        string   `json:"provider"`          // 推理供应商（deepseek / ollama）
	Model           string   `json:"model"`             // 模型名称
	Thinking        bool     `json:"thinking"`          // 是否开启思考模式
	Skills          []string `json:"skills"`            // 命中的 Skill ID 列表
	Tools           []string `json:"tools"`             // 实际调用的 Tool 名称列表（去重有序）
	LLMStepCnt      int      `json:"llm_step_cnt"`      // 大模型推理步数
	ToolCallCnt     int      `json:"tool_call_cnt"`     // 工具调用总次数
	TTFTMS          int64    `json:"ttft_ms"`           // 首字延迟（毫秒）
	TotalMS         int64    `json:"total_ms"`          // 总耗时（毫秒）
	CacheHitTokens  int      `json:"cache_hit_tokens"`  // 命中前缀缓存输入 Token
	CacheMissTokens int      `json:"cache_miss_tokens"` // 未命中缓存输入 Token
	OutputTokens    int      `json:"output_tokens"`     // 输出 Token
	TotalTokens     int      `json:"total_tokens"`      // 总 Token（三者之和）
	CacheHitRate    float64  `json:"cache_hit_rate"`    // 前缀缓存命中率（0~100%）
	EstCostRMB      float64  `json:"est_cost_rmb"`      // 估算费用（人民币元）
	Status          string   `json:"status"`            // 执行状态：ok / fallback / error
	ErrorMsg        string   `json:"error_msg"`         // 错误或降级原因
	InputPreview    string   `json:"input_preview"`     // 输入摘要
	OutputPreview   string   `json:"output_preview"`    // 输出摘要
	Rating          int      `json:"rating"`            // 人工复盘打分：1(赞) / 0(未评) / -1(踩)
	ReviewNote      string   `json:"review_note"`       // 人工复盘备忘
	StartedAt       string   `json:"started_at"`        // 开始时间（YYYY-MM-DD HH:MM:SS）
	CreatedNS       int64    `json:"created_ns"`        // 纳秒时间戳
}

// LLMObservation 记录单次 Trace 内部的一个执行节点（上下文注入、知识库检索、单步 LLM 推理或单次 Tool 调用）。
type LLMObservation struct {
	ObsID           string `json:"obs_id"`            // 节点唯一 ID
	TraceID         string `json:"trace_id"`          // 归属 Trace ID
	Seq             int    `json:"seq"`               // 顺序号（从 1 开始）
	Kind            string `json:"kind"`              // 节点类型：context / knowledge / llm / tool
	Name            string `json:"name"`              // 节点名称
	Model           string `json:"model"`             // 模型名（仅 llm 节点）
	Thinking        bool   `json:"thinking"`          // 是否开启思考（仅 llm 节点）
	StartedOffsetMS int64  `json:"started_offset_ms"` // 相对 Trace 开始偏移毫秒数
	DurationMS      int64  `json:"duration_ms"`       // 本节点耗时（毫秒）
	TTFTMS          int64  `json:"ttft_ms"`           // 本节点首字延迟（毫秒）
	CacheHitTokens  int    `json:"cache_hit_tokens"`  // 本节点缓存命中 Token
	CacheMissTokens int    `json:"cache_miss_tokens"` // 本节点未命中 Token
	OutputTokens    int    `json:"output_tokens"`     // 本节点输出 Token
	FinishReason    string `json:"finish_reason"`     // 模型结束原因
	Status          string `json:"status"`            // 状态：ok / error
	ErrorMsg        string `json:"error_msg"`         // 错误信息
	InputText       string `json:"input_text"`        // 完整输入内容（Prompt / Tool 入参）
	ReasoningText   string `json:"reasoning_text"`    // 模型思考链文本
	OutputText      string `json:"output_text"`       // 完整输出内容（回复 / Tool 结果）
	Truncated       bool   `json:"truncated"`         // 是否发生超长截断
}

// LLMTraceDetail 封装单条 Trace 及其按序排列的全部步骤明细。
type LLMTraceDetail struct {
	Trace        LLMTrace         `json:"trace"`        // 顶层追踪记录
	Observations []LLMObservation `json:"observations"` // 步骤时间轴明细
}

// LLMChatSessionSummary 按会话（chat_id）聚合对话 Agent 的连续多轮统计，供观测台左侧会话列表使用。
type LLMChatSessionSummary struct {
	ChatID       string   `json:"chat_id"`        // 会话 ID
	ChatTitle    string   `json:"chat_title"`     // 会话标题
	MasterID     string   `json:"master_id"`      // 大师 ID
	StockCode    string   `json:"stock_code"`     // 关联标的（可选）
	StockName    string   `json:"stock_name"`     // 关联标的名称（可选）
	SourceScene  string   `json:"source_scene"`   // 来源场景
	TurnCount    int      `json:"turn_count"`     // 对话轮次数
	ErrorCount   int      `json:"error_count"`    // 失败或降级轮次数
	DownCount    int      `json:"down_count"`     // 标记 👎 的轮次数
	TotalTokens  int64    `json:"total_tokens"`   // 累计总 Token
	CacheHitRate float64  `json:"cache_hit_rate"` // 累计前缀缓存命中率（%）
	TotalCostRMB float64  `json:"total_cost_rmb"` // 累计估算费用（元）
	AvgTTFTMS    float64  `json:"avg_ttft_ms"`    // 平均首字延迟（毫秒）
	AvgTotalMS   float64  `json:"avg_total_ms"`   // 平均总耗时（毫秒）
	ToolCallCnt  int      `json:"tool_call_cnt"`  // 累计工具调用次数
	Skills       []string `json:"skills"`         // 该会话命中过的 Skill 汇总
	Tools        []string `json:"tools"`          // 该会话调用过的 Tool 汇总
	LastAt       string   `json:"last_at"`        // 最近一轮时间
	LastNS       int64    `json:"last_ns"`        // 最近一轮纳秒时间戳
	LastQuestion string   `json:"last_question"`  // 最近一轮提问摘要
}

// LLMTraceStats 汇总指定时间窗口内的 LLM 观测大盘 KPI。
type LLMTraceStats struct {
	Days            int     `json:"days"`              // 统计窗口天数（0 表示全部）
	TotalTraces     int64   `json:"total_traces"`      // 总调用次数
	TodayTraces     int64   `json:"today_traces"`      // 今日调用次数（供侧边栏角标展示）
	TodayErrors     int64   `json:"today_errors"`      // 今日异常/降级次数
	SuccessCount    int64   `json:"success_count"`     // 成功次数
	ErrorCount      int64   `json:"error_count"`       // 失败或降级次数
	SuccessRate     float64 `json:"success_rate"`      // 成功率（%）
	TotalTokens     int64   `json:"total_tokens"`      // 总 Token 消耗
	CacheHitTokens  int64   `json:"cache_hit_tokens"`  // 缓存命中输入 Token
	CacheMissTokens int64   `json:"cache_miss_tokens"` // 缓存未命中输入 Token
	OutputTokens    int64   `json:"output_tokens"`     // 输出 Token
	CacheHitRate    float64 `json:"cache_hit_rate"`    // 前缀缓存命中率（%）
	TotalCostRMB    float64 `json:"total_cost_rmb"`    // 估算总费用（元）
	AvgTTFTMS       float64 `json:"avg_ttft_ms"`       // 平均首字延迟（仅统计 >0 的流式调用）
	AvgTotalMS      float64 `json:"avg_total_ms"`      // 平均总耗时（毫秒）
	TotalToolCalls  int64   `json:"total_tool_calls"`  // 工具调用总次数
	ChatCount       int64   `json:"chat_count"`        // 对话 Agent 轮次数
	ChatSessionCnt  int64   `json:"chat_session_cnt"`  // 对话 Agent 会话数
	RadarAICount    int64   `json:"radar_ai_count"`    // 大师重评次数
	PoolAICount     int64   `json:"pool_ai_count"`     // 三日票池形态复核次数
	AuxCount        int64   `json:"aux_count"`         // 后台辅助次数（compact + extract）
}

// LLMTraceFilter 定义观测列表与会话列表的通用过滤条件。
type LLMTraceFilter struct {
	Scene    string // chat / radar_ai / aux / compact / extract / ""
	ChatID   string // 指定会话 ID
	MasterID string // 指定大师 ID
	Status   string // ok / fallback / error / issue(非ok) / ""
	Rating   string // up(1) / down(-1) / ""
	Keyword  string // 模糊搜索标题、代码、名称或输入摘要
	Days     int    // 近 N 天（<=0 表示全部）
	Limit    int    // 返回条数上限
	Offset   int    // 分页偏移量（>=0）
}

// EstimateLLMCostRMB 根据供应商与 Token 账单估算单次调用人民币成本（元）。
func EstimateLLMCostRMB(provider, model string, cacheHit, cacheMiss, output int) float64 {
	if strings.EqualFold(strings.TrimSpace(provider), "ollama") || strings.TrimSpace(provider) == "" {
		return 0
	}
	// DeepSeek 官方 API 公开阶梯估算：缓存命中 0.2 元/百万、未命中 2.0 元/百万、输出 3.0 元/百万。
	hitCost := float64(max(0, cacheHit)) * 0.2 / 1_000_000
	missCost := float64(max(0, cacheMiss)) * 2.0 / 1_000_000
	outCost := float64(max(0, output)) * 3.0 / 1_000_000
	return hitCost + missCost + outCost
}

// ComputeCacheHitRate 计算前缀缓存命中率（0~100%）。
func ComputeCacheHitRate(cacheHit, cacheMiss int64) float64 {
	totalIn := cacheHit + cacheMiss
	if totalIn <= 0 {
		return 0
	}
	return float64(cacheHit) * 100 / float64(totalIn)
}

// SaveLLMTrace 在单个事务内写入一条顶层 Trace 及其全部步骤节点。
func (s *Store) SaveLLMTrace(ctx context.Context, trace LLMTrace, observations []LLMObservation) error {
	if s == nil || s.db == nil || strings.TrimSpace(trace.TraceID) == "" {
		return nil
	}
	if trace.CreatedNS <= 0 {
		trace.CreatedNS = time.Now().UnixNano()
	}
	if trace.StartedAt == "" {
		trace.StartedAt = time.Unix(0, trace.CreatedNS).In(shanghaiLoc()).Format("2006-01-02 15:04:05")
	}
	if trace.TotalTokens <= 0 {
		trace.TotalTokens = trace.CacheHitTokens + trace.CacheMissTokens + trace.OutputTokens
	}
	if trace.EstCostRMB <= 0 && trace.TotalTokens > 0 {
		trace.EstCostRMB = EstimateLLMCostRMB(trace.Provider, trace.Model, trace.CacheHitTokens, trace.CacheMissTokens, trace.OutputTokens)
	}
	if trace.Status == "" {
		trace.Status = "ok"
	}
	skillsJSON := marshalStringSlice(trace.Skills)
	toolsJSON := marshalStringSlice(trace.Tools)

	s.mu.Lock()
	defer s.mu.Unlock()

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	if _, err := tx.ExecContext(ctx, `
		INSERT INTO llm_traces(
			trace_id, req_id, scene, master_id, chat_id, chat_title, stock_code, stock_name, source_scene,
			provider, model, thinking, skills_json, tools_json, llm_step_cnt, tool_call_cnt,
			ttft_ms, total_ms, cache_hit_tokens, cache_miss_tokens, output_tokens, total_tokens,
			est_cost_rmb, status, error_msg, input_preview, output_preview, rating, review_note, started_at, created_ns
		) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		trace.TraceID, trace.ReqID, trace.Scene, trace.MasterID, trace.ChatID, trace.ChatTitle,
		trace.StockCode, trace.StockName, trace.SourceScene,
		trace.Provider, trace.Model, trace.Thinking, skillsJSON, toolsJSON, trace.LLMStepCnt, trace.ToolCallCnt,
		trace.TTFTMS, trace.TotalMS, trace.CacheHitTokens, trace.CacheMissTokens, trace.OutputTokens, trace.TotalTokens,
		trace.EstCostRMB, trace.Status, trace.ErrorMsg,
		truncateUTF8Runes(trace.InputPreview, 240), truncateUTF8Runes(trace.OutputPreview, 280),
		trace.Rating, trace.ReviewNote, trace.StartedAt, trace.CreatedNS,
	); err != nil {
		return fmt.Errorf("写入 llm_traces: %w", err)
	}

	if len(observations) > 0 {
		stmt, err := tx.PrepareContext(ctx, `
			INSERT INTO llm_observations(
				obs_id, trace_id, seq, kind, name, model, thinking,
				started_offset_ms, duration_ms, ttft_ms,
				cache_hit_tokens, cache_miss_tokens, output_tokens,
				finish_reason, status, error_msg, input_text, reasoning_text, output_text, truncated
			) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`)
		if err != nil {
			return fmt.Errorf("预编译 llm_observations 写入: %w", err)
		}
		defer stmt.Close()

		for i, ob := range observations {
			obsID := ob.ObsID
			if obsID == "" {
				obsID = fmt.Sprintf("%s-ob-%d", trace.TraceID, i+1)
			}
			seq := ob.Seq
			if seq <= 0 {
				seq = i + 1
			}
			status := ob.Status
			if status == "" {
				status = "ok"
			}
			inText, t1 := truncateUTF8Bytes(ob.InputText, MaxObservationBytes)
			reasonText, t2 := truncateUTF8Bytes(ob.ReasoningText, MaxObservationBytes)
			outText, t3 := truncateUTF8Bytes(ob.OutputText, MaxObservationBytes)
			truncated := ob.Truncated || t1 || t2 || t3

			if _, err := stmt.ExecContext(ctx,
				obsID, trace.TraceID, seq, ob.Kind, ob.Name, ob.Model, ob.Thinking,
				ob.StartedOffsetMS, ob.DurationMS, ob.TTFTMS,
				ob.CacheHitTokens, ob.CacheMissTokens, ob.OutputTokens,
				ob.FinishReason, status, ob.ErrorMsg, inText, reasonText, outText, truncated,
			); err != nil {
				return fmt.Errorf("写入 llm_observations: %w", err)
			}
		}
	}

	return tx.Commit()
}

// SaveLLMTraceAsync 在独立协程中旁路写入追踪数据，避免阻塞对话流式输出与大师重评主链路。
func (s *Store) SaveLLMTraceAsync(trace LLMTrace, observations []LLMObservation) {
	if s == nil || s.db == nil || strings.TrimSpace(trace.TraceID) == "" {
		return
	}
	done, ok := s.traceWrites.Begin()
	if !ok {
		return
	}
	go func() {
		defer done()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := s.SaveLLMTrace(ctx, trace, observations); err != nil {
			slog.Warn("LLM 追踪落库失败", "trace_id", trace.TraceID, "scene", trace.Scene, "error", err)
		}
	}()
}

func marshalStringSlice(items []string) string {
	cleaned := make([]string, 0, len(items))
	for _, it := range items {
		it = strings.TrimSpace(it)
		if it != "" && !slices.Contains(cleaned, it) {
			cleaned = append(cleaned, it)
		}
	}
	raw, err := json.Marshal(cleaned)
	if err != nil {
		return "[]"
	}
	return string(raw)
}

func unmarshalStringSlice(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return []string{}
	}
	var out []string
	if err := json.Unmarshal([]byte(raw), &out); err != nil || out == nil {
		return []string{}
	}
	return out
}

func truncateUTF8Bytes(s string, maxBytes int) (string, bool) {
	if len(s) <= maxBytes {
		return s, false
	}
	cut := maxBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + "\n...（已截断，超过 64KiB）", true
}

func truncateUTF8Runes(s string, maxRunes int) string {
	s = strings.TrimSpace(s)
	if maxRunes <= 0 || utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	runes := []rune(s)
	return string(runes[:maxRunes]) + "…"
}
