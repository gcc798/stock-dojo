package tsstore

import (
	"context"
	"fmt"
)

func (s *Store) initSchema(ctx context.Context) error {
	stmts := []string{
		`CREATE TABLE IF NOT EXISTS on_demand_intraday (
			trade_date VARCHAR, code VARCHAR, provider VARCHAR, minute VARCHAR, point_json VARCHAR,
			PRIMARY KEY (trade_date, code, provider, minute)
		)`,
		`CREATE TABLE IF NOT EXISTS external_quote_samples (
			provider VARCHAR, code VARCHAR, source_ns BIGINT, quote_json VARCHAR,
			PRIMARY KEY (provider, code, source_ns)
		)`,
		`CREATE TABLE IF NOT EXISTS intraday_points (
			trade_date VARCHAR NOT NULL,
			code VARCHAR NOT NULL,
			minute VARCHAR NOT NULL,
			price DOUBLE NOT NULL,
			avg_price DOUBLE NOT NULL,
			volume DOUBLE NOT NULL,
			amount DOUBLE NOT NULL,
			pct_chg DOUBLE NOT NULL,
			captured_ns BIGINT NOT NULL
		)`,
		`ALTER TABLE intraday_points ADD COLUMN IF NOT EXISTS source VARCHAR DEFAULT ''`,
		`ALTER TABLE intraday_points ADD COLUMN IF NOT EXISTS interval_minutes INTEGER DEFAULT 0`,
		`CREATE TABLE IF NOT EXISTS market_snapshots (
			run_id VARCHAR NOT NULL,
			trade_date VARCHAR NOT NULL,
			captured_at VARCHAR NOT NULL,
			session_state VARCHAR NOT NULL,
			master_id VARCHAR NOT NULL,
			mode VARCHAR NOT NULL,
			sh_pct DOUBLE NOT NULL,
			sz_pct DOUBLE NOT NULL,
			cyb_pct DOUBLE NOT NULL,
			total_amount_yi DOUBLE NOT NULL,
			limit_up_cnt INTEGER NOT NULL,
			broken_cnt INTEGER NOT NULL,
			limit_down_cnt INTEGER NOT NULL,
			broken_rate_pct DOUBLE NOT NULL,
			max_lbc INTEGER NOT NULL,
			total_ms BIGINT NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS candidate_snapshots (
			run_id VARCHAR NOT NULL,
			trade_date VARCHAR NOT NULL,
			captured_at VARCHAR NOT NULL,
			master_id VARCHAR NOT NULL,
			code VARCHAR NOT NULL,
			name VARCHAR NOT NULL,
			track_id VARCHAR NOT NULL,
			is_watchlist BOOLEAN NOT NULL,
			price DOUBLE NOT NULL,
			pct_chg DOUBLE NOT NULL,
			est_vol_ratio DOUBLE NOT NULL,
			turnover DOUBLE NOT NULL,
			amount_yi DOUBLE NOT NULL,
			main_flow_wan DOUBLE NOT NULL,
			score DOUBLE NOT NULL,
			verdict VARCHAR NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS api_call_metrics (
			run_id VARCHAR NOT NULL,
			captured_at VARCHAR NOT NULL,
			provider VARCHAR NOT NULL,
			endpoint VARCHAR NOT NULL,
			calls BIGINT NOT NULL,
			failures BIGINT NOT NULL,
			cache_hits BIGINT NOT NULL,
			avg_ms DOUBLE NOT NULL,
			p95_ms DOUBLE NOT NULL,
			max_ms DOUBLE NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS llm_traces (
			trace_id VARCHAR NOT NULL,
			req_id VARCHAR NOT NULL,
			scene VARCHAR NOT NULL,
			master_id VARCHAR NOT NULL,
			chat_id VARCHAR NOT NULL,
			chat_title VARCHAR NOT NULL,
			stock_code VARCHAR NOT NULL,
			stock_name VARCHAR NOT NULL,
			source_scene VARCHAR NOT NULL,
			provider VARCHAR NOT NULL,
			model VARCHAR NOT NULL,
			thinking BOOLEAN NOT NULL,
			skills_json VARCHAR NOT NULL,
			tools_json VARCHAR NOT NULL,
			llm_step_cnt INTEGER NOT NULL,
			tool_call_cnt INTEGER NOT NULL,
			ttft_ms BIGINT NOT NULL,
			total_ms BIGINT NOT NULL,
			cache_hit_tokens INTEGER NOT NULL,
			cache_miss_tokens INTEGER NOT NULL,
			output_tokens INTEGER NOT NULL,
			total_tokens INTEGER NOT NULL,
			est_cost_rmb DOUBLE NOT NULL,
			status VARCHAR NOT NULL,
			error_msg VARCHAR NOT NULL,
			input_preview VARCHAR NOT NULL,
			output_preview VARCHAR NOT NULL,
			rating INTEGER NOT NULL,
			review_note VARCHAR NOT NULL,
			started_at VARCHAR NOT NULL,
			created_ns BIGINT NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS llm_observations (
			obs_id VARCHAR NOT NULL,
			trace_id VARCHAR NOT NULL,
			seq INTEGER NOT NULL,
			kind VARCHAR NOT NULL,
			name VARCHAR NOT NULL,
			model VARCHAR NOT NULL,
			thinking BOOLEAN NOT NULL,
			started_offset_ms BIGINT NOT NULL,
			duration_ms BIGINT NOT NULL,
			ttft_ms BIGINT NOT NULL,
			cache_hit_tokens INTEGER NOT NULL,
			cache_miss_tokens INTEGER NOT NULL,
			output_tokens INTEGER NOT NULL,
			finish_reason VARCHAR NOT NULL,
			status VARCHAR NOT NULL,
			error_msg VARCHAR NOT NULL,
			input_text VARCHAR NOT NULL,
			reasoning_text VARCHAR NOT NULL,
			output_text VARCHAR NOT NULL,
			truncated BOOLEAN NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS decision_signals (
			signal_id VARCHAR NOT NULL,
			run_id VARCHAR NOT NULL,
			trace_id VARCHAR NOT NULL,
			trade_date VARCHAR NOT NULL,
			captured_at VARCHAR NOT NULL,
			master_id VARCHAR NOT NULL,
			code VARCHAR NOT NULL,
			name VARCHAR NOT NULL,
			sector_name VARCHAR NOT NULL,
			session_phase VARCHAR NOT NULL,
			cycle_stage VARCHAR NOT NULL,
			is_focus BOOLEAN NOT NULL,
			is_watchlist BOOLEAN NOT NULL,
			data_quality VARCHAR NOT NULL,
			raw_verdict VARCHAR NOT NULL,
			final_verdict VARCHAR NOT NULL,
			guardrail_reason VARCHAR NOT NULL,
			strategy_tag VARCHAR NOT NULL,
			objective_score DOUBLE NOT NULL,
			anchor_price DOUBLE NOT NULL,
			invalid_signal VARCHAR NOT NULL,
			status VARCHAR NOT NULL,
			created_ns BIGINT NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS signal_outcomes (
			signal_id VARCHAR NOT NULL,
			horizon_days INTEGER NOT NULL,
			eval_status VARCHAR NOT NULL,
			unable_reason VARCHAR NOT NULL,
			outcome VARCHAR NOT NULL,
			close_return_pct DOUBLE NOT NULL,
			max_favorable_pct DOUBLE NOT NULL,
			max_adverse_pct DOUBLE NOT NULL,
			first_hit VARCHAR NOT NULL,
			first_hit_days INTEGER NOT NULL,
			end_trade_date VARCHAR NOT NULL,
			evaluated_at VARCHAR NOT NULL
		)`,
	}
	for _, stmt := range stmts {
		if _, err := s.db.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("初始化 DuckDB 表结构: %w", err)
		}
	}
	return nil
}
