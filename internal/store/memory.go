package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"stock-dojo/internal/knowledge"
)

// 长期记忆内容长度与数量约束常量。
const (
	maxMemoryContentRunes = 200 // 单条长期记忆的最大中文字符数
	maxListedMemories     = 30  // 单次加载注入上下文的最大长期记忆条数
)

// ListMemories 按最近更新时间倒序返回已保存的跨会话用户长期记忆。
func (s *Store) ListMemories(ctx context.Context) ([]knowledge.MemoryItem, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, category, content, updated_ns
		FROM user_memories
		ORDER BY updated_ns DESC, id
		LIMIT ?`, maxListedMemories)
	if err != nil {
		return nil, fmt.Errorf("查询用户长期记忆: %w", err)
	}
	defer rows.Close()

	items := []knowledge.MemoryItem{}
	for rows.Next() {
		var item knowledge.MemoryItem
		if err := rows.Scan(&item.ID, &item.Category, &item.Content, &item.UpdatedAt); err != nil {
			return nil, fmt.Errorf("读取用户长期记忆行: %w", err)
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("遍历用户长期记忆: %w", err)
	}
	return items, nil
}

// UpsertMemory 新增或更新一条跨会话用户长期记忆；未传 ID 时按分类与内容生成稳定去重 ID。
func (s *Store) UpsertMemory(ctx context.Context, item knowledge.MemoryItem) (knowledge.MemoryItem, error) {
	content := strings.Join(strings.Fields(strings.TrimSpace(item.Content)), " ")
	if content == "" || utf8.RuneCountInString(content) > maxMemoryContentRunes {
		return knowledge.MemoryItem{}, fmt.Errorf("长期记忆内容需为 1 到 %d 字", maxMemoryContentRunes)
	}
	category := normalizeMemoryCategory(item.Category)
	id := strings.TrimSpace(item.ID)
	if id == "" {
		sum := sha256.Sum256([]byte(category + ":" + content))
		id = "mem-" + hex.EncodeToString(sum[:6])
	}
	now := time.Now().UnixNano()
	if _, err := s.db.ExecContext(ctx, `
		INSERT INTO user_memories(id, category, content, updated_ns)
		VALUES(?,?,?,?)
		ON CONFLICT(id) DO UPDATE SET
			category=excluded.category,
			content=excluded.content,
			updated_ns=excluded.updated_ns`,
		id, category, content, now); err != nil {
		return knowledge.MemoryItem{}, fmt.Errorf("保存用户长期记忆: %w", err)
	}
	return knowledge.MemoryItem{
		ID:        id,
		Category:  category,
		Content:   content,
		UpdatedAt: now,
	}, nil
}

// DeleteMemory 按 ID 删除一条用户长期记忆；重复删除保持幂等。
func (s *Store) DeleteMemory(ctx context.Context, id string) error {
	id = strings.TrimSpace(id)
	if id == "" {
		return errors.New("记忆标识不能为空")
	}
	if _, err := s.db.ExecContext(ctx, "DELETE FROM user_memories WHERE id=?", id); err != nil {
		return fmt.Errorf("删除用户长期记忆: %w", err)
	}
	return nil
}

func normalizeMemoryCategory(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "style", "交易风格":
		return "style"
	case "watchlist", "关注标的":
		return "watchlist"
	case "discipline", "风控纪律":
		return "discipline"
	default:
		return "general"
	}
}
