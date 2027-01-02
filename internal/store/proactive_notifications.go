package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"stock-dojo/internal/knowledge"
)

// ProactiveNotification 表示一条支持多事件与飞书卡片的通用待发通知。
type ProactiveNotification struct {
	ID        string // 幂等标识，同时作为飞书请求 uuid
	DedupKey  string // 业务去重键，控制同类通知的去重粒度
	EventType string // 事件类型：focus_build/holding_action/auction_brief/close_review/jin10_alert
	Action    string // 操作指令：BUILD/ADD/REDUCE/CLEAR/HOLD_ALERT/BRIEF
	Priority  string // 触达优先级：P0/P1/P2
	TradeDate string // 所属交易日或自然日，格式 YYYY-MM-DD
	MasterID  string // 关联大师标识，金十全局事件可为空
	Code      string // 关联标的代码，全局简报可为空
	Recipient string // 飞书接收者 open_id
	MsgType   string // 飞书消息类型：interactive 或 text
	Message   string // 纯文本兜底内容
	CardJSON  string // 飞书交互卡片 JSON 字符串
	Attempts  int    // 已尝试发送次数
	ExpiresNS int64  // 过期时间，单位 Unix 纳秒
	CreatedNS int64  // 创建时间，单位 Unix 纳秒
}

// TradingSignal 记录一次主动感知并研判产出的操作信号与护栏校验结果。
type TradingSignal struct {
	ID             string  `json:"id"`                        // 信号唯一标识
	TradeDate      string  `json:"trade_date"`                // 所属日期 YYYY-MM-DD
	EventType      string  `json:"event_type"`                // 事件类型
	Action         string  `json:"action"`                    // 建议动作：BUILD/ADD/REDUCE/CLEAR/HOLD_ALERT/BRIEF
	Priority       string  `json:"priority"`                  // 优先级：P0/P1/P2
	MasterID       string  `json:"master_id,omitempty"`       // 关联大师标识
	Code           string  `json:"code,omitempty"`            // 标的代码
	Name           string  `json:"name,omitempty"`            // 标的名称
	Price          float64 `json:"price,omitempty"`           // 触发时参考价，单位元
	Title          string  `json:"title"`                     // 信号标题
	Summary        string  `json:"summary"`                   // 简要结论
	Reason         string  `json:"reason,omitempty"`          // 触发与研判理由
	RiskNote       string  `json:"risk_note,omitempty"`       // 风险提示
	GuardStatus    string  `json:"guard_status"`              // 护栏状态：passed/downgraded/blocked
	GuardReason    string  `json:"guard_reason,omitempty"`    // 护栏降级或拦截说明
	NotificationID string  `json:"notification_id,omitempty"` // 关联的待发通知 ID
	CreatedNS      int64   `json:"created_ns"`                // 创建时间，单位 Unix 纳秒
}

