package market

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"strings"
	"time"

	"stock-dojo/internal/infra"
)

const (
	tdxSecurityListPageSize = 1000 // 通达信码表每页最多返回标的数
	tdxQuoteBatchSize       = 80   // 通达信单帧批量快照最多请求标的数
	tdxCodeListTTL          = 12 * time.Hour
)

type tdxStockRef struct {
	marketID uint16
	market   string
	code     string
}

func buildTDXSecurityListRequest(marketID, start uint16) []byte {
	buf := bytes.NewBuffer(make([]byte, 0, 16))
	buf.Write([]byte{0x0c, 0x01, 0x18, 0x64, 0x01, 0x01, 0x06, 0x00, 0x06, 0x00, 0x50, 0x04})
	_ = binary.Write(buf, binary.LittleEndian, marketID)
	_ = binary.Write(buf, binary.LittleEndian, start)
	return buf.Bytes()
}

func parseTDXSecurityList(payload []byte, marketID uint16, mkt string) ([]tdxStockRef, int) {
	if len(payload) < 2 {
		return nil, 0
	}
	count := int(binary.LittleEndian.Uint16(payload[:2]))
	pos := 2
	out := make([]tdxStockRef, 0, count)
	for range count {
		if pos+29 > len(payload) {
			break
		}
		code := strings.TrimSpace(string(bytes.TrimRight(payload[pos:pos+6], "\x00")))
		pos += 29
		if isLikelyAShareCode(code) {
			out = append(out, tdxStockRef{marketID: marketID, market: mkt, code: code})
		}
	}
	return out, count
}

func buildTDXQuotesRequest(batch []tdxStockRef) []byte {
	bodyLen := uint16(12 + len(batch)*7)
	buf := bytes.NewBuffer(make([]byte, 0, int(bodyLen)+10))
	buf.Write([]byte{0x0c, 0x01, 0x20, 0x63, 0x00, 0x01})
	_ = binary.Write(buf, binary.LittleEndian, bodyLen)
	_ = binary.Write(buf, binary.LittleEndian, bodyLen)
	buf.Write([]byte{0x3e, 0x05, 0x05, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00})
	_ = binary.Write(buf, binary.LittleEndian, uint16(len(batch)))
	for _, s := range batch {
		buf.WriteByte(byte(s.marketID))
		codeBytes := make([]byte, 6)
		copy(codeBytes, s.code)
		buf.Write(codeBytes)
	}
	return buf.Bytes()
}

func parseTDXQuotes(payload []byte, now time.Time, tradeDate string) []PoolStock {
	if len(payload) < 4 {
		return nil
	}
	count := int(binary.LittleEndian.Uint16(payload[2:4]))
	pos := 4
	out := make([]PoolStock, 0, count)
	for range count {
		if pos+9 > len(payload) {
			break
		}
		mktByte := payload[pos]
		code := strings.TrimSpace(string(bytes.TrimRight(payload[pos+1:pos+7], "\x00")))
		pos += 9 // market(1) + code(6) + active1(2)

		priceBase := tdxDecodeVarInt(payload, &pos)
		lastCloseDiff := tdxDecodeVarInt(payload, &pos)
		openDiff := tdxDecodeVarInt(payload, &pos)
		highDiff := tdxDecodeVarInt(payload, &pos)
		lowDiff := tdxDecodeVarInt(payload, &pos)
		_ = tdxDecodeVarInt(payload, &pos) // reversedBytes0
		_ = tdxDecodeVarInt(payload, &pos) // reversedBytes1
		vol := tdxDecodeVarInt(payload, &pos)
		_ = tdxDecodeVarInt(payload, &pos) // curVol
		if pos+4 > len(payload) {
			break
		}
		amtRaw := binary.LittleEndian.Uint32(payload[pos : pos+4])
		pos += 4
		_ = tdxDecodeVarInt(payload, &pos) // sVol
		_ = tdxDecodeVarInt(payload, &pos) // bVol
		_ = tdxDecodeVarInt(payload, &pos) // reversedBytes2
		_ = tdxDecodeVarInt(payload, &pos) // reversedBytes3

		// 跳过五档买卖盘口变长字段（5 档 * 4 字段）及尾部元数据。
		for range 5 {
			_ = tdxDecodeVarInt(payload, &pos)
			_ = tdxDecodeVarInt(payload, &pos)
			_ = tdxDecodeVarInt(payload, &pos)
			_ = tdxDecodeVarInt(payload, &pos)
		}
		if pos+10 > len(payload) {
			break
		}
		pos += 10 // reversedBytes4(2) + reversedBytes5..8(4) + reversedBytes9(2) + active2(2)

		price := float64(priceBase) / 100.0
		prev := float64(priceBase+lastCloseDiff) / 100.0
		open := float64(priceBase+openDiff) / 100.0
		high := float64(priceBase+highDiff) / 100.0
		low := float64(priceBase+lowDiff) / 100.0
		if price <= 0 || prev <= 0 || !isLikelyAShareCode(code) {
			continue
		}
		mkt := "sz"
		if mktByte == 1 {
			mkt = "sh"
		} else if mktByte == 2 {
			mkt = "bj"
		}
		pctChg := round2((price - prev) / prev * 100)
		openPct := 0.0
		if open > 0 {
			openPct = round2((open - prev) / prev * 100)
		}
		out = append(out, PoolStock{
			QuoteSource: "tdx",
			SourceAt:    now,
			ReceivedAt:  now,
			TradeDate:   tradeDate,
			Code:        code,
			Market:      mkt,
			Price:       round2(price),
			PrevClose:   round2(prev),
			Open:        round2(open),
			High:        round2(high),
			Low:         round2(low),
			PctChg:      pctChg,
			OpenPct:     openPct,
			Volume:      float64(vol),
			AmountYi:    round2(tdxDecodeFloat4(amtRaw) / 1e8),
		})
	}
	return out
}

