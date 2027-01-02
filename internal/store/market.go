package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"stock-dojo/internal/knowledge"
	"stock-dojo/internal/market"
)

// defaultRecentBarsLimit 为历史日 K 缓存查询的默认最大交易日数。
const defaultRecentBarsLimit = 20

func decodeStringSlice(raw, field string) ([]string, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	var out []string
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		return nil, fmt.Errorf("解析股票缓存字段 %s: %w", field, err)
	}
	return out, nil
}

// GetStock 按 6 位股票代码读取本地缓存的静态信息；不存在时返回 knowledge.ErrMissing。
func (s *Store) GetStock(ctx context.Context, code string) (market.StockInfo, error) {
	var info market.StockInfo
	var aliasesRaw, conceptsRaw string
	err := s.db.QueryRowContext(ctx, `
		SELECT code, market, name, aliases_json, industry, concepts_json, profile, updated_ns
		FROM stock_registry WHERE code=?`, code).
		Scan(&info.Code, &info.Market, &info.Name, &aliasesRaw, &info.Industry, &conceptsRaw, &info.Profile, &info.UpdatedNS)
	if errors.Is(err, sql.ErrNoRows) {
		return market.StockInfo{}, knowledge.ErrMissing
	}
	if err != nil {
		return market.StockInfo{}, err
	}
	if info.Aliases, err = decodeStringSlice(aliasesRaw, "aliases_json"); err != nil {
		return market.StockInfo{}, err
	}
	if info.Concepts, err = decodeStringSlice(conceptsRaw, "concepts_json"); err != nil {
		return market.StockInfo{}, err
	}
	return info, nil
}

// FindStockByNameOrAlias 按正式简称或已沉淀的别名查找本地码表。
func (s *Store) FindStockByNameOrAlias(ctx context.Context, query string) (market.StockInfo, error) {
	target := strings.TrimSpace(query)
	if target == "" {
		return market.StockInfo{}, knowledge.ErrMissing
	}
	var code string
	err := s.db.QueryRowContext(ctx, "SELECT code FROM stock_registry WHERE name=? LIMIT 1", target).Scan(&code)
	if err == nil {
		return s.GetStock(ctx, code)
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return market.StockInfo{}, err
	}
	all, err := s.ListStocks(ctx)
	if err != nil {
		return market.StockInfo{}, err
	}
	for _, item := range all {
		if slices.Contains(item.Aliases, target) {
			return item, nil
		}
	}
	return market.StockInfo{}, knowledge.ErrMissing
}

