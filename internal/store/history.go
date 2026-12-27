package store

import (
	"context"
	"encoding/json"
	"gpjjv2/internal/lesson"
	"time"
)

// Save 保存用户明确选择的学习对话，不接收独立快照表单。
func (s *Store) Save(ctx context.Context, chat lesson.Chat) error {
	data, err := json.Marshal(chat.Turns)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO study_history VALUES (?,?,?) ON CONFLICT(id) DO UPDATE SET turns=excluded.turns,updated_ns=excluded.updated_ns`, chat.ID, string(data), time.Now().UnixNano())
	return err
}

// History 按最后保存时间倒序读取会话。
func (s *Store) History(ctx context.Context) ([]lesson.Chat, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT id,turns FROM study_history ORDER BY updated_ns DESC,id")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []lesson.Chat{}
	for rows.Next() {
		var c lesson.Chat
		var raw string
		if err = rows.Scan(&c.ID, &raw); err != nil {
			return nil, err
		}
		if err = json.Unmarshal([]byte(raw), &c.Turns); err != nil {
			return nil, err
		}
		result = append(result, c)
	}
	return result, rows.Err()
}

// Remove 仅删除指定历史会话，重复操作保持幂等。
func (s *Store) Remove(ctx context.Context, id string) error {
	_, err := s.db.ExecContext(ctx, "DELETE FROM study_history WHERE id=?", id)
	return err
}
