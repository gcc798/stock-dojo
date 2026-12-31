package knowledge

import "context"

// RadarReportRecord 保存持久化在 SQLite 中的实战看板研判快照记录。
type RadarReportRecord struct {
	ID           string `json:"id"`            // 本次扫描唯一标识
	MasterID     string `json:"master_id"`     // 归属的大师标识
	TradeDate    string `json:"trade_date"`    // 对应交易日（YYYY-MM-DD）
	SessionState string `json:"session_state"` // 交易时段状态
	Mode         string `json:"mode"`          // 刷新模式：fast（纯客观快刷）/ ai（含大师深度研判）
	CapturedAt   string `json:"captured_at"`   // 采集时间（YYYY-MM-DD HH:MM:SS）
	ReportJSON   string `json:"report_json"`   // 完整看板 JSON 载荷
	CreatedNS    int64  `json:"created_ns"`    // 创建时间戳（纳秒）
}

// RadarStore 定义实战看板历史报告的持久化读写契约。
type RadarStore interface {
	SaveRadarReport(ctx context.Context, rec RadarReportRecord) error
	LatestRadarReport(ctx context.Context, masterID string) (RadarReportRecord, error)
	ListRadarReports(ctx context.Context, masterID string, limit int) ([]RadarReportRecord, error)
}
