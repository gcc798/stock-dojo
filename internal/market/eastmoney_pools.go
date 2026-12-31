package market

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"time"

	"stock-dojo/internal/utils"
)

const defaultPoolPageSize = 80 // 东财当日涨停池单页上限

// emTopicEntry 兼容东财专题池（涨停/炸板/强势池）字段在数字与字符串间漂移的实际响应格式（如 fbt 既可能是 93512 也可能是 "093512"）。
type emTopicEntry struct {
	Code          string `json:"c"`
	Market        any    `json:"m"`
	Name          string `json:"n"`
	PriceMilli    any    `json:"p"`
	PctChg        any    `json:"zdp"`
	Amount        any    `json:"amount"`
	FloatCap      any    `json:"ltsz"`
	TurnoverRatio any    `json:"turnoverratio"`
	TurnoverHS    any    `json:"hs"`
	SealFund      any    `json:"fund"`
	FirstSealTime any    `json:"fbt"`
	LBC           any    `json:"lbc"`
	ZBC           any    `json:"zbc"`
	HYBK          string `json:"hybk"`
}

func (p emTopicEntry) toPoolStock(source string, isLimitUp, isBroken bool) PoolStock {
	code := ExtractCode(p.Code)
	if code == "" {
		return PoolStock{}
	}
	mktCode := anyToInt(p.Market)
	mkt := MarketPrefix(code)
	if mktCode == 1 {
		mkt = "sh"
	} else if mktCode == 0 && (strings.HasPrefix(code, "0") || strings.HasPrefix(code, "3")) {
		mkt = "sz"
	}
	turnover := anyToFloat(p.TurnoverRatio)
	if turnover == 0 {
		turnover = anyToFloat(p.TurnoverHS)
	}
	price := round2(anyToFloat(p.PriceMilli) / 1000)
	pctChg := anyToFloat(p.PctChg)
	prevClose := 0.0
	if price > 0 && pctChg > -99 {
		prevClose = round2(price / (1 + pctChg/100))
	}
	return PoolStock{
		Code:              code,
		Market:            mkt,
		Name:              strings.TrimSpace(p.Name),
		Price:             price,
		PrevClose:         prevClose,
		PctChg:            round2(pctChg),
		Turnover:          round2(turnover),
		AmountYi:          round2(anyToFloat(p.Amount) / 1e8),
		MarketCapYi:       round2(anyToFloat(p.FloatCap) / 1e8),
		Industry:          strings.TrimSpace(p.HYBK),
		SectorName:        strings.TrimSpace(p.HYBK),
		ConsecutiveBoards: anyToInt(p.LBC),
		SealAmountYi:      round2(anyToFloat(p.SealFund) / 1e8),
		FirstSealTime:     formatCompactClock(anyToClockString(p.FirstSealTime)),
		BrokenCount:       anyToInt(p.ZBC),
		IsLimitUp:         isLimitUp,
		IsBrokenBoard:     isBroken,
		Sources:           []string{source},
	}
}

