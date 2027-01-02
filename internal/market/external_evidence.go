package market

import "time"

// ExternalEvidence 表示来自任意外部快讯或跨市场宏观数据源的标准化证据条目
// （统一承载金十 MCP、财联社电报与 Yahoo 外围宏观，避免上层业务绑定具体供应商）。
type ExternalEvidence struct {
	Kind   string    `json:"kind"`             // 证据类别：快讯 / 日历 / 报价
	ID     string    `json:"id,omitempty"`     // 上游快讯标识或品种代码
	Source string    `json:"source,omitempty"` // 来源标识（如 jin10 / cls / yahoo）
	Text   string    `json:"text"`             // 用于研判的紧凑证据文本
	At     time.Time `json:"at"`               // 上游原始事件或行情时间（Asia/Shanghai）
	URL    string    `json:"url,omitempty"`    // 可供核对的原文链接
}
