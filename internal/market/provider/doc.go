// Package provider 定义统一数据与时间底座下所有外部数据源适配器的公共目录与元数据规范。
//
// 所有第三方供应商（fuyao、tdx、tencent、sina、cninfo、jin10、cls、yahoo）
// 均作为本目录下的平级子包组织，不得反向依赖上层策略或 Agent 包。
package provider

// Meta 描述单个数据源适配器的稳定标识、中文名、类目与鉴权要求。
type Meta struct {
	ID           string // 供应商内部唯一标识
	DisplayName  string // 中文展示名
	Category     string // 所属类目：a_share_primary / a_share_free / disclosure_intel / global_macro
	RequiresAuth bool   // 是否需要 API Key / Token
}
