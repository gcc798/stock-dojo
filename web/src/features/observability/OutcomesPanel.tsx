import { useCallback, useEffect, useState } from "react";
import { RefreshCw, ShieldAlert } from "lucide-react";
import { fetchJSON } from "../../api/client";

type OutcomeGroupStat = {
  group_key: string;
  total_signals: number;
  completed_count: number;
  unable_count: number;
  hit_count: number;
  miss_count: number;
  neutral_count: number;
  hit_rate_pct: number;
  avg_close_ret_pct: number;
  avg_max_fav_pct: number;
  avg_max_adv_pct: number;
  first_hit_tp_pct: number;
  calibration_hint: "insufficient" | "upgrade" | "downgrade" | "stable" | string;
};

type SignalWithOutcome = {
  signal_id: string;
  trade_date: string;
  captured_at: string;
  master_id: string;
  code: string;
  name: string;
  sector_name: string;
  session_phase: string;
  cycle_stage: string;
  is_focus: boolean;
  data_quality: string;
  raw_verdict: string;
  final_verdict: string;
  guardrail_reason: string;
  strategy_tag: string;
  anchor_price: number;
  horizon_days: number;
  eval_status: string;
  unable_reason?: string;
  outcome?: string;
  close_return_pct: number;
  max_favorable_pct: number;
  max_adverse_pct: number;
  first_hit?: string;
  first_hit_days?: number;
  end_trade_date?: string;
};

type OutcomeStatsSummary = {
  horizon_days: number;
  overall: OutcomeGroupStat;
  by_session: OutcomeGroupStat[];
  by_cycle: OutcomeGroupStat[];
  by_strategy: OutcomeGroupStat[];
  by_quality: OutcomeGroupStat[];
  top_miss_cases: SignalWithOutcome[];
};

function fmtSignedPct(v: number): string {
  return `${v >= 0 ? "+" : ""}${v.toFixed(2)}%`;
}

function calibrationLabel(hint: string): string {
  switch (hint) {
    case "upgrade":
      return "表现优秀 (≥60%)";
    case "downgrade":
      return "需排查优化 (≤40%)";
    case "stable":
      return "表现平稳";
    default:
      return "样本不足 (<10)";
  }
}

