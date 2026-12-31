package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"stock-dojo/internal/knowledge"
	"stock-dojo/internal/market"
)

// 自选股状态常量与输入长度上限（业务取值在应用层校验，不依赖数据库 CHECK 约束）。
const (
	// WatchlistStatusWatching 自选股处于观察状态
	WatchlistStatusWatching = "watching"
	// WatchlistStatusHolding 自选股处于持仓状态
	WatchlistStatusHolding = "holding"
	// maxWatchlistNoteRunes 自选股备注允许的最大字符数
	maxWatchlistNoteRunes = 160
	// defaultRadarListLimit 未指定时返回的看板历史条数
	defaultRadarListLimit = 12
)

func normalizeWatchlistStatus(status string) string {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case WatchlistStatusHolding, "已持仓":
		return WatchlistStatusHolding
	default:
		return WatchlistStatusWatching
	}
}

// ListWatchlist 按更新时间倒序返回用户全部自选股与持仓跟踪标的。
func (s *Store) ListWatchlist(ctx context.Context) ([]market.WatchlistItem, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT code, market, name, status, cost_price, entry_note, added_ns, updated_ns
		FROM user_watchlist
		ORDER BY CASE WHEN status='holding' THEN 0 ELSE 1 END, updated_ns DESC, code`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	list := make([]market.WatchlistItem, 0)
	for rows.Next() {
		var item market.WatchlistItem
		if err := rows.Scan(&item.Code, &item.Market, &item.Name, &item.Status, &item.CostPrice, &item.EntryNote, &item.AddedNS, &item.UpdatedNS); err != nil {
			return nil, err
		}
		list = append(list, item)
	}
	return list, rows.Err()
}

// UpsertWatchlist 新增或更新单只自选股（自动规范状态与备注长度，并保留首次加入时间）。
func (s *Store) UpsertWatchlist(ctx context.Context, item market.WatchlistItem) (market.WatchlistItem, error) {
	item.Code = market.ExtractCode(item.Code)
	item.Name = strings.TrimSpace(item.Name)
	if item.Code == "" || item.Name == "" {
		return market.WatchlistItem{}, errors.New("自选股代码和简称不能为空")
	}
	if item.Market == "" {
		item.Market = market.MarketPrefix(item.Code)
	}
	item.Status = normalizeWatchlistStatus(item.Status)
	if item.CostPrice < 0 {
		item.CostPrice = 0
	}
	item.EntryNote = strings.TrimSpace(item.EntryNote)
	if utf8.RuneCountInString(item.EntryNote) > maxWatchlistNoteRunes {
		item.EntryNote = string([]rune(item.EntryNote)[:maxWatchlistNoteRunes])
	}
	now := time.Now().UnixNano()
	if item.AddedNS <= 0 {
		item.AddedNS = now
	}
	item.UpdatedNS = now

	var existingAdded int64
	err := s.db.QueryRowContext(ctx, "SELECT added_ns FROM user_watchlist WHERE code=?", item.Code).Scan(&existingAdded)
	if err == nil && existingAdded > 0 {
		item.AddedNS = existingAdded
	} else if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return market.WatchlistItem{}, err
	}

	_, err = s.db.ExecContext(ctx, `
		INSERT INTO user_watchlist(code, market, name, status, cost_price, entry_note, added_ns, updated_ns)
		VALUES(?,?,?,?,?,?,?,?)
		ON CONFLICT(code) DO UPDATE SET
			market=excluded.market,
			name=excluded.name,
			status=excluded.status,
			cost_price=excluded.cost_price,
			entry_note=excluded.entry_note,
			updated_ns=excluded.updated_ns`,
		item.Code, item.Market, item.Name, item.Status, item.CostPrice, item.EntryNote, item.AddedNS, item.UpdatedNS)
	if err != nil {
		return market.WatchlistItem{}, err
	}
	return item, nil
}

// AddWatchlistIfAbsent 新增观察标的。并发重试或已有持仓时保留原有自选资料。
func (s *Store) AddWatchlistIfAbsent(ctx context.Context, item market.WatchlistItem) (market.WatchlistItem, error) {
	code, name := market.ExtractCode(item.Code), strings.TrimSpace(item.Name)
	if code == "" || name == "" {
		return market.WatchlistItem{}, errors.New("自选股代码和简称不能为空")
	}
	if item.Market == "" {
		item.Market = market.MarketPrefix(code)
	}
	now := time.Now().UnixNano()
	_, err := s.db.ExecContext(ctx, `INSERT INTO user_watchlist(code,market,name,status,cost_price,entry_note,added_ns,updated_ns)
		VALUES(?,?,?,'watching',0,'',?,?) ON CONFLICT(code) DO NOTHING`, code, item.Market, name, now, now)
	if err != nil {
		return market.WatchlistItem{}, err
	}
	var saved market.WatchlistItem
	err = s.db.QueryRowContext(ctx, `SELECT code,market,name,status,cost_price,entry_note,added_ns,updated_ns
		FROM user_watchlist WHERE code=?`, code).Scan(&saved.Code, &saved.Market, &saved.Name, &saved.Status,
		&saved.CostPrice, &saved.EntryNote, &saved.AddedNS, &saved.UpdatedNS)
	return saved, err
}

// DeleteWatchlist 按 6 位股票代码从自选跟踪列表中移除指定标的。
func (s *Store) DeleteWatchlist(ctx context.Context, code string) error {
	clean := market.ExtractCode(code)
	if clean == "" {
		return errors.New("无效的 6 位股票代码")
	}
	_, err := s.db.ExecContext(ctx, "DELETE FROM user_watchlist WHERE code=?", clean)
	return err
}

// SaveRadarReport 保存一次完整的实战看板研判结果快照。
func (s *Store) SaveRadarReport(ctx context.Context, rec knowledge.RadarReportRecord) error {
	return saveRadarReport(ctx, s.db, rec)
}

type radarReportWriter interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}

func saveRadarReport(ctx context.Context, writer radarReportWriter, rec knowledge.RadarReportRecord) error {
	if strings.TrimSpace(rec.ID) == "" || strings.TrimSpace(rec.ReportJSON) == "" {
		return errors.New("看板报告 ID 与内容不能为空")
	}
	if rec.MasterID == "" {
		rec.MasterID = knowledge.DefaultMasterID
	}
	if rec.CreatedNS <= 0 {
		rec.CreatedNS = time.Now().UnixNano()
	}
	_, err := writer.ExecContext(ctx, `
		INSERT INTO radar_reports(id, master_id, trade_date, session_state, mode, captured_at, report_json, created_ns)
		VALUES(?,?,?,?,?,?,?,?)
		ON CONFLICT(id) DO UPDATE SET
			session_state=excluded.session_state,
			mode=excluded.mode,
			captured_at=excluded.captured_at,
			report_json=excluded.report_json,
			created_ns=excluded.created_ns`,
		rec.ID, rec.MasterID, rec.TradeDate, rec.SessionState, rec.Mode, rec.CapturedAt, rec.ReportJSON, rec.CreatedNS)
	return err
}

// LatestRadarReport 读取指定大师最新一次持久化的实战看板快照；无记录时返回 knowledge.ErrMissing。
func (s *Store) LatestRadarReport(ctx context.Context, masterID string) (knowledge.RadarReportRecord, error) {
	if strings.TrimSpace(masterID) == "" {
		masterID = knowledge.DefaultMasterID
	}
	var rec knowledge.RadarReportRecord
	err := s.db.QueryRowContext(ctx, `
		SELECT id, master_id, trade_date, session_state, mode, captured_at, report_json, created_ns
		FROM radar_reports
		WHERE master_id=?
		ORDER BY captured_at DESC, created_ns DESC
		LIMIT 1`, masterID).
		Scan(&rec.ID, &rec.MasterID, &rec.TradeDate, &rec.SessionState, &rec.Mode, &rec.CapturedAt, &rec.ReportJSON, &rec.CreatedNS)
	if errors.Is(err, sql.ErrNoRows) {
		return knowledge.RadarReportRecord{}, knowledge.ErrMissing
	}
	return rec, err
}

// ListRadarReports 按时间倒序返回指定大师最近 limit 次看板快照摘要（不含完整正文 JSON 以减轻传输）。
func (s *Store) ListRadarReports(ctx context.Context, masterID string, limit int) ([]knowledge.RadarReportRecord, error) {
	if strings.TrimSpace(masterID) == "" {
		masterID = knowledge.DefaultMasterID
	}
	if limit <= 0 {
		limit = defaultRadarListLimit
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, master_id, trade_date, session_state, mode, captured_at, created_ns
		FROM radar_reports
		WHERE master_id=?
		ORDER BY created_ns DESC
		LIMIT ?`, masterID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	list := make([]knowledge.RadarReportRecord, 0, limit)
	for rows.Next() {
		var rec knowledge.RadarReportRecord
		if err := rows.Scan(&rec.ID, &rec.MasterID, &rec.TradeDate, &rec.SessionState, &rec.Mode, &rec.CapturedAt, &rec.CreatedNS); err != nil {
			return nil, err
		}
		list = append(list, rec)
	}
	return list, rows.Err()
}
