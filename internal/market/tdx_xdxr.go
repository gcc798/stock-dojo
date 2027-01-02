package market

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"math"
	"net"
	"slices"
	"strings"
)

// TDXXDXR 表示通达信除权除息记录（用于本地计算前复权日/周/月 K 线）。
type TDXXDXR struct {
	TradeDate   string  // 除权除息日（YYYY-MM-DD）
	Category    uint8   // 事件类别：1 为除权除息
	Fenhong     float64 // 每 10 股派现（元）
	Peigujia    float64 // 配股价（元）
	Songzhuangu float64 // 每 10 股送转股数
	Peigu       float64 // 每 10 股配股数
}

func buildTDXXDXRRequest(marketID uint16, code string) []byte {
	buf := bytes.NewBuffer(make([]byte, 0, 20))
	buf.Write([]byte{0x0c, 0x1f, 0x18, 0x76, 0x00, 0x01, 0x0b, 0x00, 0x0b, 0x00, 0x0f, 0x00, 0x01, 0x00})
	buf.WriteByte(byte(marketID))
	codeBytes := make([]byte, 6)
	copy(codeBytes, code)
	buf.Write(codeBytes)
	return buf.Bytes()
}

func parseTDXXDXR(payload []byte) []TDXXDXR {
	if len(payload) < 11 {
		return nil
	}
	count := int(binary.LittleEndian.Uint16(payload[9:11]))
	pos := 11
	out := make([]TDXXDXR, 0, count)
	for range count {
		if pos+29 > len(payload) {
			break
		}
		rawDate := binary.LittleEndian.Uint32(payload[pos+7 : pos+11])
		category := payload[pos+11]
		if category == 1 {
			year := int(rawDate / 10000)
			month := int((rawDate % 10000) / 100)
			day := int(rawDate % 100)
			if year >= 1990 && month >= 1 && month <= 12 && day >= 1 && day <= 31 {
				fenhong := float64(math.Float32frombits(binary.LittleEndian.Uint32(payload[pos+12 : pos+16])))
				peigujia := float64(math.Float32frombits(binary.LittleEndian.Uint32(payload[pos+16 : pos+20])))
				songzhuangu := float64(math.Float32frombits(binary.LittleEndian.Uint32(payload[pos+20 : pos+24])))
				peigu := float64(math.Float32frombits(binary.LittleEndian.Uint32(payload[pos+24 : pos+28])))
				out = append(out, TDXXDXR{
					TradeDate:   fmt.Sprintf("%04d-%02d-%02d", year, month, day),
					Category:    category,
					Fenhong:     fenhong,
					Peigujia:    peigujia,
					Songzhuangu: songzhuangu,
					Peigu:       peigu,
				})
			}
		}
		pos += 29
	}
	slices.SortFunc(out, func(a, b TDXXDXR) int { return strings.Compare(a.TradeDate, b.TradeDate) })
	return out
}

func tdxFetchXDXR(conn net.Conn, marketID uint16, code string) []TDXXDXR {
	payload, err := tdxRoundTrip(conn, buildTDXXDXRRequest(marketID, code))
	if err != nil {
		return nil
	}
	return parseTDXXDXR(payload)
}

// ApplyForwardAdjust 按除权除息记录对不复权 K 线序列执行标准前复权计算，并重算相邻交易日涨跌幅。
// 公式：对除权日之前的每根 K 线，p_adj = (p - fenhong/10 + peigujia*(peigu/10)) / (1 + (songzhuangu + peigu)/10)。
func ApplyForwardAdjust(bars []DailyBar, xdxrs []TDXXDXR) []DailyBar {
	if len(bars) == 0 || len(xdxrs) == 0 {
		return bars
	}
	out := slices.Clone(bars)
	slices.SortFunc(out, func(a, b DailyBar) int { return strings.Compare(a.TradeDate, b.TradeDate) })

	// 仅保留落在 K 线时间范围内或之后（且晚于最早一根 K 线）的有效除权除息事件。
	var events []TDXXDXR
	firstDate := out[0].TradeDate
	for _, ev := range xdxrs {
		if ev.Category == 1 && ev.TradeDate > firstDate && (ev.Fenhong != 0 || ev.Songzhuangu != 0 || ev.Peigu != 0) {
			events = append(events, ev)
		}
	}
	if len(events) == 0 {
		return out
	}

	// 按时间倒序应用除权事件，将所有早于除权日的历史价格折算到最新复权基准。
	slices.SortFunc(events, func(a, b TDXXDXR) int { return strings.Compare(b.TradeDate, a.TradeDate) })
	for _, ev := range events {
		denom := 1.0 + (ev.Songzhuangu+ev.Peigu)/10.0
		if denom <= 0 {
			continue
		}
		cashDelta := ev.Fenhong / 10.0
		peiguDelta := ev.Peigujia * (ev.Peigu / 10.0)
		adjustPrice := func(p float64) float64 {
			if p <= 0 {
				return p
			}
			v := (p - cashDelta + peiguDelta) / denom
			if v < 0.01 {
				v = 0.01
			}
			return v
		}
		for i := range out {
			if out[i].TradeDate >= ev.TradeDate {
				continue
			}
			out[i].Open = adjustPrice(out[i].Open)
			out[i].Close = adjustPrice(out[i].Close)
			out[i].High = adjustPrice(out[i].High)
			out[i].Low = adjustPrice(out[i].Low)
		}
	}

	// 统一保留两位小数并按前复权收盘价重算涨跌幅。
	var prevClose float64
	for i := range out {
		out[i].Open = round2(out[i].Open)
		out[i].Close = round2(out[i].Close)
		out[i].High = round2(out[i].High)
		out[i].Low = round2(out[i].Low)
		if prevClose > 0 && out[i].Close > 0 {
			out[i].PctChg = round2((out[i].Close - prevClose) / prevClose * 100)
		}
		prevClose = out[i].Close
	}
	return out
}