/** 后验绩效闭环面板：展示 T+1/T+3/T+5 对账胜率、多维下钻与手动结算入口。 */
export function OutcomesPanel({ masterId }: { masterId: string }) {
  const [horizon, setHorizon] = useState<1 | 3 | 5>(3);
  const [focusOnly, setFocusOnly] = useState(true);
  const [stats, setStats] = useState<OutcomeStatsSummary | null>(null);
  const [signals, setSignals] = useState<SignalWithOutcome[]>([]);
  const [loading, setLoading] = useState(false);
  const [evaluating, setEvaluating] = useState(false);
  const [notice, setNotice] = useState("");
  const [errorMsg, setErrorMsg] = useState("");

  const loadData = useCallback(async (signal?: AbortSignal) => {
    setLoading(true);
    setErrorMsg("");
    try {
      const qs = new URLSearchParams({
        horizon: String(horizon),
        focus_only: focusOnly ? "true" : "false",
        limit: "100",
      });
      if (masterId) qs.set("master_id", masterId);
      const [statsData, listData] = await Promise.all([
        fetchJSON<OutcomeStatsSummary>(`/api/outcomes/stats?${qs.toString()}`, { signal }, "读取后验统计失败"),
        fetchJSON<{ items?: SignalWithOutcome[] }>(`/api/outcomes/signals?${qs.toString()}`, { signal }, "读取信号明细失败"),
      ]);
      if (signal?.aborted) return;
      setStats(statsData);
      setSignals(Array.isArray(listData.items) ? listData.items : []);
    } catch (err) {
      if (signal?.aborted) return;
      setErrorMsg(err instanceof Error ? err.message : "读取后验绩效失败");
    } finally {
      if (!signal?.aborted) setLoading(false);
    }
  }, [horizon, focusOnly, masterId]);

  useEffect(() => {
    const controller = new AbortController();
    void loadData(controller.signal);
    return () => controller.abort();
  }, [loadData]);

  const handleEvaluate = async () => {
    setEvaluating(true);
    setNotice("");
    setErrorMsg("");
    try {
      const body = await fetchJSON<{ completed?: number; unable?: number }>(
        "/api/outcomes/evaluate",
        { method: "POST" },
        "触发盘后对账失败",
      );
      setNotice(`对账完成：新结清 ${body.completed ?? 0} 条，待满窗口/缺日K ${body.unable ?? 0} 条`);
      await loadData();
    } catch (err) {
      setErrorMsg(err instanceof Error ? err.message : "触发盘后对账失败");
    } finally {
      setEvaluating(false);
    }
  };

  const ov = stats?.overall;
  return (
    <div className="obs-subpanel">
      <div className="obs-subpanel-bar">
        <div className="obs-subpanel-controls">
          {([1, 3, 5] as const).map((d) => (
            <button
              key={d}
              type="button"
              className={`obs-chip ${horizon === d ? "active" : ""}`}
              onClick={() => setHorizon(d)}
            >
              T+{d} 窗口
            </button>
          ))}
          <button
            type="button"
            className={`obs-chip ${focusOnly ? "active" : ""}`}
            onClick={() => setFocusOnly((v) => !v)}
          >
            仅看精选 Focus
          </button>
        </div>
        <div className="obs-subpanel-actions">
          {notice && <span className="obs-muted-sm">{notice}</span>}
          <button
            type="button"
            className="radar-btn secondary"
            disabled={evaluating || loading}
            onClick={() => void handleEvaluate()}
          >
            <RefreshCw size={13} className={evaluating ? "spin" : ""} />
            {evaluating ? "对账中…" : "立即盘后对账"}
          </button>
        </div>
      </div>

      {errorMsg && (
        <div className="radar-notice error" role="alert">
          <span>{errorMsg}</span>
        </div>
      )}

      <div className="obs-outcome-cards">
        <div className="obs-stat-card">
          <small>已结清 / 总信号</small>
          <b>{ov ? `${ov.completed_count} / ${ov.total_signals}` : "--"}</b>
          <span className="obs-muted-xs">待结清 {ov?.unable_count ?? 0}（不入分母）</span>
        </div>
        <div className="obs-stat-card">
          <small>T+{horizon} 胜率（±2%中性带）</small>
          <b>{ov && ov.completed_count > 0 ? `${ov.hit_rate_pct.toFixed(1)}%` : "--"}</b>
          <span className="obs-muted-xs">{ov ? calibrationLabel(ov.calibration_hint) : "--"}</span>
        </div>
        <div className="obs-stat-card">
          <small>平均收盘收益</small>
          <b>{ov && ov.completed_count > 0 ? fmtSignedPct(ov.avg_close_ret_pct) : "--"}</b>
          <span className="obs-muted-xs">命中 {ov?.hit_count ?? 0} · 失误 {ov?.miss_count ?? 0}</span>
        </div>
        <div className="obs-stat-card">
          <small>平均最大浮盈 / 回撤</small>
          <b>{ov && ov.completed_count > 0 ? `${fmtSignedPct(ov.avg_max_fav_pct)} / ${fmtSignedPct(ov.avg_max_adv_pct)}` : "--"}</b>
          <span className="obs-muted-xs">先止盈占比 {ov ? `${ov.first_hit_tp_pct.toFixed(1)}%` : "--"}</span>
        </div>
      </div>

      {stats && (stats.by_session.length > 0 || stats.by_cycle.length > 0) && (
        <div className="obs-group-grid">
          {[
            { title: "按交易时段分组", rows: stats.by_session },
            { title: "按大盘情绪周期分组", rows: stats.by_cycle },
            { title: "按大师战法分组", rows: stats.by_strategy },
          ].map((sec) => (
            <div key={sec.title} className="obs-group-card">
              <div className="obs-group-title">{sec.title}</div>
              {sec.rows.length === 0 ? (
                <div className="obs-muted-sm">暂无数据</div>
              ) : (
                <div className="obs-group-rows">
                  {sec.rows.map((r) => (
                    <div key={r.group_key} className="obs-group-row">
                      <span>{r.group_key}（{r.completed_count}/{r.total_signals}）</span>
                      <span>
                        胜率 {r.completed_count > 0 ? `${r.hit_rate_pct.toFixed(1)}%` : "--"} · 均收 {r.completed_count > 0 ? fmtSignedPct(r.avg_close_ret_pct) : "--"}
                      </span>
                    </div>
                  ))}
                </div>
              )}
            </div>
          ))}
        </div>
      )}

      <div className="obs-table-wrap">
        <table className="obs-outcome-table">
          <thead>
            <tr>
              <th>交易日 / 时段</th>
              <th>标的</th>
              <th>结论 / 护栏</th>
              <th>基准价</th>
              <th>T+{horizon} 收盘</th>
              <th>最大浮盈 / 回撤</th>
              <th>路径先触达</th>
              <th>状态</th>
            </tr>
          </thead>
          <tbody>
            {signals.length === 0 ? (
              <tr>
                <td colSpan={8} className="obs-table-empty">
                  {loading ? "加载中…" : "暂无已沉淀的决策信号。触发大师重评后将自动入库并在盘后 15:15 自动对账。"}
                </td>
              </tr>
            ) : (
              signals.map((s) => (
                <tr key={s.signal_id}>
                  <td>{s.trade_date} · {s.session_phase}</td>
                  <td>
                    <b>{s.name || s.code}</b> <span className="obs-muted-sm">{s.code}</span>
                  </td>
                  <td>
                    <span>{s.final_verdict}</span>
                    {s.guardrail_reason && (
                      <div className="obs-guardrail-note">
                        <ShieldAlert size={11} />
                        <span>{s.guardrail_reason}</span>
                      </div>
                    )}
                  </td>
                  <td>{s.anchor_price.toFixed(2)}</td>
                  <td>{s.eval_status === "completed" ? fmtSignedPct(s.close_return_pct) : "--"}</td>
                  <td>
                    {s.eval_status === "completed"
                      ? `${fmtSignedPct(s.max_favorable_pct)} / ${fmtSignedPct(s.max_adverse_pct)}`
                      : "--"}
                  </td>
                  <td>
                    {s.eval_status === "completed"
                      ? s.first_hit === "take_profit"
                        ? `先止盈 (T+${s.first_hit_days})`
                        : s.first_hit === "stop_loss"
                          ? `先止损 (T+${s.first_hit_days})`
                          : "未触达"
                      : "--"}
                  </td>
                  <td>
                    {s.eval_status === "completed" ? s.outcome : `待结清 (${s.unable_reason || "pending"})`}
                  </td>
                </tr>
              ))
            )}
          </tbody>
        </table>
      </div>
    </div>
  );
}