// fetchEMDatedTopicPool 按显式 date 查询东财备源，校验响应日期并取全分页。
func (c *Client) fetchEMDatedTopicPool(ctx context.Context, day time.Time, kind string) ([]PoolStock, error) {
	endpoint, sortBy := "getTopicZTPool", "lbc:desc"
	if kind == "zb" {
		endpoint, sortBy = "getTopicZBPool", "zbc:desc"
	}
	date := day.Format("20060102")
	return collectTopicPages(func(page int) ([]PoolStock, int, error) {
		endpointURL := fmt.Sprintf("https://push2ex.eastmoney.com/%s?ut=7eea3edcaed734bea9cbfc24409ed989&dpt=wz.ztzt&Pageindex=%d&pagesize=100&sort=%s&date=%s",
			endpoint, page-1, sortBy, date)
		raw, err := c.observedGet(ctx, "eastmoney", kind+"_pool", date, endpointURL)
		if err != nil {
			return nil, 0, err
		}
		var response struct {
			Code *int `json:"rc"`
			Data *struct {
				Date  any            `json:"qdate"`
				Total *int           `json:"tc"`
				Pool  []emTopicEntry `json:"pool"`
			} `json:"data"`
		}
		if err := json.Unmarshal(raw, &response); err != nil || response.Code == nil || *response.Code != 0 {
			return nil, 0, errors.New("东财票池响应无效")
		}
		if response.Data == nil {
			return nil, 0, nil
		}
		data := response.Data
		if data.Total == nil || (*data.Total > 0 && strconv.Itoa(anyToInt(data.Date)) != date) {
			return nil, 0, errors.New("东财票池日期或总数不匹配")
		}
		items := make([]PoolStock, 0, len(data.Pool))
		for _, entry := range data.Pool {
			stock := entry.toPoolStock(kind, kind == "zt", kind == "zb")
			stock.Sources = []string{kind, "eastmoney"}
			items = append(items, stock)
		}
		return items, *data.Total, nil
	})
}

