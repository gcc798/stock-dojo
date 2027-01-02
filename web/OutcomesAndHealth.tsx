import { useCallback, useEffect, useState } from "react";
import { Activity, RefreshCw, ShieldAlert } from "lucide-react";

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

type ProviderHealth = {
  provider: string;
  status: string;
  cooldown_until?: string;
  calls: number;
  failures: number;
  cache_hits: number;
  success_rate_pct: number;
  avg_ms: number;
  p95_ms: number;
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

const PROVIDER_LABELS: Record<string, { zh: string; desc: string }> = {
  fuyao: { zh: "同花顺扶摇", desc: "A股核心综合主源" },
  tdx: { zh: "通达信 TCP", desc: "全市场码表/前复权K线/快照" },
  tencent: { zh: "腾讯财经", desc: "批量报价/指标/1m分时/前复权K线" },
  sina: { zh: "新浪财经", desc: "批量快照五档/5m分时" },
  cninfo: { zh: "巨潮资讯", desc: "法定个股公告" },
  cls: { zh: "财联社电报", desc: "免费盘中快讯" },
  yahoo: { zh: "Yahoo 外围宏观", desc: "纳指/标普/金/油/汇率兜底" },
  jin10: { zh: "金十数据", desc: "MCP 快讯/日历/外围报价" },
  sqlite: { zh: "SQLite 缓存", desc: "本地已收盘日K缓存" },
  memory: { zh: "内存缓存", desc: "进程内短周期缓存" },
};

function providerDisplay(code: string): { zh: string; desc: string } {
  return PROVIDER_LABELS[code.toLowerCase()] || { zh: code.toUpperCase(), desc: "外部数据源" };
}

function providerStatusLabel(status: string): string {
  switch (status) {
    case "ok":
      return "正常";
    case "degraded":
      return "降级";
    case "circuit_open":
      return "熔断冷却";
    case "unconfigured":
      return "未配置";
    default:
      return status;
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

  const loadData = useCallback(async () => {
    setLoading(true);
    try {
      const qs = new URLSearchParams({
        horizon: String(horizon),
        focus_only: focusOnly ? "true" : "false",
        limit: "100",
      });
      if (masterId) qs.set("master_id", masterId);
      const [statsRes, listRes] = await Promise.all([
        fetch(`/api/outcomes/stats?${qs.toString()}`),
        fetch(`/api/outcomes/signals?${qs.toString()}`),
      ]);
      if (statsRes.ok) {
        setStats((await statsRes.json()) as OutcomeStatsSummary);
      }
      if (listRes.ok) {
        const body = (await listRes.json()) as { items?: SignalWithOutcome[] };
        setSignals(Array.isArray(body.items) ? body.items : []);
      }
    } finally {
      setLoading(false);
    }
  }, [horizon, focusOnly, masterId]);

  useEffect(() => {
    void loadData();
  }, [loadData]);

  const handleEvaluate = async () => {
    setEvaluating(true);
    setNotice("");
    try {
      const res = await fetch("/api/outcomes/evaluate", { method: "POST" });
      if (res.ok) {
        const body = (await res.json()) as { completed?: number; unable?: number };
        setNotice(`对账完成：新结清 ${body.completed ?? 0} 条，待满窗口/缺日K ${body.unable ?? 0} 条`);
        await loadData();
      }
    } finally {
      setEvaluating(false);
    }
  };

  const ov = stats?.overall;
  return (
    <div style={{ padding: "16px", display: "flex", flexDirection: "column", gap: "16px" }}>
      <div style={{ display: "flex", flexWrap: "wrap", alignItems: "center", justifyContent: "space-between", gap: "12px" }}>
        <div style={{ display: "flex", alignItems: "center", gap: "8px" }}>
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
        <div style={{ display: "flex", alignItems: "center", gap: "10px" }}>
          {notice && <span style={{ fontSize: "12px", color: "var(--muted)" }}>{notice}</span>}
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

      {/* 全局汇总卡 */}
      <div style={{ display: "grid", gridTemplateColumns: "repeat(auto-fit, minmax(150px, 1fr))", gap: "10px" }}>
        <div className="obs-stat-card">
          <small>已结清 / 总信号</small>
          <b>{ov ? `${ov.completed_count} / ${ov.total_signals}` : "--"}</b>
          <span style={{ fontSize: "11px", color: "var(--muted)" }}>待结清 {ov?.unable_count ?? 0}（不入分母）</span>
        </div>
        <div className="obs-stat-card">
          <small>T+{horizon} 胜率（±2%中性带）</small>
          <b>{ov && ov.completed_count > 0 ? `${ov.hit_rate_pct.toFixed(1)}%` : "--"}</b>
          <span style={{ fontSize: "11px", color: "var(--muted)" }}>{ov ? calibrationLabel(ov.calibration_hint) : "--"}</span>
        </div>
        <div className="obs-stat-card">
          <small>平均收盘收益</small>
          <b>{ov && ov.completed_count > 0 ? fmtSignedPct(ov.avg_close_ret_pct) : "--"}</b>
          <span style={{ fontSize: "11px", color: "var(--muted)" }}>命中 {ov?.hit_count ?? 0} · 失误 {ov?.miss_count ?? 0}</span>
        </div>
        <div className="obs-stat-card">
          <small>平均最大浮盈 / 回撤</small>
          <b>{ov && ov.completed_count > 0 ? `${fmtSignedPct(ov.avg_max_fav_pct)} / ${fmtSignedPct(ov.avg_max_adv_pct)}` : "--"}</b>
          <span style={{ fontSize: "11px", color: "var(--muted)" }}>先止盈占比 {ov ? `${ov.first_hit_tp_pct.toFixed(1)}%` : "--"}</span>
        </div>
      </div>

      {/* 多维胜率分组 */}
      {stats && (stats.by_session.length > 0 || stats.by_cycle.length > 0) && (
        <div style={{ display: "grid", gridTemplateColumns: "repeat(auto-fit, minmax(280px, 1fr))", gap: "12px" }}>
          {[
            { title: "按交易时段分组", rows: stats.by_session },
            { title: "按大盘情绪周期分组", rows: stats.by_cycle },
            { title: "按大师战法分组", rows: stats.by_strategy },
          ].map((sec) => (
            <div key={sec.title} style={{ border: "1px solid var(--border)", borderRadius: "8px", padding: "10px 12px" }}>
              <div style={{ fontSize: "13px", fontWeight: 600, marginBottom: "8px" }}>{sec.title}</div>
              {sec.rows.length === 0 ? (
                <div style={{ fontSize: "12px", color: "var(--muted)" }}>暂无数据</div>
              ) : (
                <div style={{ display: "flex", flexDirection: "column", gap: "6px" }}>
                  {sec.rows.map((r) => (
                    <div key={r.group_key} style={{ display: "flex", justifyContent: "space-between", fontSize: "12px" }}>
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

      {/* 信号对账明细表 */}
      <div style={{ border: "1px solid var(--border)", borderRadius: "8px", overflowX: "auto" }}>
        <table style={{ width: "100%", borderCollapse: "collapse", fontSize: "12px" }}>
          <thead>
            <tr style={{ borderBottom: "1px solid var(--border)", textAlign: "left", color: "var(--muted)" }}>
              <th style={{ padding: "8px 10px" }}>交易日 / 时段</th>
              <th style={{ padding: "8px 10px" }}>标的</th>
              <th style={{ padding: "8px 10px" }}>结论 / 护栏</th>
              <th style={{ padding: "8px 10px" }}>基准价</th>
              <th style={{ padding: "8px 10px" }}>T+{horizon} 收盘</th>
              <th style={{ padding: "8px 10px" }}>最大浮盈 / 回撤</th>
              <th style={{ padding: "8px 10px" }}>路径先触达</th>
              <th style={{ padding: "8px 10px" }}>状态</th>
            </tr>
          </thead>
          <tbody>
            {signals.length === 0 ? (
              <tr>
                <td colSpan={8} style={{ padding: "18px", textAlign: "center", color: "var(--muted)" }}>
                  {loading ? "加载中…" : "暂无已沉淀的决策信号。触发大师重评后将自动入库并在盘后 15:15 自动对账。"}
                </td>
              </tr>
            ) : (
              signals.map((s) => (
                <tr key={s.signal_id} style={{ borderBottom: "1px solid var(--border)" }}>
                  <td style={{ padding: "8px 10px" }}>{s.trade_date} · {s.session_phase}</td>
                  <td style={{ padding: "8px 10px" }}>
                    <b>{s.name || s.code}</b> <span style={{ color: "var(--muted)" }}>{s.code}</span>
                  </td>
                  <td style={{ padding: "8px 10px" }}>
                    <span>{s.final_verdict}</span>
                    {s.guardrail_reason && (
                      <div style={{ fontSize: "11px", color: "var(--warn, #d97706)" }}>
                        <ShieldAlert size={11} style={{ display: "inline", marginRight: "3px" }} />
                        {s.guardrail_reason}
                      </div>
                    )}
                  </td>
                  <td style={{ padding: "8px 10px" }}>{s.anchor_price.toFixed(2)}</td>
                  <td style={{ padding: "8px 10px" }}>
                    {s.eval_status === "completed" ? fmtSignedPct(s.close_return_pct) : "--"}
                  </td>
                  <td style={{ padding: "8px 10px" }}>
                    {s.eval_status === "completed"
                      ? `${fmtSignedPct(s.max_favorable_pct)} / ${fmtSignedPct(s.max_adverse_pct)}`
                      : "--"}
                  </td>
                  <td style={{ padding: "8px 10px" }}>
                    {s.eval_status === "completed"
                      ? s.first_hit === "take_profit"
                        ? `先止盈 (T+${s.first_hit_days})`
                        : s.first_hit === "stop_loss"
                          ? `先止损 (T+${s.first_hit_days})`
                          : "未触达"
                      : "--"}
                  </td>
                  <td style={{ padding: "8px 10px" }}>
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

/** 统一数据底座健康度面板：展示各数据源的熔断冷却、成功率与耗时指标。 */
export function MarketHealthPanel() {
  const [providers, setProviders] = useState<ProviderHealth[]>([]);
  const [loading, setLoading] = useState(false);

  const loadHealth = useCallback(async () => {
    setLoading(true);
    try {
      const res = await fetch("/api/market/health");
      if (res.ok) {
        const body = (await res.json()) as { providers?: ProviderHealth[] };
        setProviders(Array.isArray(body.providers) ? body.providers : []);
      }
    } finally {
      setLoading(false);
    }
  }, []);

  useEffect(() => {
    void loadHealth();
  }, [loadHealth]);

  return (
    <div style={{ padding: "16px", display: "flex", flexDirection: "column", gap: "14px" }}>
      <div style={{ display: "flex", justifyContent: "space-between", alignItems: "center" }}>
        <div style={{ display: "flex", alignItems: "center", gap: "8px", fontSize: "13px", fontWeight: 600 }}>
          <Activity size={14} /> 统一数据与时间底座健康度
        </div>
        <button type="button" className="radar-btn secondary" disabled={loading} onClick={() => void loadHealth()}>
          <RefreshCw size={13} className={loading ? "spin" : ""} />
          刷新健康状态
        </button>
      </div>

      <div style={{ display: "grid", gridTemplateColumns: "repeat(auto-fit, minmax(230px, 1fr))", gap: "10px" }}>
        {providers.map((p) => {
          const info = providerDisplay(p.provider);
          return (
          <div key={p.provider} style={{ border: "1px solid var(--border)", borderRadius: "8px", padding: "12px" }}>
            <div style={{ display: "flex", justifyContent: "space-between", alignItems: "flex-start", gap: "8px", marginBottom: "8px" }}>
              <div>
                <div style={{ display: "flex", alignItems: "baseline", gap: "6px" }}>
                  <b style={{ fontSize: "13px" }}>{info.zh}</b>
                  <span style={{ fontSize: "11px", color: "var(--muted)", textTransform: "uppercase" }}>{p.provider}</span>
                </div>
                <div style={{ fontSize: "11px", color: "var(--muted)", marginTop: "2px" }}>{info.desc}</div>
              </div>
              <span
                style={{
                  fontSize: "11px",
                  padding: "2px 8px",
                  borderRadius: "999px",
                  whiteSpace: "nowrap",
                  background: p.status === "ok" ? "rgba(16,185,129,0.14)" : p.status === "circuit_open" ? "rgba(239,68,68,0.15)" : "rgba(148,163,184,0.18)",
                }}
              >
                {providerStatusLabel(p.status)}
              </span>
            </div>
            <div style={{ fontSize: "12px", color: "var(--muted)", display: "flex", flexDirection: "column", gap: "4px" }}>
              <div>调用 / 失败 / 缓存：{p.calls} / {p.failures} / {p.cache_hits}</div>
              <div>成功率：{p.calls > 0 ? `${p.success_rate_pct.toFixed(1)}%` : "--"}</div>
              <div>平均 / P95 耗时：{p.calls > 0 ? `${p.avg_ms.toFixed(0)}ms / ${p.p95_ms.toFixed(0)}ms` : "--"}</div>
              {p.cooldown_until && <div style={{ color: "#ef4444" }}>冷却至：{p.cooldown_until}</div>}
            </div>
          </div>
          );
        })}
      </div>
    </div>
  );
}
