package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"stock-dojo/internal/market"
)

const (
	// PoolActive 表示人工或系统纳入的观察状态。
	PoolActive = "active"
	// PoolEliminated 表示人工淘汰归档。
	PoolEliminated = "eliminated"
)

// DailyTopicItem 表示某交易日的单条原始入池记录，行情字段属于该交易日。
type DailyTopicItem struct {
	market.PoolStock        // 当日入池记录携带的行情与标的属性
	TradeDate        string `json:"trade_date"`  // 名单所属交易日
	PoolType         string `json:"pool_type"`   // 涨停、炸板或断板的类型代码
	Reason           string `json:"reason"`      // 上游或规则给出的入池原因
	PrevBoards       int    `json:"prev_boards"` // 上一交易日的连板数
	UpdatedNS        int64  `json:"updated_ns"`  // 本条明细发布时间，单位Unix纳秒
}

// DailyTopicSnapshot 表示完整名单，Items 为空时也可登记同步成功。
type DailyTopicSnapshot struct {
	Date         string           // 快照代表的交易日
	Type         string           // 快照所对应的基础票池类型
	Items        []DailyTopicItem // 该类型的完整名单，空表示确认无标的
	TradingDates []string         // 完整同步时记录的市场交易日历快照
}

// RollingPoolItem 保存跨日观察状态。HitCount 按交易日、池类型和代码去重。
type RollingPoolItem struct {
	RiskWarning bool `json:"-"` // 最近入池快照或留存简称显示风险警示

	Code              string `json:"code"`             // 证券唯一代码
	Market            string `json:"market"`           // 上市交易所前缀
	Name              string `json:"name"`             // 最近保存的证券简称
	Status            string `json:"status"`           // 观察或淘汰状态
	FirstSeenDate     string `json:"first_seen_date"`  // 首次进入留存的交易日
	LastPoolDate      string `json:"last_pool_date"`   // 最近一次命中票池的交易日
	LatestReentryDate string `json:"-"`                // 本次汇总最近一次涨停或炸板日期
	LastPoolTypes     string `json:"last_pool_types"`  // 最近命中日的票池类型，逗号分隔
	HitCount          int    `json:"hit_count"`        // 按交易日和池类型去重的命中数
	SectorName        string `json:"sector_name"`      // 最近可用的关联板块
	Reason            string `json:"reason"`           // 最近可用的入池原因
	UserNote          string `json:"user_note"`        // 用户手工保留的观察备注
	EliminateReason   string `json:"eliminate_reason"` // 用户记录的淘汰理由
	AIStatus          string `json:"ai_status"`        // 最近形态复核建议枚举
	AIReason          string `json:"ai_reason"`        // 对应的形态复核理由
	AddedNS           int64  `json:"added_ns"`         // 首次建档时间，单位Unix纳秒
	UpdatedNS         int64  `json:"updated_ns"`       // 记录最近变更的时间，单位Unix纳秒
}

// PoolAdvice 是写入留存池的单条形态复核结果。
type PoolAdvice struct {
	Code   string `json:"code"`   // 建议对应的留存证券
	Status string `json:"status"` // 保留、观察或淘汰建议枚举
	Reason string `json:"reason"` // 供用户核对的形态判断理由
}

// ValidPoolDate 校验 ISO 交易日期格式。
func ValidPoolDate(date string) bool {
	parsed, err := time.Parse(time.DateOnly, date)
	return err == nil && parsed.Format(time.DateOnly) == date
}

// ValidPoolType 校验基础票池类型。
func ValidPoolType(kind string) bool { return kind == "zt" || kind == "zb" || kind == "db" }

// ValidPoolStatus 校验人工归档状态。
func ValidPoolStatus(status string) bool { return status == PoolActive || status == PoolEliminated }

// UpsertDailyTopicPool 在事务内替换一个完整名单，包含已确认的空名单。
func (s *Store) UpsertDailyTopicPool(ctx context.Context, date, kind string, items []DailyTopicItem) error {
	return s.SavePoolSync(ctx, []DailyTopicSnapshot{{Date: date, Type: kind, Items: items}}, nil)
}

