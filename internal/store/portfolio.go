package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"
	"unicode/utf8"

	"stock-dojo/internal/knowledge"
	"stock-dojo/internal/market"
	"stock-dojo/internal/portfolio"
)

// 账户与逐笔持仓流水相关校验常量（业务范围在应用层校验，不依赖数据库 CHECK 约束）。
const (
	// defaultAccountProfileID 应用内单账户配置的固定记录键
	defaultAccountProfileID = "default"
	// tradeSideBuy 买入流水的持久化枚举
	tradeSideBuy = "buy"
	// tradeSideSell 卖出流水的持久化枚举
	tradeSideSell = "sell"
	// maxTradeTagRunes 交易标签允许的最大字符数
	maxTradeTagRunes = 16
	// maxTradeNoteRunes 交易备注允许的最大字符数
	maxTradeNoteRunes = 120
	// tradeTimeLayout 解析上海本地交易时刻所用的字符串布局
	tradeTimeLayout = "2006-01-02 15:04:05"
)

// GetAccountProfile 读取用户录入的账户总资金与默认交易费率；尚未配置时返回带 A 股默认费率的配置。
func (s *Store) GetAccountProfile(ctx context.Context) (portfolio.AccountProfile, error) {
	var prof portfolio.AccountProfile
	err := s.db.QueryRowContext(ctx, `
		SELECT total_capital, commission_rate, min_commission, stamp_duty_rate, updated_ns
		FROM account_profile
		WHERE id=?`, defaultAccountProfileID).
		Scan(&prof.TotalCapital, &prof.CommissionRate, &prof.MinCommission, &prof.StampDutyRate, &prof.UpdatedNS)
	if errors.Is(err, sql.ErrNoRows) {
		return portfolio.DefaultAccountProfile(), nil
	}
	if err != nil {
		return portfolio.AccountProfile{}, err
	}
	return portfolio.NormalizeAccountProfile(prof), nil
}

