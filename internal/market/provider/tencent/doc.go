// Package tencent 实现「腾讯财经」数据源协议适配与元信息契约。
//
// 腾讯公开行情 HTTP 适配器（批量实时报价、换手/量比/PE/流通市值、宽基指数、1m 分时、原生前复权日/周/月 K 与标的搜索）。
// 本包属于 internal/market/provider 平级供应商层，不反向依赖上层业务包。
package tencent

import "stock-dojo/internal/market/provider"

// Info 描述该数据源的统一注册元信息。
var Info = provider.Meta{
	ID:           "tencent",
	DisplayName:  "腾讯财经",
	Category:     "a_share_free",
	RequiresAuth: false,
}