func (c *Client) fetchEMTopicPools(ctx context.Context, tradeDate string, indices []IndexQuote) (*TopicPoolBundle, error) {
	dateCompact := strings.ReplaceAll(tradeDate, "-", "")
	type poolTask struct {
		name string
		url  string
	}
	tasks := []poolTask{
		{
			name: "zt_pool",
			url:  fmt.Sprintf("https://push2ex.eastmoney.com/getTopicZTPool?ut=7eea3edcaed734bea9cbfc24409ed989&dpt=wz.ztzt&Pageindex=0&pagesize=%d&sort=lbc:desc&date=%s", defaultPoolPageSize, dateCompact),
		},
		{
			name: "zb_pool",
			url:  fmt.Sprintf("https://push2ex.eastmoney.com/getTopicZBPool?ut=7eea3edcaed734bea9cbfc24409ed989&dpt=wz.ztzt&Pageindex=0&pagesize=50&sort=zbc:desc&date=%s", dateCompact),
		},
		{
			name: "dt_pool",
			url:  fmt.Sprintf("https://push2ex.eastmoney.com/getTopicDTPool?ut=7eea3edcaed734bea9cbfc24409ed989&dpt=wz.ztzt&Pageindex=0&pagesize=20&sort=fund:asc&date=%s", dateCompact),
		},
		{
			name: "strong_pool",
			url:  fmt.Sprintf("https://push2ex.eastmoney.com/getTopicQSPool?ut=7eea3edcaed734bea9cbfc24409ed989&dpt=wz.ztzt&Pageindex=0&pagesize=60&sort=zdp:desc&date=%s", dateCompact),
		},
	}

	results, _ := utils.RunBatch(
		ctx,
		utils.BatchOptions{Name: "market_topic_pools", Workers: 4, Quiet: true},
		tasks,
		func(t poolTask, _ int) string { return t.name },
		func(taskCtx context.Context, t poolTask) ([]byte, error) {
			return c.observedGet(taskCtx, "eastmoney", t.name, dateCompact, t.url)
		},
	)

	var (
		ztCount, zbCount, dtCount, maxLBC int
		leaders                           []string
		ztStocks, zbStocks, strongStocks  []PoolStock
		ztLoaded                          bool
	)

	// 1：解析涨停池与连板高度梯队（显式记录解析失败日志，避免静默显示 0 家）。
	if results[0].Err == nil {
		var resp struct {
			Data *struct {
				TC   int            `json:"tc"`
				Pool []emTopicEntry `json:"pool"`
			} `json:"data"`
		}
		if err := json.Unmarshal(results[0].Value, &resp); err != nil {
			slog.Warn("解析东财涨停池 JSON 失败", "req_id", utils.RequestID(ctx), "date", dateCompact, "error", err)
		} else if resp.Data != nil {
			ztLoaded = true
			ztCount = resp.Data.TC
			for _, p := range resp.Data.Pool {
				lbc := anyToInt(p.LBC)
				if lbc > maxLBC {
					maxLBC = lbc
				}
				if len(leaders) < 4 && lbc >= 2 {
					label := fmt.Sprintf("%s(%d板", strings.TrimSpace(p.Name), lbc)
					if hy := strings.TrimSpace(p.HYBK); hy != "" {
						label += "/" + hy
					}
					leaders = append(leaders, label+")")
				}
				st := p.toPoolStock("zt_pool", true, false)
				if st.Code != "" {
					ztStocks = append(ztStocks, st)
				}
			}
		}
	}

	// 2：解析炸板池。
	if results[1].Err == nil {
		var resp struct {
			Data *struct {
				TC   int            `json:"tc"`
				Pool []emTopicEntry `json:"pool"`
			} `json:"data"`
		}
		if err := json.Unmarshal(results[1].Value, &resp); err != nil {
			slog.Warn("解析东财炸板池 JSON 失败", "req_id", utils.RequestID(ctx), "date", dateCompact, "error", err)
		} else if resp.Data != nil {
			zbCount = resp.Data.TC
			for _, p := range resp.Data.Pool {
				st := p.toPoolStock("zb_pool", false, true)
				if st.Code != "" {
					zbStocks = append(zbStocks, st)
				}
			}
		}
	}

	// 3：解析跌停家数。
	if results[2].Err == nil {
		var resp struct {
			Data *struct {
				TC int `json:"tc"`
			} `json:"data"`
		}
		if json.Unmarshal(results[2].Value, &resp) == nil && resp.Data != nil {
			dtCount = resp.Data.TC
		}
	}

	// 4：解析强势股/近期活跃池（用于捕捉断板反包、高辨识度核心和昨日涨停延续）。
	if results[3].Err == nil {
		var resp struct {
			Data *struct {
				Pool []emTopicEntry `json:"pool"`
			} `json:"data"`
		}
		if json.Unmarshal(results[3].Value, &resp) == nil && resp.Data != nil {
			for _, p := range resp.Data.Pool {
				st := p.toPoolStock("strong_pool", false, false)
				st.YesterdayLimitUp = true
				if st.Code != "" {
					strongStocks = append(strongStocks, st)
				}
			}
		}
	}

	if !ztLoaded && len(zbStocks) == 0 && len(strongStocks) == 0 {
		return nil, errors.New("全市场涨停与强势情绪池暂不可用")
	}
	var breadth *MarketBreadth
	// 仅当涨停池实际拉取成功时才构造全市场情绪统计，避免接口失败时误显示“涨停 0 家 / 情绪冰点”。
	if ztLoaded {
		brokenRate := 0.0
		if ztCount+zbCount > 0 {
			brokenRate = round2(float64(zbCount) / float64(ztCount+zbCount) * 100)
		}
		totalYi := 0.0
		for _, idx := range indices {
			if idx.Code == "000001" || idx.Code == "399001" {
				totalYi += idx.AmountYi
			}
		}
		breadth = &MarketBreadth{
			TradeDate:        tradeDate,
			LimitUpCount:     ztCount,
			BrokenBoardCount: zbCount,
			LimitDownCount:   dtCount,
			BrokenRatePct:    brokenRate,
			MaxConsecutive:   maxLBC,
			HighLeaders:      leaders,
			TotalAmountYi:    round2(totalYi),
		}
	}
	return &TopicPoolBundle{
		Breadth:       breadth,
		LimitUpStocks: ztStocks,
		BrokenStocks:  zbStocks,
		StrongStocks:  strongStocks,
	}, nil
}

