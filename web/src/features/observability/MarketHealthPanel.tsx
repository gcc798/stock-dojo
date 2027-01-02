import { useCallback, useEffect, useState } from "react";
import { Activity, RefreshCw } from "lucide-react";
import { fetchJSON } from "../../api/client";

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

/** 统一数据底座健康度面板：展示各数据源的中文名、熔断冷却、成功率与耗时指标。 */
export function MarketHealthPanel() {
  const [providers, setProviders] = useState<ProviderHealth[]>([]);
  const [loading, setLoading] = useState(false);
  const [errorMsg, setErrorMsg] = useState("");

  const loadHealth = useCallback(async (signal?: AbortSignal) => {
    setLoading(true);
    setErrorMsg("");
    try {
      const body = await fetchJSON<{ providers?: ProviderHealth[] }>("/api/market/health", { signal }, "读取数据源健康状态失败");
      if (signal?.aborted) return;
      setProviders(Array.isArray(body.providers) ? body.providers : []);
    } catch (err) {
      if (signal?.aborted) return;
      setErrorMsg(err instanceof Error ? err.message : "读取数据源健康状态失败");
    } finally {
      if (!signal?.aborted) setLoading(false);
    }
  }, []);

  useEffect(() => {
    const controller = new AbortController();
    void loadHealth(controller.signal);
    return () => controller.abort();
  }, [loadHealth]);

  return (
    <div className="obs-subpanel">
      <div className="obs-subpanel-bar">
        <div className="obs-health-title">
          <Activity size={14} /> 统一数据与时间底座健康度
        </div>
        <button type="button" className="radar-btn secondary" disabled={loading} onClick={() => void loadHealth()}>
          <RefreshCw size={13} className={loading ? "spin" : ""} />
          刷新健康状态
        </button>
      </div>

      {errorMsg && (
        <div className="radar-notice error" role="alert">
          <span>{errorMsg}</span>
        </div>
      )}

      <div className="obs-health-grid">
        {providers.map((p) => {
          const info = providerDisplay(p.provider);
          const tone =
            p.status === "ok"
              ? "status-ok"
              : p.status === "circuit_open"
                ? "status-danger"
                : "status-muted";
          return (
            <div key={p.provider} className="obs-health-card">
              <div className="obs-health-card-head">
                <div>
                  <div className="obs-health-name-row">
                    <b>{info.zh}</b>
                    <span className="obs-health-code">{p.provider}</span>
                  </div>
                  <div className="obs-muted-xs">{info.desc}</div>
                </div>
                <span className={`obs-health-badge ${tone}`}>{providerStatusLabel(p.status)}</span>
              </div>
              <div className="obs-health-metrics">
                <div>调用 / 失败 / 缓存：{p.calls} / {p.failures} / {p.cache_hits}</div>
                <div>成功率：{p.calls > 0 ? `${p.success_rate_pct.toFixed(1)}%` : "--"}</div>
                <div>平均 / P95 耗时：{p.calls > 0 ? `${p.avg_ms.toFixed(0)}ms / ${p.p95_ms.toFixed(0)}ms` : "--"}</div>
                {p.cooldown_until && <div className="obs-health-cooldown">冷却至：{p.cooldown_until}</div>}
              </div>
            </div>
          );
        })}
      </div>
    </div>
  );
}
