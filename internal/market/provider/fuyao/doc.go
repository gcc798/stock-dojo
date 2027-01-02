// Package fuyao 实现「同花顺扶摇」数据源协议适配与元信息契约。
//
// 同花顺扶摇官方 A 股综合主源适配器（报价、前复权日 K、宽基指数、交易日历、涨停/炸板/跌停/连板专题池、龙虎榜与公告资讯）。
// 本包属于 internal/market/provider 平级供应商层，不反向依赖上层业务包。
package fuyao

import "stock-dojo/internal/market/provider"

// Info 描述该数据源的统一注册元信息。
var Info = provider.Meta{
	ID:           "fuyao",
	DisplayName:  "同花顺扶摇",
	Category:     "a_share_primary",
	RequiresAuth: true,
}
