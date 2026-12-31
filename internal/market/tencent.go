package market

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"
)

// fetchTencentIntraday 从腾讯公开分钟接口拉取当日分时（含累计量额，可精确算 VWAP 均价，极少发生 EOF）。
func (c *Client) fetchTencentIntraday(ctx context.Context, stock StockInfo, prevClose, openPct float64) (*IntradaySummary, []IntradayPoint, error) {
	mkt := stock.Market
	if mkt == "" {
		mkt = MarketPrefix(stock.Code)
	}
	sym := mkt + stock.Code
	endpoint := "https://web.ifzq.gtimg.cn/appstock/app/minute/query?code=" + sym
	raw, err := c.observedGet(ctx, "tencent", "intraday", stock.Code, endpoint)
	if err != nil {
		return nil, nil, err
	}
	var resp struct {
		Code int                        `json:"code"` // 对应的业务状态码或标的标识
		Data map[string]json.RawMessage `json:"data"` // 接口的结构化业务数据
	}
	if err := json.Unmarshal(raw, &resp); err != nil || resp.Code != 0 {
		return nil, nil, errors.New("腾讯分时响应无效")
	}
	stockRaw, ok := resp.Data[sym]
	if !ok {
		return nil, nil, errors.New("腾讯分时缺少对应标的")
	}
	var entry struct {
		Data struct {
			Data []string `json:"data"` // 接口的结构化业务数据
			Date string   `json:"date"` // 该条记录所属的日期或发布时间
		} `json:"data"` // 接口的结构化业务数据
		QT map[string][]any `json:"qt"` // 腾讯分时接口提供的证券行情元数据
	}
	if err := json.Unmarshal(stockRaw, &entry); err != nil || len(entry.Data.Data) == 0 {
		return nil, nil, errors.New("腾讯分时序列为空")
	}
	if prevClose <= 0 {
		if qtRow, ok := entry.QT[sym]; ok && len(qtRow) > 4 {
			prevClose = anyToFloat(qtRow[4])
		}
	}
	if prevClose <= 0 {
		return nil, nil, errors.New("腾讯分时缺少昨收价")
	}

	points := make([]IntradayPoint, 0, len(entry.Data.Data))
	var prevCumVol, prevCumAmt float64
	for _, row := range entry.Data.Data {
		fields := strings.Fields(row)
		if len(fields) < 4 {
			continue
		}
		hhmm := fields[0]
		if len(hhmm) == 4 {
			hhmm = hhmm[:2] + ":" + hhmm[2:]
		}
		price := parseFloat(fields[1])
		cumVol := parseFloat(fields[2]) // 累计成交量（手）
		cumAmt := parseFloat(fields[3]) // 累计成交额（元）
		if price <= 0 {
			continue
		}
		avgP := price
		if cumVol > 0 && cumAmt > 0 {
			avgP = cumAmt / (cumVol * 100)
		}
		minVol := max(0, cumVol-prevCumVol)
		minAmt := max(0, cumAmt-prevCumAmt)
		prevCumVol = cumVol
		prevCumAmt = cumAmt
		points = append(points, IntradayPoint{
			Minute:   hhmm,
			Price:    price,
			AvgPrice: round2(avgP),
			Volume:   minVol,
			Amount:   minAmt,
			PctChg:   round2((price - prevClose) / prevClose * 100),
		})
	}
	if len(points) == 0 {
		return nil, nil, errors.New("腾讯分时无有效价格点")
	}
	summary := SummarizeIntradayPoints(stock, points, prevClose, openPct)
	if summary != nil {
		summary.TradeDate = parseCompactDate(entry.Data.Date)
	}
	return summary, points, nil
}

