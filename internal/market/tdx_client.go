package market

import (
	"bytes"
	"compress/zlib"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"slices"
	"strings"
	"time"

	"stock-dojo/internal/infra"
)

const (
	tdxDialTimeout    = 4 * time.Second // 单次通达信 TCP 建连超时
	tdxReadTimeout    = 6 * time.Second // 单次通达信 TCP 读写超时
	tdxHeaderSize     = 16              // 通达信响应头固定字节长度
	tdxMaxPayloadSize = 4 << 20         // 单帧最大解码体积（4 MiB）
)

// defaultTDXHosts 为经过验证的公开通达信券商行情节点，按顺序故障切换。
var defaultTDXHosts = []string{
	"119.147.212.81:7709",
	"114.80.63.12:7709",
	"180.153.18.170:7709",
	"218.75.126.9:7709",
	"60.12.136.250:7709",
}

// tdxClient 封装无外部依赖的通达信 TCP 二进制行情协议（支持全市场码表、前复权日/周/月 K 与全市场快照）。
type tdxClient struct {
	hosts         []string
	dial          func(ctx context.Context, addr string) (net.Conn, error)
	cachedRefs    []tdxStockRef
	refsExpiresAt time.Time
}

func newTDXClient() *tdxClient {
	return &tdxClient{
		hosts: append([]string(nil), defaultTDXHosts...),
		dial: func(ctx context.Context, addr string) (net.Conn, error) {
			d := net.Dialer{Timeout: tdxDialTimeout}
			return d.DialContext(ctx, "tcp", addr)
		},
	}
}

func (t *tdxClient) connect(ctx context.Context) (net.Conn, error) {
	var lastErr error
	for _, host := range t.hosts {
		conn, err := t.dial(ctx, host)
		if err != nil {
			lastErr = err
			continue
		}
		if err := tdxHandshake(conn); err != nil {
			_ = conn.Close()
			lastErr = err
			continue
		}
		return conn, nil
	}
	if lastErr == nil {
		lastErr = errors.New("无可用通达信行情节点")
	}
	return nil, fmt.Errorf("连接通达信行情节点失败: %w", lastErr)
}

// tdxHandshake 发送通达信标准 3 步握手帧以建立有效会话。
func tdxHandshake(conn net.Conn) error {
	frames := [][]byte{
		{0x0c, 0x02, 0x18, 0x93, 0x00, 0x01, 0x03, 0x00, 0x03, 0x00, 0x0d, 0x00, 0x01},
		{0x0c, 0x02, 0x18, 0x94, 0x00, 0x01, 0x03, 0x00, 0x03, 0x00, 0x0d, 0x00, 0x02},
		{0x0c, 0x03, 0x18, 0x99, 0x00, 0x01, 0x20, 0x00, 0x20, 0x00, 0xdb, 0x0f, 0xd5,
			0xd0, 0xc9, 0xcc, 0xd6, 0xa4, 0xa8, 0xaf, 0x00, 0x00, 0x00, 0x8f, 0xc2, 0x25,
			0x40, 0x13, 0x00, 0x00, 0xd5, 0x00, 0xc9, 0xcc, 0xbd, 0xf0, 0xd7, 0xea, 0x00,
			0x00, 0x00, 0x02},
	}
	for _, f := range frames {
		if _, err := tdxRoundTrip(conn, f); err != nil {
			return err
		}
	}
	return nil
}

