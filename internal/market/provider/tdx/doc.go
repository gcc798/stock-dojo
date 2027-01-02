// Package tdx 实现「通达信 TCP」数据源协议适配与元信息契约。
//
// 通达信公开券商行情节点 TCP 二进制协议适配器（全市场码表、前复权日/周/月 K、1m 分时、五档盘口与全市场快照自算情绪池）。
// 本包属于 internal/market/provider 平级供应商层，不反向依赖上层业务包。
package tdx

import "stock-dojo/internal/market/provider"

// Info 描述该数据源的统一注册元信息。
var Info = provider.Meta{
	ID:           "tdx",
	DisplayName:  "通达信 TCP",
	Category:     "a_share_free",
	RequiresAuth: false,
}
