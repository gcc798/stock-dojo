// Package cninfo 实现「巨潮资讯」数据源协议适配与元信息契约。
//
// 巨潮资讯法定信息披露 HTTP 适配器（沪深京全市场个股法定公告与业绩披露）。
// 本包属于 internal/market/provider 平级供应商层，不反向依赖上层业务包。
package cninfo

import "stock-dojo/internal/market/provider"

// Info 描述该数据源的统一注册元信息。
var Info = provider.Meta{
	ID:           "cninfo",
	DisplayName:  "巨潮资讯",
	Category:     "disclosure_intel",
	RequiresAuth: false,
}
