package market

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// fetchConcepts 拉取个股所属行业与概念板块涨跌，并过滤融资融券等非题材干扰标签。
func (c *Client) fetchConcepts(ctx context.Context, stock StockInfo) ([]SectorQuote, error) {
	secid := EastMoneySecID(stock.Code, stock.Market)
	endpoint := fmt.Sprintf("https://push2.eastmoney.com/api/qt/slist/get?spt=3&pi=0&pz=10&po=1&np=1&fields=f12,f14,f3&secid=%s", secid)
	raw, err := c.observedGet(ctx, "eastmoney", "stock_concepts", stock.Code, endpoint)
	if err != nil {
		return nil, err
	}
	var resp struct {
		Data *struct {
			Diff []struct {
				F12 string  `json:"f12"` // 东财板块代码字段
				F14 string  `json:"f14"` // 东财板块名称字段
				F3  float64 `json:"f3"`  // 东财涨跌百分比字段
			} `json:"diff"` // 列表行情对应的记录集合
		} `json:"data"` // 接口的结构化业务数据
	}
	if err := json.Unmarshal(raw, &resp); err != nil || resp.Data == nil {
		return nil, errors.New("概念板块数据为空")
	}
	out := make([]SectorQuote, 0, len(resp.Data.Diff))
	for _, item := range resp.Data.Diff {
		name := strings.TrimSpace(item.F14)
		// 过滤泛概念干扰项（如融资融券、深股通、转融券等），突出真正题材与行业板块。
		if name == "" || strings.Contains(name, "融券") || strings.Contains(name, "股通") || strings.Contains(name, "富时") || strings.Contains(name, "MSCI") || strings.Contains(name, "标准普尔") || strings.Contains(name, "板块") && strings.HasPrefix(name, "昨日") {
			continue
		}
		out = append(out, SectorQuote{
			Code:   item.F12,
			Name:   name,
			PctChg: round2(item.F3 / 100),
		})
		if len(out) >= 6 {
			break
		}
	}
	return out, nil
}

// FetchHotSectors 拉取当日领涨行业或概念板块排行（自动过滤融资融券、昨日连板等非主线干扰标签）。
func (c *Client) FetchHotSectors(ctx context.Context, kind string, limit int) ([]HotSector, error) {
	if limit <= 0 {
		limit = 8
	}
	fs := "m:90+t:2+f:!50"
	label := "industry"
	if kind == "concept" {
		fs = "m:90+t:3+f:!50"
		label = "concept"
	}
	fetchSize := min(limit*3, 40)
	endpoint := fmt.Sprintf("https://push2.eastmoney.com/api/qt/clist/get?pn=1&pz=%d&po=1&np=1&fltt=2&invt=2&fid=f3&fs=%s&fields=f12,f14,f3,f62,f128,f140,f136", fetchSize, fs)
	raw, err := c.observedGet(ctx, "eastmoney", "hot_sectors_"+label, fmt.Sprintf("top=%d", limit), endpoint)
	if err != nil {
		return nil, err
	}
	var resp struct {
		Data *struct {
			Diff []struct {
				Code       string `json:"f12"`  // 对应的业务状态码或标的标识
				Name       string `json:"f14"`  // 对象名称或证券简称
				PctChg     any    `json:"f3"`   // 相对昨收的涨跌百分比
				MainFlow   any    `json:"f62"`  // 供应商返回的主力流入金额
				LeaderName string `json:"f128"` // 该板块代表股简称
				LeaderCode string `json:"f140"` // 该板块代表股证券代码
				LeaderPct  any    `json:"f136"` // 代表股的涨跌百分比
			} `json:"diff"` // 列表行情对应的记录集合
		} `json:"data"` // 接口的结构化业务数据
	}
	if err := json.Unmarshal(raw, &resp); err != nil || resp.Data == nil {
		return nil, errors.New("板块排行数据为空")
	}
	out := make([]HotSector, 0, limit)
	for _, item := range resp.Data.Diff {
		name := strings.TrimSpace(item.Name)
		if isNoiseSectorName(name) {
			continue
		}
		out = append(out, HotSector{
			Code:         item.Code,
			Name:         name,
			Kind:         label,
			PctChg:       round2(anyToFloat(item.PctChg)),
			MainFlowYi:   round2(anyToFloat(item.MainFlow) / 1e8),
			LeaderCode:   ExtractCode(item.LeaderCode),
			LeaderName:   strings.TrimSpace(item.LeaderName),
			LeaderPctChg: round2(anyToFloat(item.LeaderPct)),
		})
		if len(out) >= limit {
			break
		}
	}
	return out, nil
}

