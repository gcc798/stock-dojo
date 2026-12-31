package tsstore

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"
)

// GetLLMStats 汇总指定时间窗口内的 LLM 观测大盘 KPI。
func (s *Store) GetLLMStats(ctx context.Context, days int, masterID string) (LLMTraceStats, error) {
	out := LLMTraceStats{Days: days}
	if s == nil || s.db == nil {
		return out, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	var where []string
	var args []any
	if days > 0 {
		cutoff := cutoffNS(days)
		where = append(where, "created_ns >= ?")
		args = append(args, cutoff)
	}
	if strings.TrimSpace(masterID) != "" {
		where = append(where, "master_id = ?")
		args = append(args, strings.TrimSpace(masterID))
	}
	clause := ""
	if len(where) > 0 {
		clause = "WHERE " + strings.Join(where, " AND ")
	}

	query := fmt.Sprintf(`
		SELECT
			CAST(COUNT(*) AS BIGINT),
			CAST(COALESCE(SUM(CASE WHEN status = 'ok' THEN 1 ELSE 0 END), 0) AS BIGINT),
			CAST(COALESCE(SUM(CASE WHEN status != 'ok' THEN 1 ELSE 0 END), 0) AS BIGINT),
			CAST(COALESCE(SUM(total_tokens), 0) AS BIGINT),
			CAST(COALESCE(SUM(cache_hit_tokens), 0) AS BIGINT),
			CAST(COALESCE(SUM(cache_miss_tokens), 0) AS BIGINT),
			CAST(COALESCE(SUM(output_tokens), 0) AS BIGINT),
			COALESCE(SUM(est_cost_rmb), 0.0),
			COALESCE(AVG(CASE WHEN ttft_ms > 0 THEN ttft_ms ELSE NULL END), 0.0),
			COALESCE(AVG(total_ms), 0.0),
			CAST(COALESCE(SUM(tool_call_cnt), 0) AS BIGINT),
			CAST(COALESCE(SUM(CASE WHEN scene = 'chat' THEN 1 ELSE 0 END), 0) AS BIGINT),
			CAST(COUNT(DISTINCT CASE WHEN scene = 'chat' AND chat_id != '' THEN chat_id ELSE NULL END) AS BIGINT),
			CAST(COALESCE(SUM(CASE WHEN scene = 'radar_ai' THEN 1 ELSE 0 END), 0) AS BIGINT),
			CAST(COALESCE(SUM(CASE WHEN scene IN ('compact', 'extract') THEN 1 ELSE 0 END), 0) AS BIGINT)
		FROM llm_traces
		%s`, clause)

	if err := s.db.QueryRowContext(ctx, query, args...).Scan(
		&out.TotalTraces,
		&out.SuccessCount,
		&out.ErrorCount,
		&out.TotalTokens,
		&out.CacheHitTokens,
		&out.CacheMissTokens,
		&out.OutputTokens,
		&out.TotalCostRMB,
		&out.AvgTTFTMS,
		&out.AvgTotalMS,
		&out.TotalToolCalls,
		&out.ChatCount,
		&out.ChatSessionCnt,
		&out.RadarAICount,
		&out.AuxCount,
	); err != nil {
		return out, fmt.Errorf("查询 LLM 统计指标: %w", err)
	}

	if out.TotalTraces > 0 {
		out.SuccessRate = float64(out.SuccessCount) * 100 / float64(out.TotalTraces)
	}
	out.CacheHitRate = ComputeCacheHitRate(out.CacheHitTokens, out.CacheMissTokens)

	// 单独查询今日调用数与今日异常数，供左侧栏角标实时展示。
	todayStart := todayStartNS()
	todayWhere := "WHERE created_ns >= ?"
	todayArgs := []any{todayStart}
	if strings.TrimSpace(masterID) != "" {
		todayWhere += " AND master_id = ?"
		todayArgs = append(todayArgs, strings.TrimSpace(masterID))
	}
	_ = s.db.QueryRowContext(ctx, fmt.Sprintf(`
		SELECT
			CAST(COUNT(*) AS BIGINT),
			CAST(COALESCE(SUM(CASE WHEN status != 'ok' THEN 1 ELSE 0 END), 0) AS BIGINT)
		FROM llm_traces %s`, todayWhere), todayArgs...).Scan(&out.TodayTraces, &out.TodayErrors)

	return out, nil
}

// ListLLMChatSessions 按会话（chat_id）聚合对话 Agent 的连续多轮追踪，供观测台按会话浏览。
func (s *Store) ListLLMChatSessions(ctx context.Context, f LLMTraceFilter) ([]LLMChatSessionSummary, error) {
	if s == nil || s.db == nil {
		return []LLMChatSessionSummary{}, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	where := []string{"scene = 'chat'"}
	var args []any
	if f.Days > 0 {
		where = append(where, "created_ns >= ?")
		args = append(args, cutoffNS(f.Days))
	}
	if strings.TrimSpace(f.MasterID) != "" {
		where = append(where, "master_id = ?")
		args = append(args, strings.TrimSpace(f.MasterID))
	}
	if kw := strings.TrimSpace(f.Keyword); kw != "" {
		like := "%" + strings.ToLower(kw) + "%"
		where = append(where, "(LOWER(chat_title) LIKE ? OR LOWER(stock_code) LIKE ? OR LOWER(stock_name) LIKE ? OR LOWER(input_preview) LIKE ?)")
		args = append(args, like, like, like, like)
	}

	rows, err := s.db.QueryContext(ctx, fmt.Sprintf(`
		SELECT
			chat_id, chat_title, master_id, stock_code, stock_name, source_scene,
			skills_json, tools_json, tool_call_cnt, ttft_ms, total_ms,
			cache_hit_tokens, cache_miss_tokens, total_tokens, est_cost_rmb,
			status, rating, input_preview, started_at, created_ns
		FROM llm_traces
		WHERE %s
		ORDER BY created_ns DESC
		LIMIT 2000`, strings.Join(where, " AND ")), args...)
	if err != nil {
		return nil, fmt.Errorf("查询对话会话追踪: %w", err)
	}
	defer rows.Close()

	type agg struct {
		summary   LLMChatSessionSummary // 正在归并的会话追踪统计
		hitSum    int64                 // 累计命中的输入Token数
		missSum   int64                 // 累计未命中的输入Token数
		ttftSum   int64                 // 首个正文片段延迟总毫秒数
		ttftCnt   int64                 // 有首个正文延迟数据的调用数
		totalMSS  int64                 // 累计请求耗时毫秒数
		skillSeen map[string]struct{}   // 参与会话的技能去重集合
		toolSeen  map[string]struct{}   // 参与会话的工具去重集合
	}
	byChat := make(map[string]*agg)
	order := make([]string, 0)

	for rows.Next() {
		var (
			chatID, title, masterID, stockCode, stockName, sourceScene string
			skillsJSON, toolsJSON, status, inputPreview, startedAt     string
			toolCallCnt, cacheHit, cacheMiss, totalTokens, rating      int
			ttftMS, totalMS, createdNS                                 int64
			estCost                                                    float64
		)
		if err := rows.Scan(
			&chatID, &title, &masterID, &stockCode, &stockName, &sourceScene,
			&skillsJSON, &toolsJSON, &toolCallCnt, &ttftMS, &totalMS,
			&cacheHit, &cacheMiss, &totalTokens, &estCost,
			&status, &rating, &inputPreview, &startedAt, &createdNS,
		); err != nil {
			return nil, err
		}
		key := strings.TrimSpace(chatID)
		if key == "" {
			key = "adhoc-" + startedAt
		}
		item, ok := byChat[key]
		if !ok {
			item = &agg{
				summary: LLMChatSessionSummary{
					ChatID:       key,
					ChatTitle:    title,
					MasterID:     masterID,
					StockCode:    stockCode,
					StockName:    stockName,
					SourceScene:  sourceScene,
					LastAt:       startedAt,
					LastNS:       createdNS,
					LastQuestion: inputPreview,
				},
				skillSeen: make(map[string]struct{}),
				toolSeen:  make(map[string]struct{}),
			}
			byChat[key] = item
			order = append(order, key)
		}
		if item.summary.ChatTitle == "" && title != "" {
			item.summary.ChatTitle = title
		}
		if item.summary.StockCode == "" && stockCode != "" {
			item.summary.StockCode = stockCode
			item.summary.StockName = stockName
		}
		item.summary.TurnCount++
		if status != "ok" {
			item.summary.ErrorCount++
		}
		if rating < 0 {
			item.summary.DownCount++
		}
		item.summary.TotalTokens += int64(totalTokens)
		item.summary.TotalCostRMB += estCost
		item.summary.ToolCallCnt += toolCallCnt
		item.hitSum += int64(cacheHit)
		item.missSum += int64(cacheMiss)
		item.totalMSS += totalMS
		if ttftMS > 0 {
			item.ttftSum += ttftMS
			item.ttftCnt++
		}
		for _, sk := range unmarshalStringSlice(skillsJSON) {
			if _, exists := item.skillSeen[sk]; !exists {
				item.skillSeen[sk] = struct{}{}
				item.summary.Skills = append(item.summary.Skills, sk)
			}
		}
		for _, tl := range unmarshalStringSlice(toolsJSON) {
			if _, exists := item.toolSeen[tl]; !exists {
				item.toolSeen[tl] = struct{}{}
				item.summary.Tools = append(item.summary.Tools, tl)
			}
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	limit := f.Limit
	if limit <= 0 || limit > 200 {
		limit = 100
	}
	out := make([]LLMChatSessionSummary, 0, len(order))
	for _, key := range order {
		item := byChat[key]
		// 状态/差评过滤按会话是否包含对应轮次判断。
		if f.Status == "issue" && item.summary.ErrorCount == 0 {
			continue
		}
		if f.Rating == "down" && item.summary.DownCount == 0 {
			continue
		}
		item.summary.CacheHitRate = ComputeCacheHitRate(item.hitSum, item.missSum)
		if item.summary.TurnCount > 0 {
			item.summary.AvgTotalMS = float64(item.totalMSS) / float64(item.summary.TurnCount)
		}
		if item.ttftCnt > 0 {
			item.summary.AvgTTFTMS = float64(item.ttftSum) / float64(item.ttftCnt)
		}
		if item.summary.Skills == nil {
			item.summary.Skills = []string{}
		}
		if item.summary.Tools == nil {
			item.summary.Tools = []string{}
		}
		if item.summary.ChatTitle == "" {
			item.summary.ChatTitle = truncateUTF8Runes(item.summary.LastQuestion, 24)
		}
		out = append(out, item.summary)
		if len(out) >= limit {
			break
		}
	}
	return out, nil
}

// ListLLMTraces 查询指定条件下的 Trace 列表（支持按场景、会话 ID、状态、评分与关键词过滤）。
func (s *Store) ListLLMTraces(ctx context.Context, f LLMTraceFilter) ([]LLMTrace, error) {
	if s == nil || s.db == nil {
		return []LLMTrace{}, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	var where []string
	var args []any

	switch strings.TrimSpace(f.Scene) {
	case "aux":
		where = append(where, "scene IN ('compact', 'extract')")
	case "":
	default:
		where = append(where, "scene = ?")
		args = append(args, strings.TrimSpace(f.Scene))
	}
	if strings.TrimSpace(f.ChatID) != "" {
		where = append(where, "chat_id = ?")
		args = append(args, strings.TrimSpace(f.ChatID))
	}
	if strings.TrimSpace(f.MasterID) != "" {
		where = append(where, "master_id = ?")
		args = append(args, strings.TrimSpace(f.MasterID))
	}
	switch strings.TrimSpace(f.Status) {
	case "issue":
		where = append(where, "status != 'ok'")
	case "ok", "fallback", "error":
		where = append(where, "status = ?")
		args = append(args, strings.TrimSpace(f.Status))
	}
	switch strings.TrimSpace(f.Rating) {
	case "up":
		where = append(where, "rating > 0")
	case "down":
		where = append(where, "rating < 0")
	}
	if f.Days > 0 {
		where = append(where, "created_ns >= ?")
		args = append(args, cutoffNS(f.Days))
	}
	if kw := strings.TrimSpace(f.Keyword); kw != "" {
		like := "%" + strings.ToLower(kw) + "%"
		where = append(where, "(LOWER(chat_title) LIKE ? OR LOWER(stock_code) LIKE ? OR LOWER(stock_name) LIKE ? OR LOWER(input_preview) LIKE ? OR LOWER(output_preview) LIKE ?)")
		args = append(args, like, like, like, like, like)
	}

	clause := ""
	if len(where) > 0 {
		clause = "WHERE " + strings.Join(where, " AND ")
	}
	limit := f.Limit
	if limit <= 0 || limit > 300 {
		limit = 100
	}
	// 会话内按时间正序（第 1 轮 → 第 N 轮），其余列表按最新倒序。
	orderSQL := "ORDER BY created_ns DESC"
	if strings.TrimSpace(f.ChatID) != "" {
		orderSQL = "ORDER BY created_ns ASC"
	}

	query := fmt.Sprintf(`
		SELECT
			trace_id, req_id, scene, master_id, chat_id, chat_title, stock_code, stock_name, source_scene,
			provider, model, thinking, skills_json, tools_json, llm_step_cnt, tool_call_cnt,
			ttft_ms, total_ms, cache_hit_tokens, cache_miss_tokens, output_tokens, total_tokens,
			est_cost_rmb, status, error_msg, input_preview, output_preview, rating, review_note, started_at, created_ns
		FROM llm_traces
		%s
		%s
		LIMIT %d`, clause, orderSQL, limit)

	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("查询 LLM Trace 列表: %w", err)
	}
	defer rows.Close()

	out := make([]LLMTrace, 0)
	for rows.Next() {
		item, err := scanTraceRow(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

// GetLLMTraceDetail 获取单条 Trace 及其按 seq 排序的全部步骤明细。
func (s *Store) GetLLMTraceDetail(ctx context.Context, traceID string) (LLMTraceDetail, bool, error) {
	var detail LLMTraceDetail
	if s == nil || s.db == nil || strings.TrimSpace(traceID) == "" {
		return detail, false, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	row := s.db.QueryRowContext(ctx, `
		SELECT
			trace_id, req_id, scene, master_id, chat_id, chat_title, stock_code, stock_name, source_scene,
			provider, model, thinking, skills_json, tools_json, llm_step_cnt, tool_call_cnt,
			ttft_ms, total_ms, cache_hit_tokens, cache_miss_tokens, output_tokens, total_tokens,
			est_cost_rmb, status, error_msg, input_preview, output_preview, rating, review_note, started_at, created_ns
		FROM llm_traces
		WHERE trace_id = ?
		LIMIT 1`, strings.TrimSpace(traceID))

	trace, err := scanTraceSingle(row)
	if err == sql.ErrNoRows {
		return detail, false, nil
	}
	if err != nil {
		return detail, false, fmt.Errorf("查询 Trace 详情: %w", err)
	}

	obsRows, err := s.db.QueryContext(ctx, `
		SELECT
			obs_id, trace_id, seq, kind, name, model, thinking,
			started_offset_ms, duration_ms, ttft_ms,
			cache_hit_tokens, cache_miss_tokens, output_tokens,
			finish_reason, status, error_msg, input_text, reasoning_text, output_text, truncated
		FROM llm_observations
		WHERE trace_id = ?
		ORDER BY seq ASC`, trace.TraceID)
	if err != nil {
		return detail, false, fmt.Errorf("查询 Trace 步骤明细: %w", err)
	}
	defer obsRows.Close()

	observations := make([]LLMObservation, 0)
	for obsRows.Next() {
		var ob LLMObservation
		if err := obsRows.Scan(
			&ob.ObsID, &ob.TraceID, &ob.Seq, &ob.Kind, &ob.Name, &ob.Model, &ob.Thinking,
			&ob.StartedOffsetMS, &ob.DurationMS, &ob.TTFTMS,
			&ob.CacheHitTokens, &ob.CacheMissTokens, &ob.OutputTokens,
			&ob.FinishReason, &ob.Status, &ob.ErrorMsg, &ob.InputText, &ob.ReasoningText, &ob.OutputText, &ob.Truncated,
		); err != nil {
			return detail, false, err
		}
		observations = append(observations, ob)
	}
	if err := obsRows.Err(); err != nil {
		return detail, false, err
	}

	detail.Trace = trace
	detail.Observations = observations
	return detail, true, nil
}

type rowScanner interface {
	Scan(dest ...any) error
}

func scanTraceRow(r rowScanner) (LLMTrace, error) {
	var t LLMTrace
	var skillsJSON, toolsJSON string
	err := r.Scan(
		&t.TraceID, &t.ReqID, &t.Scene, &t.MasterID, &t.ChatID, &t.ChatTitle, &t.StockCode, &t.StockName, &t.SourceScene,
		&t.Provider, &t.Model, &t.Thinking, &skillsJSON, &toolsJSON, &t.LLMStepCnt, &t.ToolCallCnt,
		&t.TTFTMS, &t.TotalMS, &t.CacheHitTokens, &t.CacheMissTokens, &t.OutputTokens, &t.TotalTokens,
		&t.EstCostRMB, &t.Status, &t.ErrorMsg, &t.InputPreview, &t.OutputPreview, &t.Rating, &t.ReviewNote, &t.StartedAt, &t.CreatedNS,
	)
	if err != nil {
		return t, err
	}
	t.Skills = unmarshalStringSlice(skillsJSON)
	t.Tools = unmarshalStringSlice(toolsJSON)
	t.CacheHitRate = ComputeCacheHitRate(int64(t.CacheHitTokens), int64(t.CacheMissTokens))
	return t, nil
}

func scanTraceSingle(r *sql.Row) (LLMTrace, error) {
	return scanTraceRow(r)
}

func shanghaiLoc() *time.Location {
	loc, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		return time.FixedZone("CST", 8*3600)
	}
	return loc
}

func todayStartNS() int64 {
	now := time.Now().In(shanghaiLoc())
	return time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location()).UnixNano()
}

func cutoffNS(days int) int64 {
	if days <= 1 {
		return todayStartNS()
	}
	return time.Now().AddDate(0, 0, -(days - 1)).UnixNano()
}
