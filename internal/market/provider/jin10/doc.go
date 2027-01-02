// Package jin10 实现「金十数据」Streamable HTTP MCP 协议客户端、定时采集与快照查询。
//
// 提供实时财经快讯、财经日历、深度资讯与跨市场白名单品种报价/K 线。
// 本包属于 internal/market/provider 平级供应商层，不反向依赖上层业务包。
package jin10

import "stock-dojo/internal/market/provider"

// Info 描述该数据源的统一注册元信息。
var Info = provider.Meta{
	ID:           "jin10",
	DisplayName:  "金十数据",
	Category:     "disclosure_intel",
	RequiresAuth: true,
}
