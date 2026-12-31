package market

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"strings"
)

// MarketPrefix 根据 6 位 A 股代码推断交易所前缀（sh / sz / bj）。
func MarketPrefix(code string) string {
	switch {
	case strings.HasPrefix(code, "6"), strings.HasPrefix(code, "900"):
		return "sh"
	case strings.HasPrefix(code, "4"), strings.HasPrefix(code, "8"), strings.HasPrefix(code, "92"):
		return "bj"
	default:
		return "sz"
	}
}

// SearchStock 优先通过同花顺扶摇（若已配置），否则通过东方财富公开建议接口按代码或名称反查真实 A 股信息。
// SearchStock 按代码或简称查找 A 股标的，扶摇无有效结果时查询东财。
func (c *Client) SearchStock(ctx context.Context, keyword string) ([]StockInfo, error) {
	keyword = strings.TrimSpace(keyword)
	if keyword == "" {
		return nil, nil
	}
	if c.HasFuyao() {
		if hits, err := c.fuyaoSearchStock(ctx, keyword); err == nil && len(hits) > 0 {
			return hits, nil
		}
	}
	return c.fetchEMStockMatches(ctx, keyword)
}

// ResolveStockQuick 优先查询本地码表，未命中则查询行情源并回写辨认出的标的。
func (c *Client) ResolveStockQuick(ctx context.Context, query string, store RegistryStore) (StockInfo, error) {
	query = strings.TrimSpace(query)
	if query == "" {
		return StockInfo{}, errors.New("请输入 6 位股票代码或股票简称")
	}
	if store != nil {
		if code := ExtractCode(query); code != "" {
			if info, err := store.GetStock(ctx, code); err == nil && info.Name != "" {
				return info, nil
			}
		}
		if info, err := store.FindStockByNameOrAlias(ctx, query); err == nil && info.Code != "" {
			return info, nil
		}
	}
	hits, err := c.SearchStock(ctx, query)
	if err != nil {
		return StockInfo{}, fmt.Errorf("查询公开股票码表失败: %w", err)
	}
	if len(hits) == 0 {
		return StockInfo{}, fmt.Errorf("未找到与 %q 匹配的 A 股标的", query)
	}
	picked := hits[0]
	for _, h := range hits {
		if h.Code == query || h.Name == query {
			picked = h
			break
		}
	}
	if store != nil {
		if query != picked.Code && query != picked.Name && len([]rune(query)) >= 2 && len([]rune(query)) <= 12 {
			picked.Aliases = []string{query}
		}
		if err := store.UpsertStock(ctx, picked); err != nil {
			slog.Warn("自选录入回写本地码表失败", "code", picked.Code, "error", err)
		}
	}
	return picked, nil
}

var stockCodePattern = regexp.MustCompile(`(?:^|[^0-9])([036]\d{5}|[489]\d{5})(?:$|[^0-9])`)

// ExtractCode 从自然语言文本中提取首个符合沪深北交易所号段规则的 6 位 A 股代码。
func ExtractCode(text string) string {
	matches := stockCodePattern.FindAllStringSubmatch(text, -1)
	for _, m := range matches {
		code := m[1]
		if isLikelyAShareCode(code) {
			return code
		}
	}
	return ""
}

func isLikelyAShareCode(code string) bool {
	if len(code) != 6 {
		return false
	}
	switch {
	case strings.HasPrefix(code, "000"), strings.HasPrefix(code, "001"), strings.HasPrefix(code, "002"), strings.HasPrefix(code, "003"):
		return true
	case strings.HasPrefix(code, "300"), strings.HasPrefix(code, "301"):
		return true
	case strings.HasPrefix(code, "600"), strings.HasPrefix(code, "601"), strings.HasPrefix(code, "603"), strings.HasPrefix(code, "605"):
		return true
	case strings.HasPrefix(code, "688"), strings.HasPrefix(code, "689"):
		return true
	case strings.HasPrefix(code, "430"), strings.HasPrefix(code, "83"), strings.HasPrefix(code, "87"), strings.HasPrefix(code, "920"):
		return true
	default:
		return false
	}
}