func (c *Client) tdxLoadAllAShareRefs(ctx context.Context, conn net.Conn) ([]tdxStockRef, error) {
	now := ShanghaiNow()
	c.mu.Lock()
	if c.tdx != nil && len(c.tdx.cachedRefs) > 0 && now.Before(c.tdx.refsExpiresAt) {
		refs := append([]tdxStockRef(nil), c.tdx.cachedRefs...)
		c.mu.Unlock()
		return refs, nil
	}
	c.mu.Unlock()

	var all []tdxStockRef
	seen := map[string]bool{}
	markets := []struct {
		id   uint16
		name string
	}{
		{0, "sz"},
		{1, "sh"},
		{2, "bj"},
	}
	for _, m := range markets {
		for start := uint16(0); start < 15000; start += tdxSecurityListPageSize {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			payload, err := tdxRoundTrip(conn, buildTDXSecurityListRequest(m.id, start))
			if err != nil {
				break
			}
			items, rawCount := parseTDXSecurityList(payload, m.id, m.name)
			for _, it := range items {
				if !seen[it.code] {
					seen[it.code] = true
					all = append(all, it)
				}
			}
			if rawCount < tdxSecurityListPageSize {
				break
			}
		}
	}
	if len(all) == 0 {
		return nil, errors.New("通达信全市场码表拉取为空")
	}
	c.mu.Lock()
	if c.tdx != nil {
		c.tdx.cachedRefs = append([]tdxStockRef(nil), all...)
		c.tdx.refsExpiresAt = now.Add(tdxCodeListTTL)
	}
	c.mu.Unlock()
	return all, nil
}

// tdxFetchAllMarketTopicPools 在纯免费模式下通过通达信 TCP 拉取全市场实时快照并精准自算涨停、炸板与跌停情绪池。
func (c *Client) tdxFetchAllMarketTopicPools(ctx context.Context, tradeDate string, indices []IndexQuote) (_ *TopicPoolBundle, resultErr error) {
	now := ShanghaiNow()
	c.mu.Lock()
	if c.topicPoolCache != nil && c.topicPoolCache.tradeDate == tradeDate && now.Before(c.topicPoolCache.expiresAt) {
		bundle := c.topicPoolCache.bundle
		c.mu.Unlock()
		return bundle, nil
	}
	c.mu.Unlock()

	finish, err := c.breakers["tdx"].Begin(time.Now())
	if err != nil {
		return nil, err
	}
	defer func() { finish(infra.ClassifyDependencyFailure(resultErr)) }()

	started := time.Now()
	tdx := c.getTDX()
	conn, err := tdx.connect(ctx)
	if err != nil {
		c.metrics.Observe(ctx, infra.CallObservation{Provider: "tdx", Endpoint: "topic_pools_scan", Target: tradeDate, Duration: time.Since(started), Err: err})
		return nil, err
	}
	defer conn.Close()

	refs, err := c.tdxLoadAllAShareRefs(ctx, conn)
	if err != nil {
		c.metrics.Observe(ctx, infra.CallObservation{Provider: "tdx", Endpoint: "topic_pools_scan", Target: tradeDate, Duration: time.Since(started), Err: err})
		return nil, err
	}

	quotes := make([]PoolStock, 0, len(refs))
	for i := 0; i < len(refs); i += tdxQuoteBatchSize {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		batch := refs[i:min(i+tdxQuoteBatchSize, len(refs))]
		payload, err := tdxRoundTrip(conn, buildTDXQuotesRequest(batch))
		if err != nil {
			continue
		}
		quotes = append(quotes, parseTDXQuotes(payload, now, tradeDate)...)
	}
	if len(quotes) == 0 {
		err = fmt.Errorf("通达信全市场快照为空")
		c.metrics.Observe(ctx, infra.CallObservation{Provider: "tdx", Endpoint: "topic_pools_scan", Target: tradeDate, Duration: time.Since(started), Err: err})
		return nil, err
	}

	bundle := ComputeTopicPoolsFromQuotes(quotes, tradeDate, indices)
	c.metrics.Observe(ctx, infra.CallObservation{Provider: "tdx", Endpoint: "topic_pools_scan", Target: tradeDate, Duration: time.Since(started)})

	c.mu.Lock()
	c.topicPoolCache = &cachedTopicPools{
		tradeDate: tradeDate,
		bundle:    bundle,
		expiresAt: now.Add(25 * time.Second),
	}
	c.mu.Unlock()
	return bundle, nil
}
