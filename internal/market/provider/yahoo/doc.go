// Package yahoo 实现「Yahoo 外围宏观」数据源协议适配与元信息契约。
//
// Yahoo Finance 公开 JSON 适配器（无金十时的外围 5 指标宏观兜底：纳指、标普、黄金、原油、离岸人民币）。
// 本包属于 internal/market/provider 平级供应商层，不反向依赖上层业务包。
package yahoo

import "stock-dojo/internal/market/provider"

// Info 描述该数据源的统一注册元信息。
var Info = provider.Meta{
	ID:           "yahoo",
	DisplayName:  "Yahoo 外围宏观",
	Category:     "global_macro",
	RequiresAuth: false,
}
