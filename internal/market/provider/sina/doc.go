// Package sina 实现「新浪财经」数据源协议适配与元信息契约。
//
// 新浪公开行情 HTTP 适配器（批量实时快照与买五卖五盘口、沪深 5m 当日分时）。
// 本包属于 internal/market/provider 平级供应商层，不反向依赖上层业务包。
package sina

import "stock-dojo/internal/market/provider"

// Info 描述该数据源的统一注册元信息。
var Info = provider.Meta{
	ID:           "sina",
	DisplayName:  "新浪财经",
	Category:     "a_share_free",
	RequiresAuth: false,
}
