package tsstore

import (
	"context"
)

// APIMetricSummary 汇总 DuckDB 中沉淀的第三方接口历史耗时与失败统计。
type APIMetricSummary struct {
	Provider   string  `json:"provider"`    // 服务商
	Endpoint   string  `json:"endpoint"`    // 接口标识
	TotalCalls int64   `json:"total_calls"` // 累计调用次数
	TotalFails int64   `json:"total_fails"` // 累计失败次数
	AvgMS      float64 `json:"avg_ms"`      // 平均耗时（毫秒）
	MaxP95MS   float64 `json:"max_p95_ms"`  // 历史最高 P95 耗时（毫秒）
}

// QueryAPIMetricsSummary 使用 DuckDB 聚合查询历史第三方接口平均耗时与最高 P95 耗时。
func (s *Store) QueryAPIMetricsSummary(ctx context.Context) ([]APIMetricSummary, error) {
	if s == nil || s.db == nil {
		return nil, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	rows, err := s.db.QueryContext(ctx, `
		SELECT provider, endpoint,
			CAST(MAX(calls) AS BIGINT) AS total_calls,
			CAST(MAX(failures) AS BIGINT) AS total_fails,
			ROUND(AVG(avg_ms), 1) AS avg_ms,
			ROUND(MAX(p95_ms), 1) AS max_p95_ms
		FROM api_call_metrics
		GROUP BY provider, endpoint
		ORDER BY max_p95_ms DESC, provider, endpoint`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []APIMetricSummary
	for rows.Next() {
		var m APIMetricSummary
		if err := rows.Scan(&m.Provider, &m.Endpoint, &m.TotalCalls, &m.TotalFails, &m.AvgMS, &m.MaxP95MS); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}