// SavePoolSync 原子提交快照和留存合并，避免读到半次同步或因重试重复累计。
func (s *Store) SavePoolSync(ctx context.Context, snapshots []DailyTopicSnapshot, rolling []RollingPoolItem) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	now := time.Now().UnixNano()
	for _, snapshot := range snapshots {
		if err := writeDailySnapshot(ctx, tx, snapshot, now); err != nil {
			return err
		}
	}
	for _, item := range rolling {
		// 只有已计算断板池的日期才进入滚动统计，排除仅供差集使用的前置涨停名单。
		err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM daily_topic_pools p
			WHERE p.code = ? AND EXISTS (SELECT 1 FROM daily_topic_pools d
			WHERE d.trade_date = p.trade_date AND d.pool_type = 'db' AND d.code = '')`, item.Code).Scan(&item.HitCount)
		if err != nil {
			return err
		}
		if err := writeRollingItem(ctx, tx, item, now); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// writeDailySnapshot 用空代码登记完整快照，普通名单查询统一过滤该记录。
func writeDailySnapshot(ctx context.Context, tx *sql.Tx, snapshot DailyTopicSnapshot, now int64) error {
	if !ValidPoolDate(snapshot.Date) || !ValidPoolType(snapshot.Type) {
		return errors.New("交易日期或票池类型无效")
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM daily_topic_pools WHERE trade_date = ? AND pool_type = ?", snapshot.Date, snapshot.Type); err != nil {
		return err
	}
	stmt, err := tx.PrepareContext(ctx, `INSERT INTO daily_topic_pools (
		trade_date,pool_type,code,market,name,price,pct_chg,turnover,amount_yi,consecutive_boards,
		broken_count,seal_amount_yi,first_seal_time,reason,sector_name,prev_boards,extra_json,updated_ns
	) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`)
	if err != nil {
		return err
	}
	defer stmt.Close()
	calendar, err := json.Marshal(struct {
		TradingDates []string `json:"trading_dates,omitempty"` // 用于统计持有和留存天数的交易日列表
	}{snapshot.TradingDates})
	if err != nil {
		return err
	}
	if _, err := stmt.ExecContext(ctx, snapshot.Date, snapshot.Type, "", "", "", 0, 0, 0, 0, 0, 0, 0, "", "", "", 0, string(calendar), now); err != nil {
		return err
	}
	for _, item := range snapshot.Items {
		if item.Code == "" || market.ExtractCode(item.Code) != item.Code {
			return errors.New("快照包含无效股票代码")
		}
		extra, err := json.Marshal(item.PoolStock)
		if err != nil {
			return err
		}
		if _, err := stmt.ExecContext(ctx, snapshot.Date, snapshot.Type, item.Code, item.Market, item.Name,
			item.Price, item.PctChg, item.Turnover, item.AmountYi, item.ConsecutiveBoards, item.BrokenCount,
			item.SealAmountYi, item.FirstSealTime, item.Reason, item.SectorName, item.PrevBoards, string(extra), now); err != nil {
			return fmt.Errorf("写入票池快照: %w", err)
		}
	}
	return nil
}

// HasDailyTopicPool 检查是否已经持久化完整快照，空名单也算已拉取。
func (s *Store) HasDailyTopicPool(ctx context.Context, date, kind string) (bool, error) {
	if !ValidPoolDate(date) || !ValidPoolType(kind) {
		return false, errors.New("交易日期或票池类型无效")
	}
	var exists bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM daily_topic_pools
		WHERE trade_date=? AND pool_type=? AND code='')`, date, kind).Scan(&exists)
	return exists, err
}