// FetchTencentIndicesQuick 直接走腾讯免费极速接口拉取四大宽基指数（0 扶摇配额消耗，供 5s/10s 高频跳动刷新复用）。
func (c *Client) FetchTencentIndicesQuick(ctx context.Context) ([]IndexQuote, string, error) {
	endpoint := "https://qt.gtimg.cn/q=sh000001,sz399001,sz399006,sh000688"
	raw, err := c.observedGet(ctx, "tencent", "indices", "4_indices", endpoint)
	if err != nil {
		return nil, "", err
	}
	indexNames := map[string]string{
		"sh000001": "上证指数",
		"sz399001": "深证成指",
		"sz399006": "创业板指",
		"sh000688": "科创50",
	}
	order := []string{"sh000001", "sz399001", "sz399006", "sh000688"}
	parsed := map[string]IndexQuote{}
	tradeDate := ""
	for _, line := range strings.Split(string(raw), ";") {
		line = strings.TrimSpace(line)
		eq := strings.IndexByte(line, '=')
		if eq < 0 {
			continue
		}
		key := strings.TrimPrefix(strings.TrimSpace(line[:eq]), "v_")
		name, ok := indexNames[key]
		if !ok {
			continue
		}
		val := strings.Trim(strings.TrimSpace(line[eq+1:]), `"`)
		fields := strings.Split(val, "~")
		if len(fields) < 40 {
			continue
		}
		price := parseFloat(fields[3])
		if price <= 0 {
			continue
		}
		if tradeDate == "" && len(fields[30]) >= 8 {
			if d := parseCompactDate(fields[30][:8]); d != "" {
				tradeDate = d
			}
		}
		parsed[key] = IndexQuote{
			Code:     key[2:],
			Name:     name,
			Price:    round2(price),
			PctChg:   round2(parseFloat(fields[32])),
			AmountYi: round2(parseFloat(fields[37]) / 10000),
		}
	}
	indices := make([]IndexQuote, 0, len(order))
	for _, k := range order {
		if item, ok := parsed[k]; ok {
			indices = append(indices, item)
		}
	}
	if len(indices) == 0 {
		return nil, "", errors.New("未解析到有效大盘指数")
	}
	return indices, tradeDate, nil
}

func (c *Client) fetchTencentBatchQuotes(ctx context.Context, codes []string) ([]PoolStock, error) {
	syms := make([]string, 0, len(codes))
	for _, code := range codes {
		syms = append(syms, MarketPrefix(code)+code)
	}
	endpoint := "https://qt.gtimg.cn/q=" + strings.Join(syms, ",")
	raw, err := c.observedGet(ctx, "tencent", "batch_quote", fmt.Sprintf("batch=%d", len(codes)), endpoint)
	if err != nil {
		return nil, err
	}
	var out []PoolStock
	for _, line := range strings.Split(string(raw), ";") {
		line = strings.TrimSpace(line)
		eq := strings.IndexByte(line, '=')
		if eq < 0 {
			continue
		}
		key := strings.TrimPrefix(strings.TrimSpace(line[:eq]), "v_")
		if len(key) < 8 {
			continue
		}
		mkt := key[:2]
		code := key[2:]
		val := strings.Trim(strings.TrimSpace(line[eq+1:]), `"`)
		fields := strings.Split(val, "~")
		if len(fields) < 46 {
			continue
		}
		price := parseFloat(fields[3])
		if price <= 0 {
			continue
		}
		prev := parseFloat(fields[4])
		open := parseFloat(fields[5])
		openPct := 0.0
		if prev > 0 && open > 0 {
			openPct = round2((open - prev) / prev * 100)
		}
		volRatio := 0.0
		if len(fields) > 49 {
			volRatio = parseFloat(fields[49])
		}
		// 腾讯行情响应为 GBK 编码，非合法 UTF-8 名称直接置空，由本地码表/自选库提供准确中文简称避免乱码。
		name := strings.TrimSpace(fields[1])
		if !utf8.ValidString(name) || strings.ContainsRune(name, '\uFFFD') {
			name = ""
		}
		sourceAt, _ := time.ParseInLocation("20060102150405", fields[30], ShanghaiNow().Location())
		out = append(out, PoolStock{
			SourceAt: sourceAt, QuoteSource: "tencent",
			Code:        code,
			Market:      mkt,
			Name:        name,
			Price:       price,
			PrevClose:   prev,
			Open:        open,
			High:        parseFloat(fields[33]),
			Low:         parseFloat(fields[34]),
			PctChg:      round2(parseFloat(fields[32])),
			OpenPct:     openPct,
			Turnover:    round2(parseFloat(fields[38])),
			VolumeRatio: round2(volRatio),
			AmountYi:    round2(parseFloat(fields[37]) / 10000),
			PE:          round2(parseFloat(fields[39])),
			MarketCapYi: round2(parseFloat(fields[44])),
		})
	}
	return out, nil
}