// SaveRadarReviewWithSignals 在同一个 SQLite 事务中发布报告、审计信号并登记待发通知。
func (s *Store) SaveRadarReviewWithSignals(ctx context.Context, report knowledge.RadarReportRecord, signals []TradingSignal, rows []ProactiveNotification) error {
	if len(signals) == 0 && len(rows) == 0 {
		return s.SaveRadarReport(ctx, report)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := saveRadarReport(ctx, tx, report); err != nil {
		return err
	}
	nowNS := time.Now().UnixNano()
	for _, sig := range signals {
		if err := insertTradingSignal(ctx, tx, sig, nowNS); err != nil {
			return fmt.Errorf("记录交易信号: %w", err)
		}
	}
	for _, row := range rows {
		if err := insertProactiveNotification(ctx, tx, row, nowNS); err != nil {
			return fmt.Errorf("登记主动通知: %w", err)
		}
	}
	return tx.Commit()
}

// EnqueueProactiveSignal 原子写入一条交易信号与可选的飞书待发通知；重复 dedup_key 静默忽略。
func (s *Store) EnqueueProactiveSignal(ctx context.Context, sig TradingSignal, row *ProactiveNotification) (bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	nowNS := time.Now().UnixNano()
	inserted := false
	if row != nil {
		created := row.CreatedNS
		if created <= 0 {
			created = nowNS
		}
		res, err := tx.ExecContext(ctx, `
			INSERT INTO proactive_notifications(
				id,dedup_key,event_type,action,priority,trade_date,master_id,code,recipient,
				msg_type,message,card_json,next_attempt_ns,expires_ns,created_ns
			) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
			ON CONFLICT(dedup_key) DO NOTHING`,
			row.ID, row.DedupKey, row.EventType, row.Action, row.Priority, row.TradeDate,
			row.MasterID, row.Code, row.Recipient, row.MsgType, row.Message, row.CardJSON,
			created, row.ExpiresNS, created)
		if err != nil {
			return false, fmt.Errorf("登记主动通知: %w", err)
		}
		if affected, err := res.RowsAffected(); err == nil && affected > 0 {
			inserted = true
		}
	}
	// 当存在通知但命中去重键时，跳过重复写入同一条审计信号，避免看板信号流刷屏。
	if row == nil || inserted {
		if err := insertTradingSignal(ctx, tx, sig, nowNS); err != nil {
			return false, fmt.Errorf("记录交易信号: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	return inserted, nil
}

func insertTradingSignal(ctx context.Context, tx *sql.Tx, sig TradingSignal, defaultNS int64) error {
	created := sig.CreatedNS
	if created <= 0 {
		created = defaultNS
	}
	guardStatus := sig.GuardStatus
	if guardStatus == "" {
		guardStatus = "passed"
	}
	_, err := tx.ExecContext(ctx, `
		INSERT INTO trading_signals(
			id,trade_date,event_type,action,priority,master_id,code,name,price,
			title,summary,reason,risk_note,guard_status,guard_reason,notification_id,created_ns
		) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(id) DO NOTHING`,
		sig.ID, sig.TradeDate, sig.EventType, sig.Action, sig.Priority, sig.MasterID,
		sig.Code, sig.Name, sig.Price, sig.Title, sig.Summary, sig.Reason, sig.RiskNote,
		guardStatus, sig.GuardReason, sig.NotificationID, created)
	return err
}

func insertProactiveNotification(ctx context.Context, tx *sql.Tx, row ProactiveNotification, defaultNS int64) error {
	created := row.CreatedNS
	if created <= 0 {
		created = defaultNS
	}
	msgType := row.MsgType
	if msgType == "" {
		msgType = "interactive"
	}
	_, err := tx.ExecContext(ctx, `
		INSERT INTO proactive_notifications(
			id,dedup_key,event_type,action,priority,trade_date,master_id,code,recipient,
			msg_type,message,card_json,next_attempt_ns,expires_ns,created_ns
		) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(dedup_key) DO NOTHING`,
		row.ID, row.DedupKey, row.EventType, row.Action, row.Priority, row.TradeDate,
		row.MasterID, row.Code, row.Recipient, msgType, row.Message, row.CardJSON,
		created, row.ExpiresNS, created)
	return err
}

// ProactiveNotificationsDue 读取当前接收人尚有效且已到重试时刻的通知，并清理过期项。
func (s *Store) ProactiveNotificationsDue(ctx context.Context, recipient string, now time.Time) ([]ProactiveNotification, error) {
	at := now.UnixNano()
	_, err := s.db.ExecContext(ctx, `UPDATE proactive_notifications SET state='expired'
		WHERE recipient=? AND state='pending' AND expires_ns<=?`, recipient, at)
	if err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT
		id,dedup_key,event_type,action,priority,trade_date,master_id,code,recipient,
		msg_type,message,card_json,attempts,expires_ns,created_ns
		FROM proactive_notifications
		WHERE recipient=? AND state='pending' AND next_attempt_ns<=? AND expires_ns>?
		ORDER BY CASE priority WHEN 'P0' THEN 0 WHEN 'P1' THEN 1 ELSE 2 END, next_attempt_ns, id
		LIMIT 20`, recipient, at, at)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var pending []ProactiveNotification
	for rows.Next() {
		var row ProactiveNotification
		if err := rows.Scan(
			&row.ID, &row.DedupKey, &row.EventType, &row.Action, &row.Priority, &row.TradeDate,
			&row.MasterID, &row.Code, &row.Recipient, &row.MsgType, &row.Message, &row.CardJSON,
			&row.Attempts, &row.ExpiresNS, &row.CreatedNS,
		); err != nil {
			return nil, err
		}
		pending = append(pending, row)
	}
	return pending, rows.Err()
}

// UpdateProactiveNotification 更新通知发送状态或延后重试，已发送记录不再变更。
func (s *Store) UpdateProactiveNotification(ctx context.Context, id, state string, next time.Time) error {
	switch state {
	case "pending", "sent", "expired", "failed":
	default:
		return errors.New("飞书推送状态无效")
	}
	var sentNS int64
	if state == "sent" {
		sentNS = time.Now().UnixNano()
	}
	_, err := s.db.ExecContext(ctx, `UPDATE proactive_notifications SET state=?, attempts=attempts+1,
		next_attempt_ns=?, sent_ns=? WHERE id=? AND state='pending'`, state, next.UnixNano(), sentNS, id)
	return err
}

// CountPendingProactiveNotifications 统计指定接收人尚有效的待发送通知数量。
func (s *Store) CountPendingProactiveNotifications(ctx context.Context, recipient string) (int, error) {
	var count int
	err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM proactive_notifications WHERE recipient=? AND state='pending' AND expires_ns>?`,
		recipient, time.Now().UnixNano()).Scan(&count)
	return count, err
}

// LastProactiveNotificationSent 读取最近一次已确认送达的飞书通知发送时点。
func (s *Store) LastProactiveNotificationSent(ctx context.Context, recipient string) (time.Time, error) {
	var ns sql.NullInt64
	err := s.db.QueryRowContext(ctx, `SELECT MAX(sent_ns) FROM proactive_notifications WHERE recipient=? AND state='sent'`, recipient).Scan(&ns)
	if err != nil || !ns.Valid || ns.Int64 <= 0 {
		return time.Time{}, err
	}
	return time.Unix(0, ns.Int64).UTC(), nil
}

// RecentTradingSignals 按时间倒序返回最近的主动交易信号，供看板展示与审计。
func (s *Store) RecentTradingSignals(ctx context.Context, limit int) ([]TradingSignal, error) {
	if limit <= 0 || limit > 100 {
		limit = 20
	}
	rows, err := s.db.QueryContext(ctx, `SELECT
		id,trade_date,event_type,action,priority,master_id,code,name,price,
		title,summary,reason,risk_note,guard_status,guard_reason,notification_id,created_ns
		FROM trading_signals ORDER BY created_ns DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var list []TradingSignal
	for rows.Next() {
		var sig TradingSignal
		if err := rows.Scan(
			&sig.ID, &sig.TradeDate, &sig.EventType, &sig.Action, &sig.Priority, &sig.MasterID,
			&sig.Code, &sig.Name, &sig.Price, &sig.Title, &sig.Summary, &sig.Reason, &sig.RiskNote,
			&sig.GuardStatus, &sig.GuardReason, &sig.NotificationID, &sig.CreatedNS,
		); err != nil {
			return nil, err
		}
		list = append(list, sig)
	}
	return list, rows.Err()
}

// HasRecentTradingSignal 检查指定日期、事件、标的和动作在冷却窗口内是否已产生过信号。
func (s *Store) HasRecentTradingSignal(ctx context.Context, tradeDate, eventType, code, action string, since time.Time) (bool, error) {
	var count int
	err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM trading_signals
		WHERE trade_date=? AND event_type=? AND code=? AND action=? AND created_ns>=?`,
		tradeDate, eventType, code, action, since.UnixNano()).Scan(&count)
	return count > 0, err
}