// ListDailyTopicPool 查询指定日期与池类型的股票明细，空类型表示全部。
func (s *Store) ListDailyTopicPool(ctx context.Context, dates []string, kind string) ([]DailyTopicItem, error) {
	items := []DailyTopicItem{}
	if len(dates) == 0 {
		return items, nil
	}
	args := make([]any, 0, len(dates)+1)
	for _, date := range dates {
		if !ValidPoolDate(date) {
			return nil, errors.New("交易日期无效")
		}
		args = append(args, date)
	}
	query := `SELECT trade_date,pool_type,reason,prev_boards,extra_json,updated_ns
		FROM daily_topic_pools WHERE code<>'' AND trade_date IN (?` + strings.Repeat(",?", len(dates)-1) + ")"
	if kind != "" {
		if !ValidPoolType(kind) {
			return nil, errors.New("票池类型无效")
		}
		query += " AND pool_type=?"
		args = append(args, kind)
	}
	rows, err := s.db.QueryContext(ctx, query+" ORDER BY trade_date DESC, consecutive_boards DESC, pct_chg DESC, code", args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var item DailyTopicItem
		var extra string
		if err := rows.Scan(&item.TradeDate, &item.PoolType, &item.Reason, &item.PrevBoards, &extra, &item.UpdatedNS); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(extra), &item.PoolStock); err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, rows.Err()
}

// PoolDates 返回已同步的有效交易日（倒序）与最近一次完整同步时间（Unix 纳秒）。
func (s *Store) PoolDates(ctx context.Context) ([]string, int64, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT trade_date,updated_ns FROM daily_topic_pools
		WHERE pool_type='db' AND code='' ORDER BY trade_date DESC`)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	dates := []string{}
	var synced int64
	for rows.Next() {
		var date string
		var updated int64
		if err := rows.Scan(&date, &updated); err != nil {
			return nil, 0, err
		}
		dates = append(dates, date)
		synced = max(synced, updated)
	}
	return dates, synced, rows.Err()
}

// PoolTradingDates 合并最近一次交易日历与已确认的快照交易日，供留存计日。
func (s *Store) PoolTradingDates(ctx context.Context) ([]string, error) {
	dates, _, err := s.PoolDates(ctx)
	if err != nil || len(dates) == 0 {
		return dates, err
	}
	var raw string
	if err := s.db.QueryRowContext(ctx, `SELECT extra_json FROM daily_topic_pools
		WHERE trade_date=? AND pool_type='db' AND code=''`, dates[0]).Scan(&raw); err != nil {
		return nil, err
	}
	var meta struct {
		TradingDates []string `json:"trading_dates"` // 用于统计持有和留存天数的交易日列表
	}
	if err := json.Unmarshal([]byte(raw), &meta); err != nil {
		return nil, err
	}
	for _, date := range meta.TradingDates {
		if date <= dates[0] {
			dates = append(dates, date)
		}
	}
	sort.Sort(sort.Reverse(sort.StringSlice(dates)))
	return slices.Compact(dates), nil
}

// UpsertRollingPoolItems 合并去重后的观察汇总，保留人工备注和 AI 建议。
func (s *Store) UpsertRollingPoolItems(ctx context.Context, items []RollingPoolItem) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, item := range items {
		if err := writeRollingItem(ctx, tx, item, time.Now().UnixNano()); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// writeRollingItem 只允许归档日之后的新涨停或炸板解除人工淘汰。
func writeRollingItem(ctx context.Context, tx *sql.Tx, item RollingPoolItem, now int64) error {
	types := strings.Split(item.LastPoolTypes, ",")
	if item.Code == "" || market.ExtractCode(item.Code) != item.Code || !ValidPoolDate(item.FirstSeenDate) ||
		!ValidPoolDate(item.LastPoolDate) || item.FirstSeenDate > item.LastPoolDate || item.HitCount < 1 ||
		(item.Status != "" && item.Status != PoolActive) {
		return errors.New("留存记录无效")
	}
	for _, kind := range types {
		if !ValidPoolType(kind) {
			return errors.New("留存来源无效")
		}
	}
	reentryDate := item.LatestReentryDate
	if slices.Contains(types, "zt") || slices.Contains(types, "zb") {
		reentryDate = item.LastPoolDate
	}
	if reentryDate != "" && (!ValidPoolDate(reentryDate) || reentryDate > item.LastPoolDate) {
		return errors.New("重新入池日期无效")
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO rolling_pool_items (
		code,market,name,status,first_seen_date,last_pool_date,last_pool_types,hit_count,sector_name,reason,added_ns,updated_ns
	) VALUES (?,?,?,'active',?,?,?,?,?,?,?,?)
	ON CONFLICT(code) DO UPDATE SET
		first_seen_date=MIN(rolling_pool_items.first_seen_date,excluded.first_seen_date),
		hit_count=excluded.hit_count,
		last_pool_date=MAX(rolling_pool_items.last_pool_date,excluded.last_pool_date),
		last_pool_types=CASE WHEN excluded.last_pool_date>=rolling_pool_items.last_pool_date THEN excluded.last_pool_types ELSE rolling_pool_items.last_pool_types END,
		name=CASE WHEN excluded.last_pool_date>=rolling_pool_items.last_pool_date AND excluded.name<>'' THEN excluded.name ELSE rolling_pool_items.name END,
		sector_name=CASE WHEN excluded.last_pool_date>=rolling_pool_items.last_pool_date AND excluded.sector_name<>'' THEN excluded.sector_name ELSE rolling_pool_items.sector_name END,
		reason=CASE WHEN excluded.last_pool_date>=rolling_pool_items.last_pool_date AND excluded.reason<>'' THEN excluded.reason ELSE rolling_pool_items.reason END,
		status=CASE WHEN ? > eliminated_on AND eliminated_on<>'' THEN 'active' ELSE status END,
		eliminate_reason=CASE WHEN ? > eliminated_on AND eliminated_on<>'' THEN '' ELSE eliminate_reason END,
		eliminated_on=CASE WHEN ? > eliminated_on THEN '' ELSE eliminated_on END,
		updated_ns=excluded.updated_ns`, item.Code, item.Market, item.Name, item.FirstSeenDate, item.LastPoolDate,
		item.LastPoolTypes, item.HitCount, item.SectorName, item.Reason, now, now, reentryDate, reentryDate, reentryDate)
	return err
}

