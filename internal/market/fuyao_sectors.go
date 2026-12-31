package market

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"

	"stock-dojo/internal/utils"
)

type cachedHotSectors struct {
	items     []HotSector // 最近一次有效板块榜单
	expiresAt time.Time   // 板块榜单缓存的截止时间
}

type cachedTHSIndustries struct {
	items     []thsIndexItem // 用于匹配行业的同花顺指数目录
	expiresAt time.Time      // 指数目录缓存的截止时间
}

type thsIndexItem struct {
	THSCode string `json:"thscode"` // 同花顺行业指数代码
	Name    string `json:"name"`    // 同花顺行业名称
}

// FetchFuyaoHotIndustries 基于同花顺官方行业指数目录（12h 缓存）与批量指数快照计算当日领涨主线行业榜。
func (c *Client) FetchFuyaoHotIndustries(ctx context.Context, limit int) ([]HotSector, error) {
	if !c.HasFuyao() {
		return nil, errors.New("未启用扶摇数据源")
	}
	if limit <= 0 {
		limit = 10
	}
	now := ShanghaiNow()
	c.mu.Lock()
	if c.hotIndCache != nil && now.Before(c.hotIndCache.expiresAt) {
		cached := slices.Clone(c.hotIndCache.items)
		c.mu.Unlock()
		if len(cached) > limit {
			cached = cached[:limit]
		}
		c.metrics.Observe(ctx, utils.CallObservation{
			Provider: "fuyao",
			Endpoint: "industry_snapshot",
			Target:   "cache",
			Cached:   true,
		})
		return cached, nil
	}
	var catalog []thsIndexItem
	if c.thsIndustryCache != nil && now.Before(c.thsIndustryCache.expiresAt) {
		catalog = slices.Clone(c.thsIndustryCache.items)
	}
	c.mu.Unlock()

	if len(catalog) == 0 {
		raw, err := c.fuyaoGet(ctx, "ths_index_list", "industry", "/api/a-share-index/catalog/ths-index-list?tag=industry")
		if err != nil {
			return nil, err
		}
		var data struct {
			Item []thsIndexItem `json:"item"` // 当前端点返回的单项或数组
		}
		if err := json.Unmarshal(raw, &data); err != nil || len(data.Item) == 0 {
			return nil, errors.New("扶摇行业指数目录为空")
		}
		catalog = data.Item
		c.mu.Lock()
		c.thsIndustryCache = &cachedTHSIndustries{items: slices.Clone(catalog), expiresAt: now.Add(12 * time.Hour)}
		c.mu.Unlock()
	}

	nameByCode := make(map[string]string, len(catalog))
	// 优先仅拉取 881xxx.TI 主力行业指数（约 76 个，与 ths-index-list-by-stock 个股行业口径 100% 一致，仅需 2 次快照请求）。
	var filtered []thsIndexItem
	for _, it := range catalog {
		if strings.HasPrefix(it.THSCode, "881") && !isNoiseSectorName(it.Name) {
			filtered = append(filtered, it)
		}
	}
	if len(filtered) == 0 {
		filtered = catalog
	}
	chunks := make([][]string, 0, (len(filtered)+59)/60)
	for i := 0; i < len(filtered); i += 60 {
		end := min(i+60, len(filtered))
		chunk := make([]string, 0, end-i)
		for _, it := range filtered[i:end] {
			if it.THSCode == "" || isNoiseSectorName(it.Name) {
				continue
			}
			nameByCode[it.THSCode] = strings.TrimSpace(it.Name)
			chunk = append(chunk, it.THSCode)
		}
		if len(chunk) > 0 {
			chunks = append(chunks, chunk)
		}
	}

	res, _ := utils.RunBatch(
		ctx,
		utils.BatchOptions{Name: "fuyao_industry_snapshots", Workers: min(3, len(chunks)), Quiet: true},
		chunks,
		func(ch []string, idx int) string { return fmt.Sprintf("ind_%d(%d)", idx, len(ch)) },
		func(taskCtx context.Context, ch []string) ([]HotSector, error) {
			path := "/api/a-share-index/prices/snapshot?thscodes=" + url.QueryEscape(strings.Join(ch, ","))
			raw, err := c.fuyaoGet(taskCtx, "industry_snapshot", fmt.Sprintf("batch=%d", len(ch)), path)
			if err != nil {
				return nil, err
			}
			var data struct {
				Item []struct {
					THSCode  string  `json:"thscode"`                // 同花顺证券或指数标准代码
					PctChg   float64 `json:"price_change_ratio_pct"` // 相对昨收的涨跌百分比
					Turnover float64 `json:"turnover"`               // 行情换手指标
				} `json:"item"` // 当前端点返回的单项或数组
			}
			if err := json.Unmarshal(raw, &data); err != nil {
				return nil, err
			}
			out := make([]HotSector, 0, len(data.Item))
			for _, it := range data.Item {
				name := nameByCode[it.THSCode]
				if name == "" {
					continue
				}
				out = append(out, HotSector{
					Code:   it.THSCode,
					Name:   name,
					Kind:   "industry",
					PctChg: round2(it.PctChg),
				})
			}
			return out, nil
		},
	)

	var all []HotSector
	for _, r := range res {
		if r.Err == nil {
			all = append(all, r.Value...)
		}
	}
	if len(all) == 0 {
		return nil, errors.New("扶摇行业指数快照为空")
	}
	slices.SortFunc(all, func(a, b HotSector) int {
		if a.PctChg != b.PctChg {
			if a.PctChg > b.PctChg {
				return -1
			}
			return 1
		}
		return strings.Compare(a.Name, b.Name)
	})
	indTTL := 30 * time.Second
	if SessionState(now) == "盘后收盘" {
		indTTL = 5 * time.Minute
	}
	c.mu.Lock()
	c.hotIndCache = &cachedHotSectors{items: slices.Clone(all), expiresAt: now.Add(indTTL)}
	c.mu.Unlock()
	if len(all) > limit {
		all = all[:limit]
	}
	return all, nil
}

