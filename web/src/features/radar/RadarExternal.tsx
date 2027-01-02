import { useState } from "react";

export type ExternalMarket = {
  flash?: unknown[];
  quotes?: unknown[];
  calendar?: unknown[];
  captured?: Record<string, unknown>;
  unavailable?: string[];
};

function record(value: unknown): Record<string, unknown> {
  return value !== null && typeof value === "object" ? value as Record<string, unknown> : {};
}

function label(value: unknown): string {
  return typeof value === "string" || typeof value === "number" ? String(value) : "";
}

function timeLabel(value: unknown): string {
  if (typeof value === "number" && value < 1e12) value *= 1000;
  if (typeof value !== "number" && typeof value !== "string") return "";
  const date = new Date(value);
  return Number.isNaN(date.valueOf()) ? label(value) : date.toLocaleString("zh-CN", {
    timeZone: "Asia/Shanghai", month: "2-digit", day: "2-digit", hour: "2-digit", minute: "2-digit",
  });
}

function originalLink(value: unknown): string | undefined {
  if (typeof value !== "string") return undefined;
  try {
    const url = new URL(value);
    return url.protocol === "https:" ? url.href : undefined;
  } catch {
    return undefined;
  }
}

/** 展示已发布的金十快照，各类数据保留自己的采集时点。 */
export function RadarExternal({ data }: { data: ExternalMarket }) {
  const flash = Array.isArray(data.flash) ? data.flash.slice(0, 4).map(record) : [];
  const quotes = Array.isArray(data.quotes) ? data.quotes.slice(0, 6).map(record) : [];
  const events = Array.isArray(data.calendar) ? data.calendar.slice(0, 3).map(record) : [];
  const unavailable = data.unavailable?.map((kind) => ({flash: "快讯", quotes: "报价", calendar: "日历"} as Record<string, string>)[kind]).filter(Boolean) ?? [];
  if (!flash.length && !quotes.length && !events.length && !unavailable.length) return null;
  return (
    <details className="radar-notice info">
      <summary>金十 · 财经事件与跨市场行情</summary>
      {unavailable.length > 0 && <p>{unavailable.join("、")}暂不可读</p>}
      {quotes.length > 0 && (
        <>
          <h3>跨市场报价 <small>{timeLabel(data.captured?.quotes)}</small></h3>
          <ul>
            {quotes.map((row) => (
              <li key={label(row.code)}>
                {label(row.name) || label(row.code)} {label(row.close)} · {label(row.ups_percent)}% · {timeLabel(row.time)}
                {timeLabel(row.captured_at) && ` · 采集 ${timeLabel(row.captured_at)}`}
              </li>
            ))}
          </ul>
        </>
      )}
      {events.length > 0 && (
        <>
          <h3>财经日历 <small>{timeLabel(data.captured?.calendar)}</small></h3>
          <ul>
            {events.map((row, index) => (
              <li key={index}>{timeLabel(row.pub_time)} {label(row.title)}{label(row.actual) ? ` · 实际 ${label(row.actual)}` : ""}</li>
            ))}
          </ul>
        </>
      )}
      {flash.length > 0 && (
        <>
          <h3>最新快讯 <small>{timeLabel(data.captured?.flash)}</small></h3>
          <ul>
            {flash.map((row) => {
              const link = originalLink(row.url);
              const title = label(row.title) || label(row.content);
              return (
                <li key={label(row.id)}>
                  {timeLabel(row.time)} {link ? <a href={link} target="_blank" rel="noreferrer">{title}</a> : title}
                </li>
              );
            })}
          </ul>
        </>
      )}
    </details>
  );
}

/** 显式查询单股价格，避免打开详情时隐式访问行情源。 */
export function RadarQuoteRefresh({ code }: { code: string }) {
  const [busy, setBusy] = useState(false);
  const [result, setResult] = useState("");
  async function refresh() {
    if (busy) return;
    setBusy(true);
    setResult("");
    try {
      const response = await fetch(`/api/radar/quotes/${encodeURIComponent(code)}`, { method: "POST", signal: AbortSignal.timeout(12000) });
      if (!response.ok) throw new Error("quote");
      const q = record(await response.json());
      const source = ({ fuyao: "扶摇", eastmoney: "东财", tencent: "腾讯" } as Record<string, string>)[label(q.source)];
      const timing = ({ previous_session: "较早时段", delayed: "时点滞后", unverified: "源时点未确认" } as Record<string, string>)[label(q.time_status)];
      setResult([label(q.price), source || "行情源", timeLabel(q.source_at), timing].filter(Boolean).join(" · "));
    } catch {
      setResult("暂未取得可用的单股报价");
    } finally {
      setBusy(false);
    }
  }
  return (
    <>
      <button type="button" className="radar-btn secondary" disabled={busy} onClick={() => void refresh()}>
        {busy ? "查询中…" : "查最新报价"}
      </button>
      {result && <small role="status">{result}</small>}
    </>
  );
}