func isNoiseSectorName(name string) bool {
	if name == "" {
		return true
	}
	noise := []string{
		"昨日", "融资融券", "融券", "股通", "富时", "MSCI", "标准普尔",
		"百元股", "证金", "转债", "股权激励", "预盈", "预亏", "HS300",
		"上证", "深成", "中证", "创业板综", "破净", "高股息", "基金重仓",
		"机构重仓", "QFII", "社保重仓", "沪股通", "深股通", "ST股", "次新",
	}
	for _, kw := range noise {
		if strings.Contains(name, kw) {
			return true
		}
	}
	return false
}

// FetchSectorTopStocks 拉取指定板块内按涨幅与资金活跃度排名的前排个股，用于捕捉主线前排与趋势低吸候选。
func (c *Client) FetchSectorTopStocks(ctx context.Context, sectorCode, sectorName string, limit int) ([]PoolStock, error) {
	if sectorCode == "" {
		return nil, nil
	}
	if limit <= 0 {
		limit = 8
	}
	endpoint := fmt.Sprintf("https://push2.eastmoney.com/api/qt/clist/get?pn=1&pz=%d&po=1&np=1&fltt=2&invt=2&fid=f3&fs=b:%s+f:!50&fields=f2,f3,f6,f8,f9,f10,f12,f13,f14,f15,f16,f17,f18,f21,f62,f100", limit, sectorCode)
	raw, err := c.observedGet(ctx, "eastmoney", "sector_stocks", sectorName, endpoint)
	if err != nil {
		return nil, err
	}
	list, err := parseEMQuoteDiff(raw)
	if err != nil {
		return nil, err
	}
	for i := range list {
		list[i].SectorName = sectorName
		list[i].Sources = []string{"hot_sectors"}
	}
	return list, nil
}

// FetchMarketRanking 拉取全市场多维度排行榜（amount_top / main_flow_top / momentum_top / turnover_top / value_top）。
func (c *Client) FetchMarketRanking(ctx context.Context, kind string, limit int) ([]PoolStock, error) {
	if limit <= 0 {
		limit = 40
	}
	fid := "f6"
	switch kind {
	case "main_flow_top":
		fid = "f62"
	case "momentum_top":
		fid = "f3"
	case "turnover_top":
		fid = "f8"
	case "value_top":
		fid = "f21"
	default:
		kind = "amount_top"
		fid = "f6"
	}
	endpoint := fmt.Sprintf("https://push2.eastmoney.com/api/qt/clist/get?pn=1&pz=%d&po=1&np=1&fltt=2&invt=2&fid=%s&fs=m:0+t:6,m:0+t:80,m:1+t:2,m:1+t:23&fields=f2,f3,f6,f8,f9,f10,f12,f13,f14,f15,f16,f17,f18,f21,f62,f100", limit, fid)
	raw, err := c.observedGet(ctx, "eastmoney", "ranking_"+kind, fmt.Sprintf("top=%d", limit), endpoint)
	if err != nil {
		return nil, err
	}
	list, err := parseEMQuoteDiff(raw)
	if err != nil {
		return nil, err
	}
	for i := range list {
		list[i].Sources = []string{kind}
	}
	return list, nil
}