// SaveAccountProfile 更新账户总资金（元）与默认佣金/印花税率（均须为非负有限值）。
func (s *Store) SaveAccountProfile(ctx context.Context, profile portfolio.AccountProfile) (portfolio.AccountProfile, error) {
	if math.IsNaN(profile.TotalCapital) || math.IsInf(profile.TotalCapital, 0) || profile.TotalCapital < 0 {
		return portfolio.AccountProfile{}, errors.New("账户总资金不能为负数或无效数值")
	}
	if math.IsNaN(profile.CommissionRate) || math.IsInf(profile.CommissionRate, 0) || profile.CommissionRate < 0 || profile.CommissionRate > 0.01 {
		return portfolio.AccountProfile{}, errors.New("佣金费率无效")
	}
	if math.IsNaN(profile.MinCommission) || math.IsInf(profile.MinCommission, 0) || profile.MinCommission < 0 || profile.MinCommission > 100 {
		return portfolio.AccountProfile{}, errors.New("最低佣金无效")
	}
	if math.IsNaN(profile.StampDutyRate) || math.IsInf(profile.StampDutyRate, 0) || profile.StampDutyRate < 0 || profile.StampDutyRate > 0.01 {
		return portfolio.AccountProfile{}, errors.New("印花税率无效")
	}
	profile = portfolio.NormalizeAccountProfile(profile)
	profile.TotalCapital = math.Round(profile.TotalCapital*100) / 100
	profile.MinCommission = math.Round(profile.MinCommission*100) / 100
	profile.UpdatedNS = time.Now().UnixNano()
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO account_profile(id, total_capital, commission_rate, min_commission, stamp_duty_rate, updated_ns)
		VALUES(?,?,?,?,?,?)
		ON CONFLICT(id) DO UPDATE SET
			total_capital=excluded.total_capital,
			commission_rate=excluded.commission_rate,
			min_commission=excluded.min_commission,
			stamp_duty_rate=excluded.stamp_duty_rate,
			updated_ns=excluded.updated_ns`,
		defaultAccountProfileID, profile.TotalCapital, profile.CommissionRate, profile.MinCommission, profile.StampDutyRate, profile.UpdatedNS)
	if err != nil {
		return portfolio.AccountProfile{}, err
	}
	return profile, nil
}

// ListPositionTrades 按成交时间升序返回全部或指定 6 位股票代码的逐笔买卖流水。
func (s *Store) ListPositionTrades(ctx context.Context, code string) ([]portfolio.PositionTrade, error) {
	clean := market.ExtractCode(code)
	var (
		rows *sql.Rows
		err  error
	)
	if clean != "" {
		rows, err = s.db.QueryContext(ctx, `
			SELECT id, stock_code, stock_name, side, lots, shares, price, amount, fee, trade_time, trade_date, is_initial, tag, note, created_ns
			FROM position_trades
			WHERE stock_code=?
			ORDER BY trade_time ASC, created_ns ASC`, clean)
	} else {
		rows, err = s.db.QueryContext(ctx, `
			SELECT id, stock_code, stock_name, side, lots, shares, price, amount, fee, trade_time, trade_date, is_initial, tag, note, created_ns
			FROM position_trades
			ORDER BY trade_time ASC, created_ns ASC`)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	list := make([]portfolio.PositionTrade, 0)
	for rows.Next() {
		var (
			tr      portfolio.PositionTrade
			initial int
		)
		if err := rows.Scan(
			&tr.ID, &tr.Code, &tr.Name, &tr.Side, &tr.Lots, &tr.Shares,
			&tr.Price, &tr.Amount, &tr.Fee, &tr.TradeTime, &tr.TradeDate,
			&initial, &tr.Tag, &tr.Note, &tr.CreatedNS,
		); err != nil {
			return nil, err
		}
		tr.IsInitial = initial != 0
		list = append(list, tr)
	}
	return list, rows.Err()
}

// AddPositionTrade 校验并持久化一笔买卖流水（未指定实际费用时按账户费率自动估算），同时同步自选持仓状态。
func (s *Store) AddPositionTrade(ctx context.Context, trade portfolio.PositionTrade) (portfolio.PositionTrade, error) {
	prof, _ := s.GetAccountProfile(ctx)
	normalized, err := normalizeTradeInput(trade, prof)
	if err != nil {
		return portfolio.PositionTrade{}, err
	}
	if strings.TrimSpace(normalized.ID) == "" {
		normalized.ID = newTradeID()
	}
	normalized.CreatedNS = time.Now().UnixNano()

	initialInt := 0
	if normalized.IsInitial {
		initialInt = 1
	}
	_, err = s.db.ExecContext(ctx, `
		INSERT INTO position_trades(
			id, stock_code, stock_name, side, lots, shares, price, amount, fee,
			trade_time, trade_date, is_initial, tag, note, created_ns
		) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		normalized.ID, normalized.Code, normalized.Name, normalized.Side, normalized.Lots, normalized.Shares,
		normalized.Price, normalized.Amount, normalized.Fee, normalized.TradeTime, normalized.TradeDate,
		initialInt, normalized.Tag, normalized.Note, normalized.CreatedNS)
	if err != nil {
		return portfolio.PositionTrade{}, err
	}
	if syncErr := s.syncWatchlistFromTrades(ctx, normalized.Code, normalized.Name); syncErr != nil {
		return normalized, syncErr
	}
	return normalized, nil
}

