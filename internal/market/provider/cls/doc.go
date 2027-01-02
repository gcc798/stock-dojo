// Package cls 实现「财联社电报」数据源协议适配与元信息契约。
//
// 财联社公开电报流 HTTP 适配器（无金十配置或日额度耗尽时的免费盘中快讯接管源）。
// 本包属于 internal/market/provider 平级供应商层，不反向依赖上层业务包。
package cls

import "stock-dojo/internal/market/provider"

// Info 描述该数据源的统一注册元信息。
var Info = provider.Meta{
	ID:           "cls",
	DisplayName:  "财联社电报",
	Category:     "disclosure_intel",
	RequiresAuth: false,
}
