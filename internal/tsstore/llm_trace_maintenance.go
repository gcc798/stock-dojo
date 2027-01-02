package tsstore

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"
)

// UpdateLLMTraceFeedback 更新单条 Trace 的人工复盘评分与备忘文本；目标不存在时返回 sql.ErrNoRows。
func (s *Store) UpdateLLMTraceFeedback(ctx context.Context, traceID string, rating int, note string) error {
	id := strings.TrimSpace(traceID)
	if s == nil || s.db == nil || id == "" {
		return sql.ErrNoRows
	}
	if rating > 1 {
		rating = 1
	} else if rating < -1 {
		rating = -1
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	res, err := s.db.ExecContext(ctx,
		"UPDATE llm_traces SET rating = ?, review_note = ? WHERE trace_id = ?",
		rating, strings.TrimSpace(note), id,
	)
	if err != nil {
		return err
	}
	if affected, err := res.RowsAffected(); err == nil && affected == 0 {
		return sql.ErrNoRows
	}
	return nil
}

// CleanupLLMTraces 手动清理历史追踪记录（不自动触发）；olderThanDays <= 0 表示清理匹配场景的全部数据。
func (s *Store) CleanupLLMTraces(ctx context.Context, olderThanDays int, scene string) (int64, error) {
	if s == nil || s.db == nil {
		return 0, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	var where []string
	var args []any
	if olderThanDays > 0 {
		cutoff := time.Now().AddDate(0, 0, -olderThanDays).UnixNano()
		where = append(where, "created_ns < ?")
		args = append(args, cutoff)
	}
	switch strings.TrimSpace(scene) {
	case "aux":
		where = append(where, "scene IN ('compact', 'extract')")
	case "":
	default:
		where = append(where, "scene = ?")
		args = append(args, strings.TrimSpace(scene))
	}

	clause := ""
	if len(where) > 0 {
		clause = "WHERE " + strings.Join(where, " AND ")
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()

	// 先删关联步骤明细，再删顶层 Trace，避免残留孤立节点。
	if _, err := tx.ExecContext(ctx, fmt.Sprintf(`
		DELETE FROM llm_observations
		WHERE trace_id IN (SELECT trace_id FROM llm_traces %s)`, clause), args...); err != nil {
		return 0, fmt.Errorf("清理 llm_observations: %w", err)
	}
	res, err := tx.ExecContext(ctx, fmt.Sprintf("DELETE FROM llm_traces %s", clause), args...)
	if err != nil {
		return 0, fmt.Errorf("清理 llm_traces: %w", err)
	}
	affected, _ := res.RowsAffected()
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return affected, nil
}