// UpdatePositionTrade 修改已有单笔流水的方向、手数、价格、费用、操作时间或备注，并重新同步持仓状态与成本。
func (s *Store) UpdatePositionTrade(ctx context.Context, trade portfolio.PositionTrade) (portfolio.PositionTrade, error) {
	id := strings.TrimSpace(trade.ID)
	if id == "" {
		return portfolio.PositionTrade{}, errors.New("流水 ID 不能为空")
	}
	var existingCode, existingName string
	var createdNS int64
	err := s.db.QueryRowContext(ctx, `
		SELECT stock_code, stock_name, created_ns FROM position_trades WHERE id=?`, id).
		Scan(&existingCode, &existingName, &createdNS)
	if errors.Is(err, sql.ErrNoRows) {
		return portfolio.PositionTrade{}, knowledge.ErrMissing
	}
	if err != nil {
		return portfolio.PositionTrade{}, err
	}
	if strings.TrimSpace(trade.Code) == "" {
		trade.Code = existingCode
	}
	if strings.TrimSpace(trade.Name) == "" {
		trade.Name = existingName
	}

	prof, _ := s.GetAccountProfile(ctx)
	normalized, err := normalizeTradeInput(trade, prof)
	if err != nil {
		return portfolio.PositionTrade{}, err
	}
	normalized.ID = id
	normalized.CreatedNS = createdNS

	initialInt := 0
	if normalized.IsInitial {
		initialInt = 1
	}
	_, err = s.db.ExecContext(ctx, `
		UPDATE position_trades SET
			side=?, lots=?, shares=?, price=?, amount=?, fee=?,
			trade_time=?, trade_date=?, is_initial=?, tag=?, note=?
		WHERE id=?`,
		normalized.Side, normalized.Lots, normalized.Shares, normalized.Price, normalized.Amount, normalized.Fee,
		normalized.TradeTime, normalized.TradeDate, initialInt, normalized.Tag, normalized.Note, id)
	if err != nil {
		return portfolio.PositionTrade{}, err
	}
	if syncErr := s.syncWatchlistFromTrades(ctx, normalized.Code, normalized.Name); syncErr != nil {
		return normalized, syncErr
	}
	return normalized, nil
}

// DeletePositionTrade 删除单笔买卖流水并同步重算该股在 user_watchlist 中的持仓状态与成本。
func (s *Store) DeletePositionTrade(ctx context.Context, id string) error {
	id = strings.TrimSpace(id)
	if id == "" {
		return errors.New("流水 ID 不能为空")
	}
	var code, name string
	err := s.db.QueryRowContext(ctx, "SELECT stock_code, stock_name FROM position_trades WHERE id=?", id).Scan(&code, &name)
	if errors.Is(err, sql.ErrNoRows) {
		return knowledge.ErrMissing
	}
	if err != nil {
		return err
	}
	if _, err := s.db.ExecContext(ctx, "DELETE FROM position_trades WHERE id=?", id); err != nil {
		return err
	}
	return s.syncWatchlistFromTrades(ctx, code, name)
}

func normalizeTradeInput(trade portfolio.PositionTrade, prof portfolio.AccountProfile) (portfolio.PositionTrade, error) {
	trade.Code = market.ExtractCode(trade.Code)
	trade.Name = strings.TrimSpace(trade.Name)
	if trade.Code == "" || trade.Name == "" {
		return portfolio.PositionTrade{}, errors.New("股票代码与简称不能为空")
	}
	side := strings.ToLower(strings.TrimSpace(trade.Side))
	switch side {
	case tradeSideBuy, "买入":
		trade.Side = tradeSideBuy
	case tradeSideSell, "卖出":
		trade.Side = tradeSideSell
	default:
		return portfolio.PositionTrade{}, errors.New("操作方向仅支持 buy（买入）或 sell（卖出）")
	}
	if trade.Lots <= 0 {
		return portfolio.PositionTrade{}, errors.New("成交手数必须为正整数（1手=100股）")
	}
	if math.IsNaN(trade.Price) || math.IsInf(trade.Price, 0) || trade.Price <= 0 {
		return portfolio.PositionTrade{}, errors.New("成交价格必须大于 0")
	}
	trade.Shares = trade.Lots * portfolio.SharesPerLot
	trade.Price = math.Round(trade.Price*1000) / 1000
	trade.Amount = math.Round(float64(trade.Shares)*trade.Price*100) / 100

	if math.IsNaN(trade.Fee) || math.IsInf(trade.Fee, 0) || trade.Fee < 0 {
		return portfolio.PositionTrade{}, errors.New("交易费用不能为负数")
	}
	if trade.Fee == 0 {
		trade.Fee = portfolio.EstimateTradeFee(trade.Side, trade.Amount, prof)
	} else {
		trade.Fee = math.Round(trade.Fee*100) / 100
	}

	tradeTime, tradeDate, err := normalizeTradeTime(trade.TradeTime)
	if err != nil {
		return portfolio.PositionTrade{}, err
	}
	trade.TradeTime = tradeTime
	trade.TradeDate = tradeDate
	if trade.Side == tradeSideSell {
		trade.IsInitial = false
	}
	trade.Tag = truncateRunes(strings.TrimSpace(trade.Tag), maxTradeTagRunes)
	trade.Note = truncateRunes(strings.TrimSpace(trade.Note), maxTradeNoteRunes)
	return trade, nil
}