// ListRollingPoolItems 查询观察池或归档，空状态返回两者。
func (s *Store) ListRollingPoolItems(ctx context.Context, status string) ([]RollingPoolItem, error) {
	if status != "" && !ValidPoolStatus(status) {
		return nil, errors.New("留存状态无效")
	}
	rows, err := s.db.QueryContext(ctx, `SELECT code,market,name,status,first_seen_date,last_pool_date,last_pool_types,
		hit_count,sector_name,reason,user_note,eliminate_reason,ai_status,ai_reason,added_ns,updated_ns,
		(SELECT json_group_array(CAST(p.extra_json AS TEXT)) FROM daily_topic_pools p
		 WHERE p.code=r.code AND p.trade_date=(SELECT MAX(trade_date) FROM daily_topic_pools WHERE code=r.code))
		FROM rolling_pool_items r WHERE (?='' OR status=?) ORDER BY updated_ns DESC,code`, status, status)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []RollingPoolItem{}
	for rows.Next() {
		var item RollingPoolItem
		var snapshots string
		if err := rows.Scan(&item.Code, &item.Market, &item.Name, &item.Status, &item.FirstSeenDate, &item.LastPoolDate,
			&item.LastPoolTypes, &item.HitCount, &item.SectorName, &item.Reason, &item.UserNote, &item.EliminateReason,
			&item.AIStatus, &item.AIReason, &item.AddedNS, &item.UpdatedNS, &snapshots); err != nil {
			return nil, err
		}
		item.RiskWarning = (market.PoolStock{Name: item.Name}).HasRiskWarning()
		var raws []string
		if err := json.Unmarshal([]byte(snapshots), &raws); err != nil {
			return nil, err
		}
		for _, raw := range raws {
			var snapshot market.PoolStock
			if err := json.Unmarshal([]byte(raw), &snapshot); err != nil {
				return nil, err
			}
			item.RiskWarning = item.RiskWarning || snapshot.HasRiskWarning()
		}
		items = append(items, item)
	}
	return items, rows.Err()
}

// UpdateRollingPoolStatus 保存人工操作和备注。淘汰日用于防止同一交易日重同步时误恢复。
func (s *Store) UpdateRollingPoolStatus(ctx context.Context, code, status, reason, userNote string) error {
	return s.SetRollingPoolStatus(ctx, code, status, reason, &userNote)
}