// ListStocks 读取本地码表中的全部股票，供轻量文本扫描直接匹配名称与别名。
func (s *Store) ListStocks(ctx context.Context) ([]market.StockInfo, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT code, market, name, aliases_json, industry, concepts_json, profile, updated_ns
		FROM stock_registry ORDER BY updated_ns DESC, code`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var list []market.StockInfo
	for rows.Next() {
		var info market.StockInfo
		var aliasesRaw, conceptsRaw string
		if err := rows.Scan(&info.Code, &info.Market, &info.Name, &aliasesRaw, &info.Industry, &conceptsRaw, &info.Profile, &info.UpdatedNS); err != nil {
			return nil, err
		}
		if info.Aliases, err = decodeStringSlice(aliasesRaw, "aliases_json"); err != nil {
			return nil, err
		}
		if info.Concepts, err = decodeStringSlice(conceptsRaw, "concepts_json"); err != nil {
			return nil, err
		}
		list = append(list, info)
	}
	return list, rows.Err()
}

// UpsertStock 合并写入股票静态信息，保留已有别名、行业和主营画像而不轻易清空。
func (s *Store) UpsertStock(ctx context.Context, info market.StockInfo) error {
	if strings.TrimSpace(info.Code) == "" || strings.TrimSpace(info.Name) == "" {
		return errors.New("股票代码和名称不能为空")
	}
	existing, err := s.GetStock(ctx, info.Code)
	if err != nil && !errors.Is(err, knowledge.ErrMissing) {
		return err
	}
	if err == nil {
		if info.Market == "" {
			info.Market = existing.Market
		}
		if info.Industry == "" {
			info.Industry = existing.Industry
		}
		if len(info.Concepts) == 0 {
			info.Concepts = existing.Concepts
		}
		if info.Profile == "" {
			info.Profile = existing.Profile
		}
		for _, alias := range existing.Aliases {
			if alias != "" && alias != info.Name && !slices.Contains(info.Aliases, alias) {
				info.Aliases = append(info.Aliases, alias)
			}
		}
	}
	cleanedAliases := make([]string, 0, len(info.Aliases))
	for _, a := range info.Aliases {
		a = strings.TrimSpace(a)
		if a != "" && a != info.Name && !slices.Contains(cleanedAliases, a) {
			cleanedAliases = append(cleanedAliases, a)
		}
	}
	aliasesJSON, err := json.Marshal(cleanedAliases)
	if err != nil {
		return err
	}
	conceptsJSON, err := json.Marshal(info.Concepts)
	if err != nil {
		return err
	}
	if info.UpdatedNS <= 0 {
		info.UpdatedNS = time.Now().UnixNano()
	}
	_, err = s.db.ExecContext(ctx, `
		INSERT INTO stock_registry(code, market, name, aliases_json, industry, concepts_json, profile, updated_ns)
		VALUES(?,?,?,?,?,?,?,?)
		ON CONFLICT(code) DO UPDATE SET
			market=excluded.market,
			name=excluded.name,
			aliases_json=excluded.aliases_json,
			industry=excluded.industry,
			concepts_json=excluded.concepts_json,
			profile=excluded.profile,
			updated_ns=excluded.updated_ns`,
		info.Code, info.Market, info.Name, string(aliasesJSON), info.Industry, string(conceptsJSON), info.Profile, info.UpdatedNS)
	return err
}

// AddStockAlias 为已存在股票追加一个核验过的俗称或简称别名，避免后续再次询问模型。
func (s *Store) AddStockAlias(ctx context.Context, code, alias string) error {
	alias = strings.TrimSpace(alias)
	if alias == "" {
		return nil
	}
	info, err := s.GetStock(ctx, code)
	if err != nil {
		return err
	}
	if alias == info.Name || slices.Contains(info.Aliases, alias) {
		return nil
	}
	info.Aliases = append(info.Aliases, alias)
	info.UpdatedNS = time.Now().UnixNano()
	return s.UpsertStock(ctx, info)
}

// GetRecentBars 按日期升序返回最近 limit 根已缓存的收盘日 K 线。
func (s *Store) GetRecentBars(ctx context.Context, code string, limit int) ([]market.DailyBar, error) {
	if limit <= 0 {
		limit = defaultRecentBarsLimit
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT trade_date, open, close, high, low, volume, amount, pct_chg, turnover
		FROM stock_daily_cache WHERE code=? ORDER BY trade_date DESC LIMIT ?`, code, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var bars []market.DailyBar
	for rows.Next() {
		var b market.DailyBar
		if err := rows.Scan(&b.TradeDate, &b.Open, &b.Close, &b.High, &b.Low, &b.Volume, &b.Amount, &b.PctChg, &b.Turnover); err != nil {
			return nil, err
		}
		bars = append(bars, b)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	slices.Reverse(bars)
	return bars, nil
}

// GetRecentBarsBatch 批量按日期升序返回多只股票最近 limit 根已缓存的收盘日 K 线，避免逐股 N+1 查询。
func (s *Store) GetRecentBarsBatch(ctx context.Context, codes []string, limit int) (map[string][]market.DailyBar, error) {
	if limit <= 0 {
		limit = defaultRecentBarsLimit
	}
	out := make(map[string][]market.DailyBar, len(codes))
	if len(codes) == 0 {
		return out, nil
	}
	// 按批切分 IN 条件，控制 SQLite 变量数量上限。
	const chunkSize = 200
	for chunk := range slices.Chunk(codes, chunkSize) {
		placeholders := strings.TrimSuffix(strings.Repeat("?,", len(chunk)), ",")
		args := make([]any, 0, len(chunk)+1)
		for _, code := range chunk {
			args = append(args, code)
		}
		args = append(args, limit)
		query := fmt.Sprintf(`
			SELECT code, trade_date, open, close, high, low, volume, amount, pct_chg, turnover
			FROM (
				SELECT code, trade_date, open, close, high, low, volume, amount, pct_chg, turnover,
				       ROW_NUMBER() OVER (PARTITION BY code ORDER BY trade_date DESC) AS rn
				FROM stock_daily_cache
				WHERE code IN (%s)
			)
			WHERE rn <= ?
			ORDER BY code, trade_date ASC`, placeholders)
		rows, err := s.db.QueryContext(ctx, query, args...)
		if err != nil {
			return nil, fmt.Errorf("批量查询日 K 缓存: %w", err)
		}
		for rows.Next() {
			var code string
			var b market.DailyBar
			if err := rows.Scan(&code, &b.TradeDate, &b.Open, &b.Close, &b.High, &b.Low, &b.Volume, &b.Amount, &b.PctChg, &b.Turnover); err != nil {
				rows.Close()
				return nil, err
			}
			out[code] = append(out[code], b)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, err
		}
		rows.Close()
	}
	return out, nil
}

// SaveDailyBars 批量持久化已收盘的历史日 K 线（同一交易日幂等更新）。
func (s *Store) SaveDailyBars(ctx context.Context, code string, bars []market.DailyBar) error {
	if code == "" || len(bars) == 0 {
		return nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, b := range bars {
		if b.TradeDate == "" {
			continue
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO stock_daily_cache(code, trade_date, open, close, high, low, volume, amount, pct_chg, turnover)
			VALUES(?,?,?,?,?,?,?,?,?,?)
			ON CONFLICT(code, trade_date) DO UPDATE SET
				open=excluded.open, close=excluded.close, high=excluded.high, low=excluded.low,
				volume=excluded.volume, amount=excluded.amount, pct_chg=excluded.pct_chg, turnover=excluded.turnover`,
			code, b.TradeDate, b.Open, b.Close, b.High, b.Low, b.Volume, b.Amount, b.PctChg, b.Turnover); err != nil {
			return err
		}
	}
	return tx.Commit()
}