// syncWatchlistFromTrades 根据该股剩余持仓手数自动同步 user_watchlist 的持仓/观察状态与加权持仓均价。
func (s *Store) syncWatchlistFromTrades(ctx context.Context, code, fallbackName string) error {
	trades, err := s.ListPositionTrades(ctx, code)
	if err != nil {
		return err
	}
	prof, _ := s.GetAccountProfile(ctx)
	today := market.ShanghaiNow().Format("2006-01-02")
	sum := portfolio.ComputePositionSummary(code, trades, today, 0, 0, prof)

	var (
		existingName string
		existingNote string
		exists       bool
	)
	err = s.db.QueryRowContext(ctx, "SELECT name, entry_note FROM user_watchlist WHERE code=?", code).Scan(&existingName, &existingNote)
	if err == nil {
		exists = true
	} else if !errors.Is(err, sql.ErrNoRows) {
		return err
	}

	if sum == nil || sum.TotalShares <= 0 {
		if exists {
			_, err = s.db.ExecContext(ctx, `
				UPDATE user_watchlist SET status=?, cost_price=0, updated_ns=? WHERE code=?`,
				WatchlistStatusWatching, time.Now().UnixNano(), code)
			return err
		}
		return nil
	}

	name := strings.TrimSpace(existingName)
	if name == "" {
		name = strings.TrimSpace(fallbackName)
	}
	if name == "" {
		name = code
	}
	_, err = s.UpsertWatchlist(ctx, market.WatchlistItem{
		Code:      code,
		Market:    market.MarketPrefix(code),
		Name:      name,
		Status:    WatchlistStatusHolding,
		CostPrice: sum.AvgCost,
		EntryNote: existingNote,
	})
	return err
}

func normalizeTradeTime(raw string) (string, string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		now := market.ShanghaiNow()
		return now.Format(tradeTimeLayout), now.Format("2006-01-02"), nil
	}
	cleaned := strings.ReplaceAll(raw, "T", " ")
	layouts := []string{
		"2006-01-02 15:04:05",
		"2006-01-02 15:04",
		"2006-01-02",
	}
	for _, layout := range layouts {
		if parsed, err := time.Parse(layout, cleaned); err == nil {
			if layout == "2006-01-02" {
				parsed = time.Date(parsed.Year(), parsed.Month(), parsed.Day(), 9, 30, 0, 0, parsed.Location())
			}
			return parsed.Format(tradeTimeLayout), parsed.Format("2006-01-02"), nil
		}
	}
	return "", "", fmt.Errorf("操作时间格式无效，请使用 YYYY-MM-DD HH:MM:SS")
}

func truncateRunes(s string, maxRunes int) string {
	if utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	return string([]rune(s)[:maxRunes])
}

func newTradeID() string {
	var buf [6]byte
	_, _ = rand.Read(buf[:])
	return "tr-" + hex.EncodeToString(buf[:])
}