// SetRollingPoolStatus 保留未随操作提交的人工备注。
func (s *Store) SetRollingPoolStatus(ctx context.Context, code, status, reason string, userNote *string) error {
	if code == "" || market.ExtractCode(code) != code || !ValidPoolStatus(status) {
		return errors.New("股票代码或留存状态无效")
	}
	eliminatedOn := market.ShanghaiNow().Format(time.DateOnly)
	if status == PoolActive {
		reason = ""
	}
	if userNote != nil {
		note := strings.TrimSpace(*userNote)
		userNote = &note
	}
	result, err := s.db.ExecContext(ctx, `UPDATE rolling_pool_items SET status=?,eliminate_reason=?,user_note=COALESCE(?,user_note),
		eliminated_on=CASE WHEN ?='eliminated' THEN MAX(?,last_pool_date) ELSE '' END,updated_ns=? WHERE code=?`,
		status, strings.TrimSpace(reason), userNote, status, eliminatedOn, time.Now().UnixNano(), code)
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if err == nil && count == 0 {
		return sql.ErrNoRows
	}
	return err
}

// SavePoolAdvice 原子保存本次复核建议，人工状态和备注由原操作保留。
func (s *Store) SavePoolAdvice(ctx context.Context, advice []PoolAdvice) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, item := range advice {
		if item.Status != "keep" && item.Status != "watch" && item.Status != "eliminate" {
			return errors.New("形态复核状态无效")
		}
		if _, err := tx.ExecContext(ctx, "UPDATE rolling_pool_items SET ai_status=?,ai_reason=?,updated_ns=? WHERE code=?",
			item.Status, item.Reason, time.Now().UnixNano(), item.Code); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// HasClosedTopicPool 检查历史快照是否在当日收盘后写入，盘中临时名单须补收盘数据。
func (s *Store) HasClosedTopicPool(ctx context.Context, date, kind string) (bool, error) {
	if !ValidPoolDate(date) || !ValidPoolType(kind) {
		return false, errors.New("交易日期或票池类型无效")
	}
	closeTime, err := time.ParseInLocation("2006-01-02 15:04", date+" 15:00", market.ShanghaiNow().Location())
	if err != nil {
		return false, err
	}
	var exists bool
	err = s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM daily_topic_pools
		WHERE trade_date=? AND pool_type=? AND code='' AND updated_ns>=?)`, date, kind, closeTime.UnixNano()).Scan(&exists)
	return exists, err
}

// AddRollingFromDaily 把历史明细中的标的加入观察池，已有记录由后续人工状态操作处理。
func (s *Store) AddRollingFromDaily(ctx context.Context, code, date string) error {
	result, err := s.db.ExecContext(ctx, `INSERT INTO rolling_pool_items (
		code,market,name,status,first_seen_date,last_pool_date,last_pool_types,hit_count,sector_name,reason,added_ns,updated_ns
	)
	SELECT p.code,p.market,p.name,'active',p.trade_date,p.trade_date,
		(SELECT GROUP_CONCAT(pool_type) FROM (SELECT pool_type FROM daily_topic_pools
			WHERE code=p.code AND trade_date=p.trade_date ORDER BY CASE pool_type WHEN 'zt' THEN 1 WHEN 'zb' THEN 2 ELSE 3 END)),
		(SELECT COUNT(*) FROM daily_topic_pools WHERE code=p.code AND trade_date=p.trade_date),
		p.sector_name,p.reason,?,?
	FROM daily_topic_pools p WHERE p.code=? AND p.trade_date=?
	ORDER BY p.reason<>'' DESC, p.sector_name<>'' DESC, p.pool_type LIMIT 1
	ON CONFLICT(code) DO NOTHING`, time.Now().UnixNano(), time.Now().UnixNano(), code, date)
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if err == nil && count == 0 {
		var exists bool
		err = s.db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM rolling_pool_items WHERE code=?)", code).Scan(&exists)
		if err == nil && !exists {
			return sql.ErrNoRows
		}
	}
	return err
}
