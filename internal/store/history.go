package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"stock-dojo/internal/knowledge"
)

// defaultChatTitle 由首轮问题生成简洁可读的会话标题。
func defaultChatTitle(question string) string {
	cleaned := strings.Join(strings.Fields(strings.TrimSpace(question)), " ")
	runes := []rune(cleaned)
	if len(runes) == 0 {
		return "新对话"
	}
	if len(runes) > 32 {
		return string(runes[:32]) + "…"
	}
	return string(runes)
}

// migrateLegacyHistory 将旧版 study_history 表中尚未迁移的会话平滑导入新表，确保历史记录零丢失。
func (s *Store) migrateLegacyHistory(ctx context.Context) error {
	rows, err := s.db.QueryContext(ctx, `
		SELECT h.id, h.turns, h.updated_ns
		FROM study_history h
		LEFT JOIN chat_sessions c ON c.id = h.id
		WHERE c.id IS NULL`)
	if err != nil {
		return err
	}
	type legacyRow struct {
		id        string // 旧会话的稳定标识
		raw       string // 尚未转换的历史问答JSON
		updatedNS int64  // 旧会话最后更新时间，单位Unix纳秒
	}
	var legacy []legacyRow
	for rows.Next() {
		var item legacyRow
		if err := rows.Scan(&item.id, &item.raw, &item.updatedNS); err != nil {
			rows.Close()
			return err
		}
		legacy = append(legacy, item)
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, item := range legacy {
		var turns []knowledge.Turn
		if err := json.Unmarshal([]byte(item.raw), &turns); err != nil || len(turns) == 0 {
			continue
		}
		if err := s.saveWithTimestamps(ctx, knowledge.Chat{
			ID:        item.id,
			Title:     defaultChatTitle(turns[0].Question),
			CreatedAt: item.updatedNS,
			UpdatedAt: item.updatedNS,
			Turns:     turns,
		}); err != nil {
			return fmt.Errorf("迁移旧版会话 %s: %w", item.id, err)
		}
	}
	return nil
}

// Save 在单个事务中完整保存或覆盖指定会话及其全部轮次。
func (s *Store) Save(ctx context.Context, chat knowledge.Chat) error {
	now := time.Now().UnixNano()
	if chat.UpdatedAt <= 0 {
		chat.UpdatedAt = now
	}
	if chat.CreatedAt <= 0 {
		chat.CreatedAt = chat.UpdatedAt
	}
	return s.saveWithTimestamps(ctx, chat)
}

// resolveSessionTitle 根据业务元数据或首轮提问生成可读标题；来自实战看板的股票会话优先使用“股票简称/代码-实战”规则。
func resolveSessionTitle(meta knowledge.ChatMeta, question string) string {
	if custom := strings.TrimSpace(meta.Title); custom != "" {
		runes := []rune(custom)
		if len(runes) > 60 {
			return string(runes[:60])
		}
		return custom
	}
	code := strings.TrimSpace(meta.StockCode)
	name := strings.TrimSpace(meta.StockName)
	if code != "" {
		if name != "" {
			return fmt.Sprintf("%s/%s-实战", name, code)
		}
		return fmt.Sprintf("%s-实战", code)
	}
	return defaultChatTitle(question)
}

func (s *Store) saveWithTimestamps(ctx context.Context, chat knowledge.Chat) error {
	if strings.TrimSpace(chat.ID) == "" || len(chat.Turns) == 0 {
		return errors.New("会话标识或内容不能为空")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	var existingTitle, existingMaster, existingCode, existingName, existingScene string
	var existingCreated int64
	err = tx.QueryRowContext(ctx,
		"SELECT title, created_ns, master_id, COALESCE(stock_code,''), COALESCE(stock_name,''), COALESCE(source_scene,'') FROM chat_sessions WHERE id=?",
		chat.ID).Scan(&existingTitle, &existingCreated, &existingMaster, &existingCode, &existingName, &existingScene)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	stockCode := strings.TrimSpace(chat.StockCode)
	if stockCode == "" {
		stockCode = existingCode
	}
	stockName := strings.TrimSpace(chat.StockName)
	if stockName == "" {
		stockName = existingName
	}
	sourceScene := strings.TrimSpace(chat.SourceScene)
	if sourceScene == "" {
		sourceScene = existingScene
	}
	title := strings.TrimSpace(chat.Title)
	if title == "" {
		if existingTitle != "" {
			title = existingTitle
		} else {
			title = resolveSessionTitle(knowledge.ChatMeta{StockCode: stockCode, StockName: stockName, SourceScene: sourceScene}, chat.Turns[0].Question)
		}
	}
	masterID := strings.TrimSpace(chat.MasterID)
	if masterID == "" {
		if existingMaster != "" {
			masterID = existingMaster
		} else {
			masterID = knowledge.DefaultMasterID
		}
	}
	createdNS := chat.CreatedAt
	if existingCreated > 0 {
		createdNS = existingCreated
	}

	if _, err = tx.ExecContext(ctx, `
		INSERT INTO chat_sessions(id, master_id, title, stock_code, stock_name, source_scene, created_ns, updated_ns) VALUES(?,?,?,?,?,?,?,?)
		ON CONFLICT(id) DO UPDATE SET
			title=excluded.title,
			stock_code=CASE WHEN excluded.stock_code<>'' THEN excluded.stock_code ELSE chat_sessions.stock_code END,
			stock_name=CASE WHEN excluded.stock_name<>'' THEN excluded.stock_name ELSE chat_sessions.stock_name END,
			source_scene=CASE WHEN excluded.source_scene<>'' THEN excluded.source_scene ELSE chat_sessions.source_scene END,
			summary=CASE WHEN chat_sessions.summary_until_turn > ? THEN '' ELSE chat_sessions.summary END,
			summary_until_turn=CASE WHEN chat_sessions.summary_until_turn > ? THEN 0 ELSE chat_sessions.summary_until_turn END,
			updated_ns=excluded.updated_ns`,
		chat.ID, masterID, title, stockCode, stockName, sourceScene, createdNS, chat.UpdatedAt, len(chat.Turns), len(chat.Turns)); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, "DELETE FROM chat_turns WHERE session_id=?", chat.ID); err != nil {
		return err
	}
	for i, turn := range chat.Turns {
		answerRaw, err := json.Marshal(turn.Answer)
		if err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx,
			"INSERT INTO chat_turns(session_id, seq, question, answer_json, created_ns) VALUES(?,?,?,?,?)",
			chat.ID, i+1, turn.Question, string(answerRaw), chat.UpdatedAt); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// AppendTurn 原子地向默认大师名下的指定会话追加一轮问答；会话不存在时自动创建。
func (s *Store) AppendTurn(ctx context.Context, chatID string, turn knowledge.Turn) (knowledge.Chat, error) {
	return s.AppendTurnForMaster(ctx, chatID, knowledge.DefaultMasterID, turn)
}

// AppendTurnForMaster 原子地向指定大师名下的会话追加一轮问答；会话不存在时绑定该大师并生成默认标题。
func (s *Store) AppendTurnForMaster(ctx context.Context, chatID, masterID string, turn knowledge.Turn) (knowledge.Chat, error) {
	return s.AppendTurnWithMeta(ctx, chatID, masterID, knowledge.ChatMeta{}, turn)
}

// AppendTurnWithMeta 原子地追加一轮问答，并支持在新建或续聊时记录关联股票代码、简称与规则标题。
func (s *Store) AppendTurnWithMeta(ctx context.Context, chatID, masterID string, meta knowledge.ChatMeta, turn knowledge.Turn) (knowledge.Chat, error) {
	if strings.TrimSpace(chatID) == "" || strings.TrimSpace(turn.Question) == "" {
		return knowledge.Chat{}, errors.New("会话标识或提问内容不能为空")
	}
	masterID = strings.TrimSpace(masterID)
	if masterID == "" {
		masterID = knowledge.DefaultMasterID
	}
	stockCode := strings.TrimSpace(meta.StockCode)
	stockName := strings.TrimSpace(meta.StockName)
	sourceScene := strings.TrimSpace(meta.SourceScene)
	now := time.Now().UnixNano()
	answerRaw, err := json.Marshal(turn.Answer)
	if err != nil {
		return knowledge.Chat{}, err
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return knowledge.Chat{}, err
	}
	defer tx.Rollback()

	var title, existingCode, existingName, existingScene string
	var createdNS int64
	err = tx.QueryRowContext(ctx,
		"SELECT title, created_ns, COALESCE(stock_code,''), COALESCE(stock_name,''), COALESCE(source_scene,'') FROM chat_sessions WHERE id=?",
		chatID).Scan(&title, &createdNS, &existingCode, &existingName, &existingScene)
	if errors.Is(err, sql.ErrNoRows) {
		title = resolveSessionTitle(meta, turn.Question)
		createdNS = now
		if _, err = tx.ExecContext(ctx,
			"INSERT INTO chat_sessions(id, master_id, title, stock_code, stock_name, source_scene, created_ns, updated_ns) VALUES(?,?,?,?,?,?,?,?)",
			chatID, masterID, title, stockCode, stockName, sourceScene, createdNS, now); err != nil {
			return knowledge.Chat{}, err
		}
	} else if err != nil {
		return knowledge.Chat{}, err
	} else {
		if existingCode == "" && stockCode != "" {
			existingCode = stockCode
		}
		if existingName == "" && stockName != "" {
			existingName = stockName
		}
		if existingScene == "" && sourceScene != "" {
			existingScene = sourceScene
		}
		if _, err = tx.ExecContext(ctx,
			"UPDATE chat_sessions SET stock_code=?, stock_name=?, source_scene=?, updated_ns=? WHERE id=?",
			existingCode, existingName, existingScene, now, chatID); err != nil {
			return knowledge.Chat{}, err
		}
	}

	var maxSeq int
	if err = tx.QueryRowContext(ctx, "SELECT COALESCE(MAX(seq), 0) FROM chat_turns WHERE session_id=?", chatID).Scan(&maxSeq); err != nil {
		return knowledge.Chat{}, err
	}
	if _, err = tx.ExecContext(ctx,
		"INSERT INTO chat_turns(session_id, seq, question, answer_json, created_ns) VALUES(?,?,?,?,?)",
		chatID, maxSeq+1, turn.Question, string(answerRaw), now); err != nil {
		return knowledge.Chat{}, err
	}
	if err = tx.Commit(); err != nil {
		return knowledge.Chat{}, err
	}
	return s.GetChat(ctx, chatID)
}

// GetChat 读取单个会话及其按轮次排列的全部问答；不存在时返回 knowledge.ErrMissing。
func (s *Store) GetChat(ctx context.Context, chatID string) (knowledge.Chat, error) {
	var c knowledge.Chat
	err := s.db.QueryRowContext(ctx,
		"SELECT id, COALESCE(master_id,'laiquyouxin'), title, COALESCE(stock_code,''), COALESCE(stock_name,''), COALESCE(source_scene,''), created_ns, updated_ns, summary, summary_until_turn FROM chat_sessions WHERE id=?", chatID).
		Scan(&c.ID, &c.MasterID, &c.Title, &c.StockCode, &c.StockName, &c.SourceScene, &c.CreatedAt, &c.UpdatedAt, &c.Summary, &c.SummaryUntilTurn)
	if errors.Is(err, sql.ErrNoRows) {
		return knowledge.Chat{}, knowledge.ErrMissing
	}
	if err != nil {
		return knowledge.Chat{}, err
	}
	turns, err := s.loadTurns(ctx, chatID)
	if err != nil {
		return knowledge.Chat{}, err
	}
	c.Turns = turns
	return c, nil
}

// UpdateSessionSummary 通过乐观锁原子更新会话滚动摘要，防止同会话并发压缩覆盖更新后的版本。
func (s *Store) UpdateSessionSummary(ctx context.Context, chatID string, expectedUntilTurn, newUntilTurn int, summary string) (bool, error) {
	if strings.TrimSpace(chatID) == "" || newUntilTurn < expectedUntilTurn {
		return false, errors.New("会话摘要更新参数无效")
	}
	res, err := s.db.ExecContext(ctx,
		"UPDATE chat_sessions SET summary=?, summary_until_turn=? WHERE id=? AND summary_until_turn=?",
		strings.TrimSpace(summary), newUntilTurn, chatID, expectedUntilTurn)
	if err != nil {
		return false, fmt.Errorf("更新会话摘要: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("读取摘要更新行数: %w", err)
	}
	return affected > 0, nil
}

func (s *Store) loadTurns(ctx context.Context, chatID string) ([]knowledge.Turn, error) {
	rows, err := s.db.QueryContext(ctx,
		"SELECT question, answer_json FROM chat_turns WHERE session_id=? ORDER BY seq ASC", chatID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	turns := []knowledge.Turn{}
	for rows.Next() {
		var t knowledge.Turn
		var raw string
		if err := rows.Scan(&t.Question, &raw); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(raw), &t.Answer); err != nil {
			return nil, err
		}
		turns = append(turns, t)
	}
	return turns, rows.Err()
}

// Rename 更新指定会话的自定义标题，方便日后快速检索与复用。
func (s *Store) Rename(ctx context.Context, chatID, title string) error {
	cleaned := strings.TrimSpace(title)
	if cleaned == "" {
		return errors.New("会话标题不能为空")
	}
	res, err := s.db.ExecContext(ctx,
		"UPDATE chat_sessions SET title=?, updated_ns=? WHERE id=?",
		cleaned, time.Now().UnixNano(), chatID)
	if err != nil {
		return err
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if affected == 0 {
		return knowledge.ErrMissing
	}
	return nil
}

// History 按最后更新时间倒序读取全部已持久化的会话及其完整轮次。
func (s *Store) History(ctx context.Context) ([]knowledge.Chat, error) {
	rows, err := s.db.QueryContext(ctx,
		"SELECT id, COALESCE(master_id,'laiquyouxin'), title, COALESCE(stock_code,''), COALESCE(stock_name,''), COALESCE(source_scene,''), created_ns, updated_ns, summary, summary_until_turn FROM chat_sessions ORDER BY updated_ns DESC, id")
	if err != nil {
		return nil, err
	}
	chats := []knowledge.Chat{}
	for rows.Next() {
		var c knowledge.Chat
		if err := rows.Scan(&c.ID, &c.MasterID, &c.Title, &c.StockCode, &c.StockName, &c.SourceScene, &c.CreatedAt, &c.UpdatedAt, &c.Summary, &c.SummaryUntilTurn); err != nil {
			rows.Close()
			return nil, err
		}
		chats = append(chats, c)
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for i := range chats {
		turns, err := s.loadTurns(ctx, chats[i].ID)
		if err != nil {
			return nil, err
		}
		chats[i].Turns = turns
	}
	return chats, nil
}

// Remove 在单事务中彻底删除指定会话及全部轮次，重复删除保持幂等。
func (s *Store) Remove(ctx context.Context, id string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, "DELETE FROM chat_turns WHERE session_id=?", id); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, "DELETE FROM chat_sessions WHERE id=?", id); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, "DELETE FROM study_history WHERE id=?", id); err != nil {
		return err
	}
	return tx.Commit()
}
