package market

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"sync"
)

func (c *Client) fetchEMDragonTiger(ctx context.Context, code string) ([]DragonTigerItem, error) {
	filter := url.QueryEscape(fmt.Sprintf(`(SECURITY_CODE="%s")`, code))
	endpoint := "https://datacenter-web.eastmoney.com/api/data/v1/get?reportName=RPT_DAILYBILLBOARD_DETAILSNEW&columns=SECURITY_CODE,TRADE_DATE,EXPLANATION,BILLBOARD_NET_AMT,BILLBOARD_BUY_AMT&pageNumber=1&pageSize=3&sortColumns=TRADE_DATE&sortTypes=-1&filter=" + filter
	raw, err := c.observedGet(ctx, "eastmoney", "dragon_tiger", code, endpoint)
	if err != nil {
		return nil, err
	}
	var resp struct {
		Result *struct {
			Data []struct {
				TradeDate string  `json:"TRADE_DATE"`        // 对应上海市场的交易日
				Reason    string  `json:"EXPLANATION"`       // 供应商、规则或模型给出的原因
				NetAmt    float64 `json:"BILLBOARD_NET_AMT"` // 龙虎榜披露的净买入金额
				BuyAmt    float64 `json:"BILLBOARD_BUY_AMT"` // 龙虎榜披露的买入金额
			} `json:"data"` // 接口的结构化业务数据
		} `json:"result"` // 供应商请求的结果包
	}
	if err := json.Unmarshal(raw, &resp); err != nil || resp.Result == nil {
		return nil, nil
	}
	cutoff := ShanghaiNow().AddDate(0, 0, -45).Format("2006-01-02")
	var out []DragonTigerItem
	for _, row := range resp.Result.Data {
		d := row.TradeDate
		if len(d) >= 10 {
			d = d[:10]
		}
		if d < cutoff {
			continue
		}
		out = append(out, DragonTigerItem{
			TradeDate:   d,
			Reason:      strings.TrimSpace(row.Reason),
			NetBuyWan:   round2(row.NetAmt / 1e4),
			BuyTotalWan: round2(row.BuyAmt / 1e4),
		})
	}
	return out, nil
}

func (c *Client) fetchEMNews(ctx context.Context, stock StockInfo) ([]NewsItem, error) {
	var (
		wg   sync.WaitGroup
		anns []NewsItem
		cms  []NewsItem
	)
	wg.Add(2)
	go func() {
		defer wg.Done()
		endpoint := fmt.Sprintf("https://np-anotice-stock.eastmoney.com/api/security/ann?sr=-1&page_size=4&page_index=1&ann_type=A&stock_list=%s", stock.Code)
		raw, err := c.observedGet(ctx, "eastmoney", "stock_notices", stock.Code, endpoint)
		if err != nil {
			return
		}
		var resp struct {
			Data struct {
				List []struct {
					Title      string `json:"title"`       // 资讯、资料或对话的显示标题
					NoticeDate string `json:"notice_date"` // 公告实际披露日期
				} `json:"list"` // 本页业务条目列表
			} `json:"data"` // 接口的结构化业务数据
		}
		if json.Unmarshal(raw, &resp) == nil {
			for _, item := range resp.Data.List {
				d := item.NoticeDate
				if len(d) >= 10 {
					d = d[:10]
				}
				if title := strings.TrimSpace(item.Title); title != "" {
					anns = append(anns, NewsItem{Title: title, PublishedAt: d, Kind: "公告"})
				}
			}
		}
	}()
	go func() {
		defer wg.Done()
		kw := stock.Name
		if kw == "" {
			kw = stock.Code
		}
		paramJSON, _ := json.Marshal(map[string]any{
			"uid": "", "keyword": kw, "type": []string{"cmsArticleWebOld"},
			"client": "web", "clientType": "web", "clientVersion": "curr",
			"param": map[string]any{
				"cmsArticleWebOld": map[string]any{
					"searchScope": "default", "sort": "default", "pageIndex": 1, "pageSize": 5, "preTag": "", "postTag": "",
				},
			},
		})
		endpoint := "https://search-api-web.eastmoney.com/search/jsonp?cb=j&param=" + url.QueryEscape(string(paramJSON))
		raw, err := c.observedGet(ctx, "eastmoney", "stock_news", kw, endpoint)
		if err != nil {
			return
		}
		text := strings.TrimSpace(string(raw))
		if idx := strings.IndexByte(text, '('); idx >= 0 && strings.HasSuffix(text, ")") {
			text = text[idx+1 : len(text)-1]
		}
		var resp struct {
			Result struct {
				Articles []struct {
					Title string `json:"title"` // 资讯、资料或对话的显示标题
					Date  string `json:"date"`  // 该条记录所属的日期或发布时间
				} `json:"cmsArticleWebOld"` // 资讯检索返回的文章条目
			} `json:"result"` // 供应商请求的结果包
		}
		if json.Unmarshal([]byte(text), &resp) == nil {
			for _, item := range resp.Result.Articles {
				d := item.Date
				if len(d) >= 10 {
					d = d[:10]
				}
				if title := strings.TrimSpace(item.Title); title != "" {
					cms = append(cms, NewsItem{Title: title, PublishedAt: d, Kind: "资讯"})
				}
			}
		}
	}()
	wg.Wait()

	seen := map[string]bool{}
	var merged []NewsItem
	for _, item := range append(anns, cms...) {
		if seen[item.Title] {
			continue
		}
		seen[item.Title] = true
		merged = append(merged, item)
		if len(merged) >= 6 {
			break
		}
	}
	return merged, nil
}
