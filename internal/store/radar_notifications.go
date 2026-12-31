package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"stock-dojo/internal/knowledge"
)

// RadarNotification 是一条交易日内去重的精选机会私聊记录。
type RadarNotification struct {
	ID, TradeDate, MasterID, Code, Recipient, Message string // 幂等标识、交易日、大师、入选标的、接收者与纯文本消息
	Attempts                                          int    // 消息已尝试发送的次数
	ExpiresNS                                         int64  // 该入选消息的过期时间，单位Unix纳秒
}

// SaveRadarReview 在同一个 SQLite 事务中发布报告并登记新入选记录。
func (s *Store) SaveRadarReview(ctx context.Context, report knowledge.RadarReportRecord, rows []RadarNotification) error {
	if len(rows) == 0 {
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
	for _, row := range rows {
		_, err := tx.ExecContext(ctx, `
			INSERT INTO radar_notifications(id,trade_date,master_id,code,recipient,message,next_attempt_ns,expires_ns)
			VALUES (?,?,?,?,?,?,?,?)
			ON CONFLICT(trade_date,master_id,code,recipient) DO NOTHING`,
			row.ID, row.TradeDate, row.MasterID, row.Code, row.Recipient, row.Message, nowNS, row.ExpiresNS)
		if err != nil {
			return fmt.Errorf("登记精选机会: %w", err)
		}
	}
	return tx.Commit()
}

// RadarNotificationsDue 读取当前接收人尚有效且已到重试时刻的消息。
func (s *Store) RadarNotificationsDue(ctx context.Context, recipient string, now time.Time) ([]RadarNotification, error) {
	at := now.UnixNano()
	_, err := s.db.ExecContext(ctx, `UPDATE radar_notifications SET state='expired'
		WHERE recipient=? AND state='pending' AND expires_ns<=?`, recipient, at)
	if err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT id,trade_date,master_id,code,recipient,message,attempts,expires_ns
		FROM radar_notifications WHERE recipient=? AND state='pending' AND next_attempt_ns<=? AND expires_ns>?
		ORDER BY next_attempt_ns,id LIMIT 20`, recipient, at, at)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var pending []RadarNotification
	for rows.Next() {
		var row RadarNotification
		if err := rows.Scan(&row.ID, &row.TradeDate, &row.MasterID, &row.Code, &row.Recipient, &row.Message, &row.Attempts, &row.ExpiresNS); err != nil {
			return nil, err
		}
		pending = append(pending, row)
	}
	return pending, rows.Err()
}

// UpdateRadarNotification 记录一次发送结果或延后重试，已发送记录不再变更。
func (s *Store) UpdateRadarNotification(ctx context.Context, id, state string, next time.Time) error {
	switch state {
	case "pending", "sent", "expired", "failed":
	default:
		return errors.New("飞书推送状态无效")
	}
	var sentNS int64
	if state == "sent" {
		sentNS = time.Now().UnixNano()
	}
	_, err := s.db.ExecContext(ctx, `UPDATE radar_notifications SET state=?, attempts=attempts+1,
		next_attempt_ns=?, sent_ns=? WHERE id=? AND state='pending'`, state, next.UnixNano(), sentNS, id)
	return err
}

// CountPendingRadarNotifications 统计指定接收人尚有效的待发送消息。
func (s *Store) CountPendingRadarNotifications(ctx context.Context, recipient string) (int, error) {
	var count int
	err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM radar_notifications WHERE recipient=? AND state='pending' AND expires_ns>?`,
		recipient, time.Now().UnixNano()).Scan(&count)
	return count, err
}

// LastRadarNotificationSent 读取最近一次已确认送达的私聊发送时点。
func (s *Store) LastRadarNotificationSent(ctx context.Context, recipient string) (time.Time, error) {
	var ns sql.NullInt64
	err := s.db.QueryRowContext(ctx, `SELECT MAX(sent_ns) FROM radar_notifications WHERE recipient=? AND state='sent'`, recipient).Scan(&ns)
	if err != nil || !ns.Valid || ns.Int64 <= 0 {
		return time.Time{}, err
	}
	return time.Unix(0, ns.Int64).UTC(), nil
}