// fetchEMMarketBreadth 用小页查询市场统计，涨停池缺失时保留错误。
func (c *Client) fetchEMMarketBreadth(ctx context.Context, dateCompact, tradeDate string, indices []IndexQuote) (*MarketBreadth, error) {
	ztURL := fmt.Sprintf("https://push2ex.eastmoney.com/getTopicZTPool?ut=7eea3edcaed734bea9cbfc24409ed989&dpt=wz.ztzt&Pageindex=0&pagesize=10&sort=lbc:desc&date=%s", dateCompact)
	zbURL := fmt.Sprintf("https://push2ex.eastmoney.com/getTopicZBPool?ut=7eea3edcaed734bea9cbfc24409ed989&dpt=wz.ztzt&Pageindex=0&pagesize=5&sort=zbc:desc&date=%s", dateCompact)
	dtURL := fmt.Sprintf("https://push2ex.eastmoney.com/getTopicDTPool?ut=7eea3edcaed734bea9cbfc24409ed989&dpt=wz.ztzt&Pageindex=0&pagesize=5&sort=fund:asc&date=%s", dateCompact)

	var (
		wg       sync.WaitGroup
		ztCount  int
		zbCount  int
		dtCount  int
		maxLBC   int
		leaders  []string
		ztLoaded bool
	)
	wg.Add(3)
	go func() {
		defer wg.Done()
		raw, err := c.observedGet(ctx, "eastmoney", "zt_pool", dateCompact, ztURL)
		if err != nil {
			return
		}
		var resp struct {
			Data *struct {
				TC   int `json:"tc"`
				Pool []struct {
					Name string `json:"n"`
					LBC  int    `json:"lbc"`
					HYBK string `json:"hybk"`
				} `json:"pool"`
			} `json:"data"`
		}
		if json.Unmarshal(raw, &resp) == nil && resp.Data != nil {
			ztLoaded = true
			ztCount = resp.Data.TC
			for _, p := range resp.Data.Pool {
				if p.LBC > maxLBC {
					maxLBC = p.LBC
				}
				if len(leaders) < 3 && p.LBC >= 2 {
					label := fmt.Sprintf("%s(%d板", p.Name, p.LBC)
					if p.HYBK != "" {
						label += "/" + p.HYBK
					}
					leaders = append(leaders, label+")")
				}
			}
		}
	}()
	go func() {
		defer wg.Done()
		raw, err := c.observedGet(ctx, "eastmoney", "zb_pool", dateCompact, zbURL)
		if err != nil {
			return
		}
		var resp struct {
			Data *struct {
				TC int `json:"tc"`
			} `json:"data"`
		}
		if json.Unmarshal(raw, &resp) == nil && resp.Data != nil {
			zbCount = resp.Data.TC
		}
	}()
	go func() {
		defer wg.Done()
		raw, err := c.observedGet(ctx, "eastmoney", "dt_pool", dateCompact, dtURL)
		if err != nil {
			return
		}
		var resp struct {
			Data *struct {
				TC int `json:"tc"`
			} `json:"data"`
		}
		if json.Unmarshal(raw, &resp) == nil && resp.Data != nil {
			dtCount = resp.Data.TC
		}
	}()
	wg.Wait()

	if !ztLoaded {
		return nil, errors.New("涨停情绪池暂不可用")
	}
	brokenRate := 0.0
	if ztCount+zbCount > 0 {
		brokenRate = round2(float64(zbCount) / float64(ztCount+zbCount) * 100)
	}
	totalYi := 0.0
	for _, idx := range indices {
		if idx.Code == "000001" || idx.Code == "399001" {
			totalYi += idx.AmountYi
		}
	}
	return &MarketBreadth{
		TradeDate:        tradeDate,
		LimitUpCount:     ztCount,
		BrokenBoardCount: zbCount,
		LimitDownCount:   dtCount,
		BrokenRatePct:    brokenRate,
		MaxConsecutive:   maxLBC,
		HighLeaders:      leaders,
		TotalAmountYi:    round2(totalYi),
	}, nil
}