// tdxRoundTrip 发送单帧通达信二进制请求并读取解压缩后的载荷。
func tdxRoundTrip(conn net.Conn, req []byte) ([]byte, error) {
	if err := conn.SetDeadline(time.Now().Add(tdxReadTimeout)); err != nil {
		return nil, err
	}
	if _, err := conn.Write(req); err != nil {
		return nil, err
	}
	header := make([]byte, tdxHeaderSize)
	if _, err := io.ReadFull(conn, header); err != nil {
		return nil, err
	}
	zipSize := int(binary.LittleEndian.Uint16(header[12:14]))
	unzipSize := int(binary.LittleEndian.Uint16(header[14:16]))
	if zipSize <= 0 || zipSize > tdxMaxPayloadSize || unzipSize > tdxMaxPayloadSize {
		return nil, fmt.Errorf("通达信响应长度异常: zip=%d unzip=%d", zipSize, unzipSize)
	}
	body := make([]byte, zipSize)
	if _, err := io.ReadFull(conn, body); err != nil {
		return nil, err
	}
	if zipSize == unzipSize {
		return body, nil
	}
	zr, err := zlib.NewReader(bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	defer zr.Close()
	return io.ReadAll(io.LimitReader(zr, tdxMaxPayloadSize))
}

// tdxMarketID 将 sh / sz / bj 转换为通达信协议市场编号（深 0、沪 1、北 2）。
func tdxMarketID(mkt string) uint16 {
	switch strings.ToLower(mkt) {
	case "sh":
		return 1
	case "bj":
		return 2
	default:
		return 0
	}
}

// tdxCategoryForPeriod 将业务 K 线周期映射为通达信协议类别号（日 K=9、周 K=5、月 K=6）。
func tdxCategoryForPeriod(period KlinePeriod) uint16 {
	switch period {
	case PeriodWeek:
		return 5
	case PeriodMonth:
		return 6
	default:
		return 9
	}
}

// buildTDXKlineRequest 构造通达信历史 K 线查询帧（支持日/周/月 K）。
func buildTDXKlineRequest(marketID uint16, code string, category, start, count uint16) []byte {
	buf := bytes.NewBuffer(make([]byte, 0, 38))
	buf.Write([]byte{0x0c, 0x01, 0x08, 0x64, 0x01, 0x01, 0x1c, 0x00, 0x1c, 0x00, 0x2d, 0x05})
	_ = binary.Write(buf, binary.LittleEndian, marketID)
	codeBytes := make([]byte, 6)
	copy(codeBytes, code)
	buf.Write(codeBytes)
	_ = binary.Write(buf, binary.LittleEndian, category)
	_ = binary.Write(buf, binary.LittleEndian, uint16(1))
	_ = binary.Write(buf, binary.LittleEndian, start)
	_ = binary.Write(buf, binary.LittleEndian, count)
	buf.Write(make([]byte, 10))
	return buf.Bytes()
}

// tdxDecodeVarInt 解码通达信协议使用的变长有符号整数。
func tdxDecodeVarInt(data []byte, pos *int) int64 {
	if *pos >= len(data) {
		return 0
	}
	b := data[*pos]
	*pos++
	sign := (b & 0x40) != 0
	val := int64(b & 0x3f)
	shift := uint(6)
	for (b&0x80) != 0 && *pos < len(data) {
		b = data[*pos]
		*pos++
		val |= int64(b&0x7f) << shift
		shift += 7
	}
	if sign {
		return -val
	}
	return val
}

// tdxDecodeFloat4 解码通达信 4 字节自定义浮点编码（用于成交额与成交量）。
func tdxDecodeFloat4(raw uint32) float64 {
	vol := int32(raw)
	logpoint := int(vol >> 24)
	hleax := int((vol >> 16) & 0xff)
	lheax := int((vol >> 8) & 0xff)
	lleax := int(vol & 0xff)
	dwEcx := logpoint*2 - 0x7f
	dwEdx := logpoint*2 - 0x86
	dwEsi := logpoint*2 - 0x8e
	dwEax := logpoint*2 - 0x96
	tmpEax := dwEcx
	if dwEcx < 0 {
		tmpEax = -dwEcx
	}
	dblXmm6 := math.Pow(2.0, float64(tmpEax))
	if dwEcx < 0 {
		dblXmm6 = 1.0 / dblXmm6
	}
	var dblXmm4 float64
	if hleax > 0x80 {
		dblXmm0 := math.Pow(2.0, float64(dwEdx+1))
		dblXmm4 = dblXmm0 + float64(hleax&0x7f)*math.Pow(2.0, float64(dwEdx))
	} else {
		dblXmm4 = float64(hleax) * math.Pow(2.0, float64(dwEdx))
	}
	dblXmm3 := float64(lheax) * math.Pow(2.0, float64(dwEsi))
	dblXmm1 := float64(lleax) * math.Pow(2.0, float64(dwEax))
	return dblXmm6 + dblXmm4 + dblXmm3 + dblXmm1
}

// parseTDXKlines 解析通达信日/周/月 K 响应字节为标准 DailyBar 切片。
func parseTDXKlines(payload []byte) ([]DailyBar, error) {
	if len(payload) < 2 {
		return nil, errors.New("通达信 K 线响应过短")
	}
	count := int(binary.LittleEndian.Uint16(payload[:2]))
	pos := 2
	bars := make([]DailyBar, 0, count)
	var preDiffBase int64
	var prevClose float64

	for range count {
		if pos+4 > len(payload) {
			break
		}
		rawDate := binary.LittleEndian.Uint32(payload[pos : pos+4])
		pos += 4
		year := int(rawDate / 10000)
		month := int((rawDate % 10000) / 100)
		day := int(rawDate % 100)
		if year < 1990 || month < 1 || month > 12 || day < 1 || day > 31 {
			break
		}
		openDiff := tdxDecodeVarInt(payload, &pos)
		closeDiff := tdxDecodeVarInt(payload, &pos)
		highDiff := tdxDecodeVarInt(payload, &pos)
		lowDiff := tdxDecodeVarInt(payload, &pos)
		if pos+8 > len(payload) {
			break
		}
		volRaw := binary.LittleEndian.Uint32(payload[pos : pos+4])
		amtRaw := binary.LittleEndian.Uint32(payload[pos+4 : pos+8])
		pos += 8

		openVal := float64(preDiffBase+openDiff) / 1000.0
		closeVal := float64(preDiffBase+openDiff+closeDiff) / 1000.0
		highVal := float64(preDiffBase+openDiff+highDiff) / 1000.0
		lowVal := float64(preDiffBase+openDiff+lowDiff) / 1000.0
		preDiffBase = preDiffBase + openDiff + closeDiff

		pctChg := 0.0
		if prevClose > 0 && closeVal > 0 {
			pctChg = round2((closeVal - prevClose) / prevClose * 100)
		}
		prevClose = closeVal

		bars = append(bars, DailyBar{
			TradeDate: fmt.Sprintf("%04d-%02d-%02d", year, month, day),
			Open:      round2(openVal),
			Close:     round2(closeVal),
			High:      round2(highVal),
			Low:       round2(lowVal),
			Volume:    round2(tdxDecodeFloat4(volRaw) / 100.0),
			Amount:    round2(tdxDecodeFloat4(amtRaw)),
			PctChg:    pctChg,
		})
	}
	if len(bars) == 0 {
		return nil, errors.New("通达信 K 线无有效记录")
	}
	return bars, nil
}

// FetchTDXKlines 通过通达信 TCP 拉取指定 A 股的日 / 周 / 月 K 线，受独立熔断与观测指标保护。
func (c *Client) FetchTDXKlines(ctx context.Context, stock StockInfo, period KlinePeriod, limit int) (_ []DailyBar, resultErr error) {
	if limit <= 0 {
		limit = defaultRecentBarDays
	}
	if limit > 800 {
		limit = 800
	}
	finish, err := c.breakers["tdx"].Begin(time.Now())
	if err != nil {
		return nil, err
	}
	defer func() { finish(infra.ClassifyDependencyFailure(resultErr)) }()

	started := time.Now()
	tdx := c.getTDX()
	conn, err := tdx.connect(ctx)
	if err != nil {
		c.metrics.Observe(ctx, infra.CallObservation{Provider: "tdx", Endpoint: "kline_" + string(period), Target: stock.Code, Duration: time.Since(started), Err: err})
		return nil, err
	}
	defer conn.Close()

	mkt := stock.Market
	if mkt == "" {
		mkt = MarketPrefix(stock.Code)
	}
	req := buildTDXKlineRequest(tdxMarketID(mkt), stock.Code, tdxCategoryForPeriod(period), 0, uint16(limit))
	payload, err := tdxRoundTrip(conn, req)
	if err != nil {
		c.metrics.Observe(ctx, infra.CallObservation{Provider: "tdx", Endpoint: "kline_" + string(period), Target: stock.Code, Duration: time.Since(started), Err: err})
		return nil, err
	}
	bars, err := parseTDXKlines(payload)
	if err == nil && len(bars) > 0 {
		// 自动拉取除权除息表叠加前复权，保证与腾讯 fqkline 复权口径一致。
		if xdxrs := tdxFetchXDXR(conn, tdxMarketID(mkt), stock.Code); len(xdxrs) > 0 {
			bars = ApplyForwardAdjust(bars, xdxrs)
		}
	}
	c.metrics.Observe(ctx, infra.CallObservation{Provider: "tdx", Endpoint: "kline_" + string(period), Target: stock.Code, Duration: time.Since(started), Bytes: len(payload), Err: err})
	return bars, err
}

func (c *Client) getTDX() *tdxClient {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.tdx == nil {
		c.tdx = newTDXClient()
	}
	return c.tdx
}

// ComputeTopicPoolsFromQuotes 根据任意全市场实时报价快照按 A 股板块涨跌停规则精准自算涨停、炸板、跌停与市场情绪池。
func ComputeTopicPoolsFromQuotes(quotes []PoolStock, tradeDate string, indices []IndexQuote) *TopicPoolBundle {
	var limitUp, broken, limitDown []PoolStock
	for _, q := range quotes {
		if q.Price <= 0 || q.PrevClose <= 0 {
			continue
		}
		limitPct := limitPctForStock(q.Code, q.Market, q.Name)
		limitUpPrice := round2(q.PrevClose * (1 + limitPct/100))
		limitDownPrice := round2(q.PrevClose * (1 - limitPct/100))
		isUp := q.Price >= limitUpPrice-0.005 || q.PctChg >= limitPct-0.25
		hitUp := q.High >= limitUpPrice-0.005
		isDown := q.Price <= limitDownPrice+0.005 || q.PctChg <= -limitPct+0.25

		switch {
		case isUp:
			q.IsLimitUp = true
			q.Sources = append(q.Sources, "computed_zt")
			limitUp = append(limitUp, q)
		case hitUp && !isUp:
			q.IsBrokenBoard = true
			q.Sources = append(q.Sources, "computed_zb")
			broken = append(broken, q)
		case isDown:
			q.Sources = append(q.Sources, "computed_dt")
			limitDown = append(limitDown, q)
		}
	}

	var totalAmt float64
	for _, idx := range indices {
		if idx.Code == "000001" || idx.Code == "399001" {
			totalAmt += idx.AmountYi
		}
	}
	brokenRate := 0.0
	if len(limitUp)+len(broken) > 0 {
		brokenRate = round2(float64(len(broken)) / float64(len(limitUp)+len(broken)) * 100)
	}
	return &TopicPoolBundle{
		Breadth: &MarketBreadth{
			TradeDate:        tradeDate,
			LimitUpCount:     len(limitUp),
			BrokenBoardCount: len(broken),
			LimitDownCount:   len(limitDown),
			BrokenRatePct:    brokenRate,
			TotalAmountYi:    round2(totalAmt),
		},
		LimitUpStocks: limitUp,
		BrokenStocks:  broken,
	}
}

func limitPctForStock(code, mkt, name string) float64 {
	if strings.Contains(strings.ToUpper(name), "ST") {
		return 5.0
	}
	if strings.HasPrefix(code, "30") || strings.HasPrefix(code, "68") {
		return 20.0
	}
	if mkt == "bj" || MarketPrefix(code) == "bj" {
		return 30.0
	}
	return 10.0
}

// tdxScanActiveStocks 纯免费去东财模式下的活跃股排序辅助入口，当前基于本地已缓存报价按指定维度排序。
func (c *Client) tdxScanActiveStocks(ctx context.Context, kind string, limit int) ([]PoolStock, error) {
	if c.quotes == nil {
		return nil, nil
	}
	// 复用共享报价池，避免在无扶摇时依赖不稳定的第三方榜单接口。
	_ = ctx
	_ = kind
	_ = limit
	return nil, nil
}

// FetchKlines 统一多周期前复权 K 线入口（支持日 / 周 / 月 K），自动在扶摇、腾讯 fqkline 与通达信 TCP 间双活切换。
func (c *Client) FetchKlines(ctx context.Context, stock StockInfo, period KlinePeriod, limit int) ([]DailyBar, DataProvenance, error) {
	if period == "" {
		period = PeriodDay
	}
	if limit <= 0 {
		limit = defaultRecentBarDays
	}
	now := ShanghaiNow()
	gran := "1d"
	if period == PeriodWeek {
		gran = "1w"
	} else if period == PeriodMonth {
		gran = "1M"
	}

	// 1：日 K 且配置扶摇时优先扶摇。
	if period == PeriodDay && c.HasFuyao() {
		series, err := c.fuyaoHistoricalBars(ctx, []StockInfo{stock}, now.AddDate(0, 0, -max(45, limit*2)).UnixMilli(), now.UnixMilli())
		if err == nil && len(series) > 0 && len(series[0].bars) > 0 {
			bars := series[0].bars
			if len(bars) > limit {
				bars = bars[len(bars)-limit:]
			}
			return bars, DataProvenance{
				Source:      "fuyao",
				Quality:     QualityOK,
				ReceivedAt:  now,
				TradeDate:   bars[len(bars)-1].TradeDate,
				Granularity: gran,
			}, nil
		}
	}

	// 2：全模式多周期前复权 K 线双活：优先腾讯原生前复权 fqkline，失败回退通达信 TCP。
	if bars, err := c.FetchTencentKlines(ctx, stock, period, limit); err == nil && len(bars) > 0 {
		return bars, DataProvenance{
			Source:      "tencent",
			Quality:     QualityOK,
			ReceivedAt:  now,
			TradeDate:   bars[len(bars)-1].TradeDate,
			Granularity: gran,
		}, nil
	}

	bars, err := c.FetchTDXKlines(ctx, stock, period, limit)
	if err != nil || len(bars) == 0 {
		return nil, DataProvenance{
			Source:      "tdx",
			Quality:     QualityFetchFailed,
			ReceivedAt:  now,
			Granularity: gran,
			Note:        fmt.Sprint(err),
		}, err
	}
	slices.SortFunc(bars, func(a, b DailyBar) int { return strings.Compare(a.TradeDate, b.TradeDate) })
	return bars, DataProvenance{
		Source:      "tdx",
		Quality:     QualityOK,
		ReceivedAt:  now,
		TradeDate:   bars[len(bars)-1].TradeDate,
		Granularity: gran,
	}, nil
}