// FetchFuyaoStockIndustries 批量反查个股所属同花顺行业名（静态属性进程内缓存复用，仅对新出现标的请求接口）。
func (c *Client) FetchFuyaoStockIndustries(ctx context.Context, codes []string) (map[string]string, error) {
	if !c.HasFuyao() || len(codes) == 0 {
		return nil, nil
	}
	out := make(map[string]string, len(codes))
	seen := map[string]bool{}
	thsList := make([]string, 0, min(len(codes), 100))

	c.mu.Lock()
	for _, raw := range codes {
		code := ExtractCode(raw)
		if code == "" || seen[code] {
			continue
		}
		seen[code] = true
		if c.stockIndMap != nil {
			if ind, ok := c.stockIndMap[code]; ok && ind != "" {
				out[code] = ind
				continue
			}
		}
		if len(thsList) < 100 {
			thsList = append(thsList, FuyaoTHSCode(code, ""))
		}
	}
	c.mu.Unlock()

	if len(thsList) == 0 {
		return out, nil
	}
	path := "/api/a-share-index/constituents/ths-index-list-by-stock?type=industry&thscode=" + url.QueryEscape(strings.Join(thsList, ","))
	raw, err := c.fuyaoGet(ctx, "stock_industries", fmt.Sprintf("batch=%d", len(thsList)), path)
	if err != nil {
		if len(out) > 0 {
			return out, nil
		}
		return nil, err
	}
	var data struct {
		Item []struct {
			THSCode   string `json:"thscode"` // 同花顺证券或指数标准代码
			IndexList []struct {
				Name string `json:"name"` // 对象名称或证券简称
			} `json:"index_list"` // 供应商返回的指数目录
		} `json:"item"` // 当前端点返回的单项或数组
	}
	if err := json.Unmarshal(raw, &data); err != nil {
		return out, err
	}
	c.mu.Lock()
	if c.stockIndMap == nil {
		c.stockIndMap = map[string]string{}
	}
	for _, grp := range data.Item {
		code := ExtractCode(grp.THSCode)
		if code == "" || len(grp.IndexList) == 0 {
			continue
		}
		if name := strings.TrimSpace(grp.IndexList[0].Name); name != "" {
			out[code] = name
			c.stockIndMap[code] = name
		}
	}
	c.mu.Unlock()
	return out, nil
}
