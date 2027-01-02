import { useEffect, useMemo, useRef, useState } from "react";
import { Info, Layers, RefreshCw, Search, Sparkles, X } from "lucide-react";
import type { RadarDiscussPayload } from "../radar/RadarPanel";
import { record } from "../chat/ResponseView";

const poolLabels = { zt: "涨停", zb: "炸板", db: "断板" } as const;
const aiLabels = { keep: "保留", watch: "待确认", eliminate: "建议淘汰" } as const;
const statusLabels = { active: "观察中", eliminated: "已淘汰归档" } as const;
const boardLabels = {
  sh_main: "沪市主板",
  sz_main: "深市主板",
  star: "科创板",
  chinext: "创业板",
  bse: "北交所",
  unknown: "板块未知",
} as const;

/** 三日票池的上市范围。 */
export type PoolBoardScope = "main" | "all";
type ListingBoard = keyof typeof boardLabels;

const reasons = ["破位走弱", "放量滞涨", "题材退潮"];
const pageStep = 60;
type PoolType = keyof typeof poolLabels;
type PoolStatus = keyof typeof statusLabels;
type AIStatus = keyof typeof aiLabels;
type Tab = "rolling" | PoolType;
type RollingSort = "retention" | "pct" | "turnover" | "ai";
type DailySort = "default" | "boards" | "seal" | "first_seal" | "pct" | "turnover" | "amount" | "broken";

type Hit = { date: string; type: PoolType };
type Quote = { price: number; pct_chg: number; turnover: number; volume_ratio: number; amount_yi: number };
type Shape = {
  ma5_pct?: number;
  ma10_pct?: number;
  ma20_pct?: number;
  three_day_pct?: number;
  warnings?: string[];
};
type Rolling = {
  code: string;
  name: string;
  status: PoolStatus;
  last_pool_types: string;
  retention_days?: number;
  sector_name: string;
  reason: string;
  user_note: string;
  eliminate_reason: string;
  ai_status: AIStatus | "";
  ai_reason: string;
};
type RollingView = Rolling & {
  listing_board: ListingBoard;
  retention_days: number;
  is_watchlist: boolean;
  quote?: Quote;
  shape: Shape;
  trajectory: Hit[] | null;
};
type Daily = Quote & {
  listing_board: ListingBoard;
  code: string;
  name: string;
  trade_date: string;
  trade_dates: string[];
  pool_types: PoolType[];
  sector_name?: string;
  reason: string;
  is_watchlist: boolean;
  retention_days: number;
  trajectory: Hit[];
  rolling?: Rolling;
  consecutive_boards?: number;
  broken_count?: number;
  prev_boards: number;
  first_seal_time?: string;
  seal_amount_yi?: number;
};
type Overview = {
  board_scope: PoolBoardScope;
  dates: string[];
  counts: Record<PoolType | "active", number>;
  last_synced_at: string | null;
  rolling: RollingView[];
};
type Editor = { row: RollingView; status: PoolStatus; note: string; reason: string; presets: string[] };

const tabs: { id: Tab; label: string; countKey: PoolType | "active" }[] = [
  { id: "rolling", label: "动态留存池", countKey: "active" },
  { id: "zt", label: "涨停池", countKey: "zt" },
  { id: "zb", label: "炸板池", countKey: "zb" },
  { id: "db", label: "断板池", countKey: "db" },
];

const metricCards: { id: Tab; countKey: PoolType | "active"; label: string }[] = [
  { id: "rolling", countKey: "active", label: "当前留存池" },
  { id: "zt", countKey: "zt", label: "近3日涨停" },
  { id: "zb", countKey: "zb", label: "近3日炸板" },
  { id: "db", countKey: "db", label: "近3日断板" },
];

const textValue = (value: unknown): value is string => typeof value === "string";
const numeric = (value: unknown): value is number => typeof value === "number" && Number.isFinite(value);
const poolType = (value: unknown): value is PoolType => value === "zt" || value === "zb" || value === "db";
const poolStatus = (value: unknown): value is PoolStatus => value === "active" || value === "eliminated";
const aiStatus = (value: unknown): value is AIStatus => value === "keep" || value === "watch" || value === "eliminate";
const boardScopeValue = (value: unknown): value is PoolBoardScope => value === "main" || value === "all";
const listingBoard = (value: unknown): value is ListingBoard => typeof value === "string" && Object.hasOwn(boardLabels, value);
const optionalNumber = (value: unknown) => value === undefined || numeric(value);
const hit = (value: unknown): value is Hit => record(value) && textValue(value.date) && poolType(value.type);
const quote = (value: unknown): value is Quote => record(value) &&
  [value.price, value.pct_chg, value.turnover, value.volume_ratio, value.amount_yi].every(numeric);

function rolling(value: unknown): value is Rolling {
  return record(value) && poolStatus(value.status) && (value.ai_status === "" || aiStatus(value.ai_status)) &&
    [value.code, value.name, value.last_pool_types, value.sector_name, value.reason, value.user_note,
      value.eliminate_reason, value.ai_reason].every(textValue) && optionalNumber(value.retention_days);
}

function rollingView(value: unknown): value is RollingView {
  if (!record(value)) return false;
  const properties = value;
  return rolling(value) && listingBoard(properties.listing_board) && numeric(value.retention_days) && typeof properties.is_watchlist === "boolean" &&
    (properties.quote === undefined || quote(properties.quote)) &&
    (properties.trajectory === null || (Array.isArray(properties.trajectory) && properties.trajectory.every(hit))) &&
    record(properties.shape) &&
    [properties.shape.ma5_pct, properties.shape.ma10_pct, properties.shape.ma20_pct, properties.shape.three_day_pct].every(optionalNumber) &&
    (properties.shape.warnings === undefined || (Array.isArray(properties.shape.warnings) && properties.shape.warnings.every(textValue)));
}

function daily(value: unknown): value is Daily {
  if (!record(value)) return false;
  const properties = value;
  return quote(value) && listingBoard(properties.listing_board) && [properties.code, properties.name, properties.trade_date, properties.reason].every(textValue) &&
    typeof properties.is_watchlist === "boolean" && numeric(properties.retention_days) && numeric(properties.prev_boards) &&
    (properties.rolling === undefined || rolling(properties.rolling)) &&
    (properties.sector_name === undefined || textValue(properties.sector_name)) &&
    (properties.first_seal_time === undefined || textValue(properties.first_seal_time)) &&
    [properties.consecutive_boards, properties.broken_count, properties.seal_amount_yi].every(optionalNumber) &&
    Array.isArray(properties.pool_types) && properties.pool_types.every(poolType) &&
    Array.isArray(properties.trade_dates) && properties.trade_dates.every(textValue) &&
    Array.isArray(properties.trajectory) && properties.trajectory.every(hit);
}

function overview(value: unknown): value is Overview {
  return record(value) && boardScopeValue(value.board_scope) && Array.isArray(value.dates) && value.dates.every(textValue) &&
    record(value.counts) && [value.counts.active, value.counts.zt, value.counts.zb, value.counts.db].every(numeric) &&
    (value.last_synced_at === null || textValue(value.last_synced_at)) &&
    Array.isArray(value.rolling) && value.rolling.every(rollingView);
}

async function json(path: string, signal: AbortSignal, body?: object): Promise<unknown> {
  const res = await fetch(path, body === undefined ? { signal } : {
    method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify(body), signal,
  });
  const value: unknown = await res.json().catch(() => null);
  if (!res.ok) {
    const message = record(value) && typeof value.error === "string" ? value.error : "请求失败，请重试";
    throw new Error(message);
  }
  return value;
}

/** 读取侧栏所需的轻量计数，避免加载时触发个股行情查询。 */
export async function loadPoolCount(boardScope: PoolBoardScope, signal: AbortSignal): Promise<number> {
  const value = await json(`/api/pools/overview?summary=1&board=${boardScope}`, signal);
  if (!overview(value) || value.board_scope !== boardScope) throw new Error("票池概览格式无效");
  return value.counts.active;
}

function getTypes(value?: string): PoolType[] {
  return (value ?? "").split(",").filter(poolType);
}

function percentage(value: number): string {
  return `${value > 0 ? "+" : ""}${value.toFixed(2)}%`;
}

function metric(value: number | undefined, unit: string): string {
  return value !== undefined && value > 0 ? `${value.toFixed(2)}${unit}` : "—";
}

function pctTone(value: number): string {
  if (value > 0) return "up";
  if (value < 0) return "down";
  return "";
}

/** 合并板块与入池原因，避免原因已以板块名开头时出现重复前缀。 */
function formatSectorReason(sectorName?: string, reason?: string): string {
  const s = (sectorName ?? "").trim();
  const r = (reason ?? "").trim();
  if (!s) return r;
  if (!r || r === s) return s;
  if (r.startsWith(s)) return r;
  return `${s} · ${r}`;
}

function PoolTags({ types }: { types: PoolType[] }) {
  return types.map((type) => <span className={`pool-tag pool-tag-${type}`} key={type}>{poolLabels[type]}</span>);
}

function ShapeLines({ shape }: { shape: Shape }) {
  const averages = [
    { days: 5, pct: shape.ma5_pct },
    { days: 10, pct: shape.ma10_pct },
    { days: 20, pct: shape.ma20_pct },
  ];
  return (
    <div className="pool-shape">
      <div className="pool-tags">
        {averages.map(({ days, pct }) => pct === undefined ? null : (
          <span className={`pool-tag ${pct < 0 ? "pool-shape-below" : ""}`} key={days} title={`距均线 ${percentage(pct)}`}>
            {pct < 0 ? "低于" : "站上"}{days}日线
          </span>
        ))}
        {shape.three_day_pct !== undefined && <span className="pool-tag">近3日 {percentage(shape.three_day_pct)}</span>}
      </div>
      {shape.warnings?.map((warning) => <small className="pool-warning" key={warning}>{warning}</small>)}
    </div>
  );
}

type Props = {
  masterId: string;
  boardScope: PoolBoardScope;
  onBoardScopeChange: (scope: PoolBoardScope) => void;
  onDiscussStock: (payload: RadarDiscussPayload) => void;
  onActiveCount: (count: number) => void;
};

/** 三日票池独立工作台。同步、人工操作和复核各自保留明确的加载与失败状态。 */
export function ThreeDayPoolPanel({ masterId, boardScope, onBoardScopeChange, onDiscussStock, onActiveCount }: Props) {
  const [snapshot, setData] = useState<Overview>();
  const [includeST, setIncludeST] = useState(false);
  const [snapshotIncludesST, setSnapshotIncludesST] = useState(false);
  const [dailyResult, setDailyResult] = useState<{
    scope: PoolBoardScope; tab: PoolType; date: string; includeST: boolean; rows: Daily[];
  }>();
  const [tab, setTab] = useState<Tab>("rolling");
  const [date, setDate] = useState("all");
  const [status, setStatus] = useState<PoolStatus>("active");
  const [query, setQuery] = useState("");
  const [debouncedQuery, setDebouncedQuery] = useState("");
  const [sector, setSector] = useState("");
  const [sort, setSort] = useState<RollingSort>("retention");
  const [dailySort, setDailySort] = useState<DailySort>("default");
  const [visibleLimit, setVisibleLimit] = useState(pageStep);
  const [editor, setEditor] = useState<Editor>();
  const [message, setMessage] = useState("");
  const [actionError, setActionError] = useState("");
  const [overviewError, setOverviewError] = useState("");
  const [dailyError, setDailyError] = useState("");
  const [busy, setBusy] = useState("");
  const [loadingOverview, setLoadingOverview] = useState(true);
  const [loadingDaily, setLoadingDaily] = useState(false);
  const [overviewVersion, setOverviewVersion] = useState(0);
  const [dailyVersion, setDailyVersion] = useState(0);
  const request = useRef<AbortController | undefined>(undefined);
  const data = snapshot?.board_scope === boardScope && snapshotIncludesST === includeST ? snapshot : undefined;
  const dailyMatches = dailyResult?.scope === boardScope && dailyResult.tab === tab && dailyResult.date === date && dailyResult.includeST === includeST;
  const rawDailyRows = dailyMatches ? dailyResult.rows : [];

  // 搜索输入防抖，避免 200+ 条列表在连续键入时频繁重算。
  useEffect(() => {
    const timer = window.setTimeout(() => setDebouncedQuery(query), 160);
    return () => window.clearTimeout(timer);
  }, [query]);

  // 成功提示 3.5 秒后自动收起。
  useEffect(() => {
    if (!message) return;
    const timer = window.setTimeout(() => setMessage(""), 3500);
    return () => window.clearTimeout(timer);
  }, [message]);

  // 打开行内编辑表单时支持按 Esc 快捷关闭。
  useEffect(() => {
    if (!editor) return;
    const onKeyDown = (event: KeyboardEvent) => {
      if (event.key === "Escape") setEditor(undefined);
    };
    window.addEventListener("keydown", onKeyDown);
    return () => window.removeEventListener("keydown", onKeyDown);
  }, [editor]);

  // 切换视图或筛选条件时重置分页上限。
  useEffect(() => {
    setVisibleLimit(pageStep);
  }, [tab, date, status, debouncedQuery, sector, sort, dailySort, boardScope, includeST]);

  useEffect(() => {
    const controller = new AbortController();
    setLoadingOverview(true);
    setOverviewError("");
    json(`/api/pools/overview?board=${boardScope}&include_st=${Number(includeST)}`, controller.signal)
      .then((value) => {
        if (controller.signal.aborted) return;
        if (!overview(value) || value.board_scope !== boardScope) throw new Error("票池概览格式无效");
        setData(value);
        setSnapshotIncludesST(includeST);
      })
      .catch((err: unknown) => {
        if (!controller.signal.aborted) setOverviewError(err instanceof Error ? err.message : "读取概览失败");
      })
      .finally(() => { if (!controller.signal.aborted) setLoadingOverview(false); });
    return () => controller.abort();
  }, [boardScope, includeST, overviewVersion]);

  useEffect(() => {
    if (data && !includeST) onActiveCount(data.counts.active);
  }, [data, includeST, onActiveCount]);

  useEffect(() => {
    if (tab === "rolling") return;
    const controller = new AbortController();
    setLoadingDaily(true);
    setDailyError("");
    json(`/api/pools/daily?type=${tab}&date=${encodeURIComponent(date)}&board=${boardScope}&include_st=${Number(includeST)}`, controller.signal)
      .then((value) => {
        if (controller.signal.aborted) return;
        if (!Array.isArray(value) || !value.every(daily)) throw new Error("票池明细格式无效");
        setDailyResult({ scope: boardScope, tab, date, includeST, rows: value });
      })
      .catch((err: unknown) => {
        if (!controller.signal.aborted) setDailyError(err instanceof Error ? err.message : "读取明细失败");
      })
      .finally(() => { if (!controller.signal.aborted) setLoadingDaily(false); });
    return () => controller.abort();
  }, [boardScope, tab, date, includeST, dailyVersion]);

  useEffect(() => () => request.current?.abort(), []);

  const liveByCode = useMemo(() => new Map(data?.rolling.map((item) => [item.code, item])), [data]);

  const sectors = useMemo(() => {
    if (tab === "rolling") {
      return [...new Set(data?.rolling
        .filter((item) => item.status === status && item.sector_name)
        .map((item) => item.sector_name))].sort();
    }
    return [...new Set(rawDailyRows
      .map((item) => item.sector_name ?? "")
      .filter(Boolean))].sort();
  }, [data, rawDailyRows, status, tab]);

  const rows = useMemo(() => {
    const aiOrder = { keep: 0, watch: 1, eliminate: 2, "": 3 };
    const search = debouncedQuery.trim().toLowerCase();
    return (data?.rolling ?? []).filter((item) => item.status === status && (!sector || item.sector_name === sector) &&
      (!search || [item.name, item.code, item.reason, item.sector_name, item.user_note].some((value) => value.toLowerCase().includes(search))))
      .sort((a, b) => {
        switch (sort) {
          case "pct": return (b.quote?.pct_chg ?? -Infinity) - (a.quote?.pct_chg ?? -Infinity);
          case "turnover": return (b.quote?.turnover ?? -Infinity) - (a.quote?.turnover ?? -Infinity);
          case "ai": return aiOrder[a.ai_status] - aiOrder[b.ai_status];
          default: return b.retention_days - a.retention_days;
        }
      });
  }, [data, debouncedQuery, sector, sort, status]);

  const dailyRows = useMemo(() => {
    const search = debouncedQuery.trim().toLowerCase();
    const filtered = rawDailyRows.filter((item) =>
      (!sector || (item.sector_name ?? "") === sector) &&
      (!search || [item.name, item.code, item.reason, item.sector_name ?? ""].some((value) => value.toLowerCase().includes(search))),
    );
    if (dailySort === "default") return filtered;
    return [...filtered].sort((a, b) => {
      switch (dailySort) {
        case "boards":
          return tab === "db"
            ? b.prev_boards - a.prev_boards
            : (b.consecutive_boards ?? 0) - (a.consecutive_boards ?? 0);
        case "seal":
          return (b.seal_amount_yi ?? -Infinity) - (a.seal_amount_yi ?? -Infinity);
        case "first_seal":
          return (a.first_seal_time || "99:99").localeCompare(b.first_seal_time || "99:99");
        case "broken":
          return (b.broken_count ?? -1) - (a.broken_count ?? -1);
        case "amount":
          return b.amount_yi - a.amount_yi;
        case "turnover":
          return b.turnover - a.turnover;
        case "pct":
          return b.pct_chg - a.pct_chg;
        default:
          return 0;
      }
    });
  }, [rawDailyRows, debouncedQuery, sector, dailySort, tab]);

  function switchTab(nextTab: Tab) {
    setTab(nextTab);
    setDate("all");
    setSector("");
    setDailySort("default");
    setEditor(undefined);
  }

  async function mutate(label: string, work: (signal: AbortSignal) => Promise<void>) {
    if (includeST) return;
    if (request.current) return;
    const controller = new AbortController();
    request.current = controller;
    setBusy(label);
    setMessage("");
    setActionError("");
    try {
      await work(controller.signal);
    } catch (err: unknown) {
      if (!controller.signal.aborted) setActionError(err instanceof Error ? err.message : "操作失败，请重试");
    } finally {
      request.current = undefined;
      if (!controller.signal.aborted) setBusy("");
    }
  }

  function sync() {
    void mutate("sync", async (signal) => {
      const value = await json(`/api/pools/sync?board=${boardScope}`, signal, {});
      if (signal.aborted) return;
      if (!overview(value) || value.board_scope !== boardScope) throw new Error("同步回执格式无效");
      setData(value);
      setOverviewError("");
      setDate("all");
      setDailyVersion((n) => n + 1);
      setMessage("三池同步完成");
    });
  }

  const reviewingFiltered = tab === "rolling" && status === "active" && Boolean(debouncedQuery.trim() || sector);

  function review() {
    const visibleActive = data?.rolling.filter((row) => row.status === "active") ?? [];
    const reviewRows = reviewingFiltered ? rows : visibleActive;
    if (reviewRows.length === 0) return;
    const codes = reviewingFiltered || boardScope === "main" ? reviewRows.map((row) => row.code) : undefined;
    void mutate("ai", async (signal) => {
      const value = await json("/api/pools/ai-screen", signal, { master_id: masterId, codes });
      if (signal.aborted) return;
      if (!record(value) || !Array.isArray(value.items)) throw new Error("复核回执格式无效");
      const byCode = new Map<string, { status: AIStatus; reason: string }>();
      for (const item of value.items) {
        if (!record(item) || !textValue(item.code) || !aiStatus(item.status) || !textValue(item.reason)) {
          throw new Error("复核回执格式无效");
        }
        byCode.set(item.code, { status: item.status, reason: item.reason });
      }
      setData((old) => old && { ...old, rolling: old.rolling.map((row) => {
        const advice = byCode.get(row.code);
        return advice ? { ...row, ai_status: advice.status, ai_reason: advice.reason } : row;
      }) });
      setMessage(`已复核 ${byCode.size} 只观察中标的`);
    });
  }

  function saveStatus(code: string, next: PoolStatus, note?: string, reason = "", tradeDate?: string) {
    void mutate(code, async (signal) => {
      await json(`/api/pools/rolling/${encodeURIComponent(code)}/status`, signal, {
        status: next, user_note: note, eliminate_reason: reason, trade_date: tradeDate,
      });
      if (signal.aborted) return;
      if (!liveByCode.has(code)) setOverviewVersion((n) => n + 1);
      setData((old) => {
        if (!old) return old;
        const before = old.rolling.find((row) => row.code === code);
        if (!before) return old;
        const difference = Number(next === "active") - Number(before.status === "active");
        return {
          ...old,
          counts: { ...old.counts, active: old.counts.active + difference },
          rolling: old.rolling.map((row) => row.code === code ? {
            ...row, status: next, eliminate_reason: next === "eliminated" ? reason : "", user_note: note ?? row.user_note,
          } : row),
        };
      });
      // 就地更新当前日池行状态，避免整表清空闪烁并保留滚动位置。
      setDailyResult((old) => old && {
        ...old,
        rows: old.rows.map((item) => item.code !== code ? item : {
          ...item,
          retention_days: item.retention_days || 1,
          rolling: item.rolling
            ? { ...item.rolling, status: next, eliminate_reason: next === "eliminated" ? reason : "", user_note: note ?? item.rolling.user_note }
            : {
              code: item.code, name: item.name, status: next, last_pool_types: item.pool_types.join(","),
              sector_name: item.sector_name ?? "", reason: item.reason, user_note: note ?? "",
              eliminate_reason: next === "eliminated" ? reason : "", ai_status: "", ai_reason: "",
            },
        }),
      });
      setEditor(undefined);
      setMessage(next === "active" ? "已保存到观察池" : "已归档");
    });
  }

  function addWatch(code: string, name: string) {
    void mutate(code, async (signal) => {
      await json("/api/watchlist", signal, { code, name, status: "watching", create_only: true });
      if (signal.aborted) return;
      setData((old) => old && { ...old, rolling: old.rolling.map((item) => item.code === code ? { ...item, is_watchlist: true } : item) });
      setDailyResult((old) => old && {
        ...old, rows: old.rows.map((item) => item.code === code ? { ...item, is_watchlist: true } : item),
      });
      setMessage(`已加自选 · ${name}`);
    });
  }

  function discuss(item: RollingView | Daily) {
    const live = liveByCode.get(item.code);
    const trajectory = item.trajectory?.map(({ date: day, type }) => `${day} ${poolLabels[type]}`).join("、");
    const current = live?.quote;
    const dailyQuote = "trade_date" in item ? item : undefined;
    const noted = live ?? dailyQuote?.rolling;
    const capturedAt = data?.last_synced_at ? formatSyncTime(data.last_synced_at) : "";
    const handoverNote = [
      `三日票池复盘 · ${item.name}（${item.code}）`,
      `三池轨迹：${trajectory || "近三日无命中"}`,
      `留存：${item.retention_days} 个已确认交易日 · ${noted ? statusLabels[noted.status] : "尚未纳入"}`,
      current ? `最新行情：${metric(current.price, "元")}，涨跌 ${percentage(current.pct_chg)}，换手 ${metric(current.turnover, "%")}，量比 ${metric(current.volume_ratio, "")}` : "",
      dailyQuote?.price ? `${dailyQuote.trade_date} 入池行情：${metric(dailyQuote.price, "元")}，涨跌 ${percentage(dailyQuote.pct_chg)}，换手 ${metric(dailyQuote.turnover, "%")}` : "",
      item.sector_name || item.reason ? `题材与入池原因：${formatSectorReason(item.sector_name, item.reason)}` : "",
      noted?.user_note ? `人工备注：${noted.user_note}` : "",
      noted?.eliminate_reason ? `淘汰原因：${noted.eliminate_reason}` : "",
    ].filter(Boolean).join("\n");
    onDiscussStock({
      code: item.code, name: item.name, handoverNote, capturedAt, sceneLabel: "三日票池",
      defaultQuestion: `从三日票池复盘 ${item.name}（${item.code}），帮我分析它的形态、量价承接和题材延续，给出后续观察条件和淘汰信号。`,
    });
  }

  const totalCount = tab === "rolling" ? rows.length : dailyRows.length;
  const visibleRolling = rows.slice(0, visibleLimit);
  const visibleDaily = dailyRows.slice(0, visibleLimit);
  const isInitialLoading = tab === "rolling" ? (loadingOverview && !data) : (loadingDaily && !dailyMatches);

  return (
    <section className="radar-panel three-day-pool" aria-label="三日票池">
      <header className="radar-header">
        <div className="radar-header-title">
          <h1>三日票池 · 动态滚动复盘</h1>
          <p className="radar-subtitle">
            {snapshot?.dates.length ? [...snapshot.dates].reverse().map((day) => day.slice(5)).join(" / ") : "等待首次同步"}
            {snapshot?.last_synced_at && <span className="pool-sync-time"> · 最近同步 {formatSyncTime(snapshot.last_synced_at)}</span>}
          </p>
        </div>
        <div className="radar-actions">
          <button className="radar-btn secondary" type="button" onClick={review} disabled={includeST || !!busy || !data?.counts.active || (reviewingFiltered && rows.length === 0)}>
            <Sparkles size={14} /> {busy === "ai" ? "正在复核…" : reviewingFiltered ? `AI 复核筛选结果（${rows.length}）` : "AI 形态复核"}
          </button>
          <button className="radar-btn primary" type="button" onClick={sync} disabled={includeST || !!busy || loadingOverview}>
            <RefreshCw size={14} className={busy === "sync" ? "pool-spin" : ""} />
            {busy === "sync" ? "正在同步…" : "同步今日三池"}
          </button>
        </div>
      </header>

      <div className="radar-index-grid pool-metrics">
        {metricCards.map(({ id, countKey, label }) => (
          <button
            type="button"
            className={`radar-index-card pool-metric-card ${tab === id ? "selected" : ""}`}
            key={id}
            aria-pressed={tab === id}
            onClick={() => switchTab(id)}
          >
            <span className="radar-index-head">{label}</span>
            <strong className="pool-metric-count">{data?.counts[countKey] ?? "—"}</strong>
          </button>
        ))}
      </div>

      <div className="pool-workspace">
        <div className="pool-tabs" role="tablist" aria-label="票池视图">
          {tabs.map(({ id, label, countKey }) => (
            <button
              type="button"
              role="tab"
              key={id}
              aria-selected={tab === id}
              className={`pool-tab-btn ${tab === id ? "is-active" : ""}`}
              onClick={() => switchTab(id)}
            >
              <span>{label}</span>
              {data && <small className="pool-tab-count">{data.counts[countKey]}</small>}
            </button>
          ))}
        </div>

        <div className="pool-toolbar">
          <button
            className="pool-board-switch"
            type="button"
            role="switch"
            aria-checked={boardScope === "main"}
            aria-label="仅看沪深主板"
            disabled={!!busy}
            onClick={() => {
              setEditor(undefined);
              setSector("");
              setActionError("");
              setMessage("");
              onBoardScopeChange(boardScope === "main" ? "all" : "main");
            }}
          >
            <span className="pool-board-switch-track" aria-hidden="true"><span /></span>
            {boardScope === "main" ? "仅沪深主板" : "全部板块"}
          </button>
          <button
            className={`pool-board-switch ${includeST ? "is-on" : ""}`}
            type="button"
            role="switch"
            aria-checked={includeST}
            aria-label="包含 ST 标的"
            disabled={!!busy}
            onClick={() => { setIncludeST(!includeST); setSector(""); setEditor(undefined); }}
          >
            <span className="pool-board-switch-track" aria-hidden="true"><span /></span>
            {includeST ? "含 ST（只读）" : "含 ST"}
          </button>
          {tab === "rolling" ? (
            <div className="radar-track-tabs" aria-label="留存状态">
              {(["active", "eliminated"] as const).map((option) => (
                <button type="button" key={option} aria-pressed={status === option} className={status === option ? "active" : ""}
                  onClick={() => { setStatus(option); setSector(""); setEditor(undefined); }}>
                  {statusLabels[option]}
                </button>
              ))}
            </div>
          ) : (
            <div className="radar-track-tabs" aria-label="交易日">
              {["all", ...(snapshot?.dates ?? [])].map((day) => (
                <button type="button" key={day} aria-pressed={date === day} className={date === day ? "active" : ""}
                  onClick={() => setDate(day)}>{day === "all" ? "近3日合并" : day.slice(5)}</button>
              ))}
            </div>
          )}
          <label className="pool-search">
            <Search size={14} />
            <input
              aria-label="搜索票池"
              placeholder={tab === "rolling" ? "搜索名称、代码、题材或备注" : "搜索名称、代码或题材"}
              value={query}
              onChange={(event) => setQuery(event.target.value)}
            />
            {query && (
              <button type="button" className="pool-search-clear" aria-label="清空搜索" onClick={() => setQuery("")}>
                <X size={12} />
              </button>
            )}
          </label>
          <select aria-label="按题材筛选" value={sector} onChange={(event) => setSector(event.target.value)}>
            <option value="">全部题材</option>
            {sectors.map((name) => <option value={name} key={name}>{name}</option>)}
          </select>
          {tab === "rolling" ? (
            <select aria-label="排序" value={sort} onChange={(event) => {
              const next = event.target.value;
              if (next === "retention" || next === "pct" || next === "turnover" || next === "ai") setSort(next);
            }}>
              <option value="retention">留存天数</option>
              <option value="pct">今日涨幅</option>
              <option value="turnover">换手率</option>
              <option value="ai">AI 建议</option>
            </select>
          ) : (
            <select aria-label="排序" value={dailySort} onChange={(event) => setDailySort(event.target.value as DailySort)}>
              <option value="default">默认排序</option>
              {tab === "zt" && <>
                <option value="boards">连板高度</option>
                <option value="seal">封单额</option>
                <option value="first_seal">首次封板时间</option>
                <option value="turnover">换手率</option>
              </>}
              {tab === "zb" && <>
                <option value="amount">成交额</option>
                <option value="pct">涨跌幅</option>
                <option value="broken">开板次数</option>
                <option value="turnover">换手率</option>
              </>}
              {tab === "db" && <>
                <option value="pct">今日涨幅</option>
                <option value="boards">前日板位</option>
                <option value="turnover">换手率</option>
              </>}
            </select>
          )}
          <small className="pool-result-count">{totalCount} 只</small>
        </div>

        {includeST && (
          <div className="pool-readonly-banner" role="status">
            <Info size={14} />
            <span>当前为「含 ST」只读复盘视图，留存调整、加自选、同步与 AI 复核已锁定；关闭开关后可恢复操作。</span>
          </div>
        )}

        {actionError && (
          <div className="radar-notice error pool-notice-dismiss" role="alert">
            <span>{actionError}</span>
            <button type="button" aria-label="关闭提示" onClick={() => setActionError("")}><X size={13} /></button>
          </div>
        )}
        {message && (
          <div className="radar-notice info pool-notice-dismiss" role="status">
            <span>{message}</span>
            <button type="button" aria-label="关闭提示" onClick={() => setMessage("")}><X size={13} /></button>
          </div>
        )}
        {overviewError && <div className="radar-notice error" role="alert">
          {overviewError} <button className="radar-btn secondary" type="button" onClick={() => setOverviewVersion((n) => n + 1)}>重试</button>
        </div>}
        {tab !== "rolling" && dailyError && <div className="radar-notice error" role="alert">
          {dailyError} <button className="radar-btn secondary" type="button" onClick={() => setDailyVersion((n) => n + 1)}>重试</button>
        </div>}
        {isInitialLoading && <p className="pool-empty" role="status">正在载入票池…</p>}
        {!totalCount && !isInitialLoading && !overviewError && !dailyError && (
          <div className="pool-empty"><Layers size={21} />
            {data?.dates.length ? "当前筛选下暂无标的" : "同步今日三池后查看复盘名单"}
          </div>
        )}

        {tab === "rolling" ? visibleRolling.map((row) => (
          <article className="pool-row" key={row.code}>
            <div className="pool-identity">
              <div className="radar-stock-id">
                <strong>{row.name || row.code}</strong>
                <span className="radar-code">{row.code}</span>
                <span className="pool-tag pool-listing-board">{boardLabels[row.listing_board]}</span>
              </div>
              <div className="pool-tags"><PoolTags types={getTypes(row.last_pool_types)} /><small>留存{row.retention_days}天</small></div>
              {(row.sector_name || row.reason) && <p className="pool-reason">{formatSectorReason(row.sector_name, row.reason)}</p>}
            </div>
            <div className="pool-quote">
              {row.quote ? <>
                <strong className={pctTone(row.quote.pct_chg)}>{percentage(row.quote.pct_chg)}</strong>
                <span>{metric(row.quote.price, " 元")}</span>
                <small>换手 {metric(row.quote.turnover, "%")} · 量比 {metric(row.quote.volume_ratio, "")}</small>
              </> : <small>最新行情暂缺</small>}
            </div>
            <div className="pool-analysis">
              <ShapeLines shape={row.shape} />
              {row.ai_status && <p className="pool-ai"><span className={`pool-tag pool-ai-${row.ai_status}`}>AI {aiLabels[row.ai_status]}</span> {row.ai_reason}</p>}
              {row.user_note && <p className="pool-reason">备注 · {row.user_note}</p>}
              {row.eliminate_reason && <p className="pool-warning">淘汰 · {row.eliminate_reason}</p>}
            </div>
            <div className="pool-row-actions">
              <button className="radar-btn ghost" type="button" disabled={includeST || !!busy}
                title={row.status === "active" ? "保留并编辑备注" : "恢复到观察池"}
                onClick={() => setEditor({ row, status: "active", note: row.user_note, reason: "", presets: [] })}>
                {row.status === "active" ? "备注" : "恢复"}
              </button>
              {row.status === "active" && <button className="radar-btn ghost" type="button" disabled={includeST || !!busy}
                onClick={() => setEditor({ row, status: "eliminated", note: row.user_note, reason: "", presets: [] })}>淘汰</button>}
              <button className="radar-btn ghost" type="button" disabled={includeST || !!busy || row.is_watchlist}
                onClick={() => addWatch(row.code, row.name)}>{row.is_watchlist ? "已在自选" : "加自选"}</button>
              <button className="radar-btn secondary" type="button" onClick={() => discuss(row)}>问大师</button>
            </div>
            {editor?.row.code === row.code && (
              <form className="pool-editor" onSubmit={(event) => {
                event.preventDefault();
                saveStatus(row.code, editor.status, editor.note, [...editor.presets, editor.reason.trim()].filter(Boolean).join("、"));
              }}>
                {editor.status === "eliminated" && <>
                  <div className="pool-editor-presets">
                    <span className="pool-editor-label">淘汰原因</span>
                    <div className="pool-preset-chips">
                      {reasons.map((reason) => {
                        const selected = editor.presets.includes(reason);
                        return (
                          <button
                            type="button"
                            key={reason}
                            className={`pool-preset-chip ${selected ? "selected" : ""}`}
                            aria-pressed={selected}
                            onClick={() => setEditor((old) => old && {
                              ...old,
                              presets: selected ? old.presets.filter((item) => item !== reason) : [...old.presets, reason],
                            })}
                          >
                            {reason}
                          </button>
                        );
                      })}
                    </div>
                  </div>
                  <label>补充原因<input value={editor.reason} maxLength={240} placeholder="可选，补充具体走弱信号"
                    onChange={(event) => setEditor({ ...editor, reason: event.target.value })} /></label>
                </>}
                <label>人工备注<input value={editor.note} maxLength={500} placeholder="记录观察条件或核心逻辑"
                  onChange={(event) => setEditor({ ...editor, note: event.target.value })} /></label>
                <div className="pool-row-actions">
                  <button className="radar-btn ghost" type="button" disabled={includeST || !!busy} onClick={() => setEditor(undefined)}>取消</button>
                  <button className="radar-btn primary" type="submit" disabled={includeST || !!busy}>{editor.status === "active" ? "保存留存" : "确认淘汰"}</button>
                </div>
              </form>
            )}
          </article>
        )) : visibleDaily.map((row) => (
          <article className="pool-row" key={row.code}>
            <div className="pool-identity">
              <div className="radar-stock-id">
                <strong>{row.name || row.code}</strong>
                <span className="radar-code">{row.code}</span>
                <span className="pool-tag pool-listing-board">{boardLabels[row.listing_board]}</span>
              </div>
              <div className="pool-tags"><PoolTags types={row.pool_types} />
                <small>{row.trade_dates.map((day) => day.slice(5)).join(" / ")}</small>
              </div>
              {(row.sector_name || row.reason) && <p className="pool-reason">{formatSectorReason(row.sector_name, row.reason)}</p>}
            </div>
            <div className="pool-quote">
              {row.price > 0 ? <><strong className={pctTone(row.pct_chg)}>{percentage(row.pct_chg)}</strong>
                <span>{metric(row.price, " 元")}</span></> : <small>行情暂缺</small>}
              <small>换手 {metric(row.turnover, "%")}{tab === "db" && ` · 量比 ${metric(row.volume_ratio, "")}`}</small>
            </div>
            <div className="pool-analysis">
              {tab === "zt" && <>
                <div className="pool-tags"><span className="pool-tag pool-tag-zt">{row.consecutive_boards ? `${row.consecutive_boards}板` : "涨停"}</span>
                  {row.first_seal_time && <small>首次封板 {row.first_seal_time}</small>}</div>
                <p className="pool-reason">封单额 {metric(row.seal_amount_yi, " 亿")}</p>
              </>}
              {tab === "zb" && <p className="pool-reason">开板 {row.broken_count ?? "—"} 次 · 成交额 {metric(row.amount_yi, " 亿")}</p>}
              {tab === "db" && <div className="pool-tags">
                <span className="pool-tag">前一交易日 {row.prev_boards > 0 ? `${row.prev_boards}板` : "板位暂缺"}</span>
                {row.price > 0 && row.pct_chg > 0 && <span className="pool-tag pool-tag-zt">红盘承接</span>}
                {row.price > 0 && row.pct_chg <= -5 && <span className="pool-tag pool-tag-db">跌幅达 5%</span>}
              </div>}
              {row.rolling && <small className="pool-reason">{statusLabels[row.rolling.status]} · 留存{row.retention_days}天</small>}
            </div>
            <div className="pool-row-actions">
              <button className="radar-btn ghost" type="button" disabled={includeST || !!busy || row.rolling?.status === "active"}
                onClick={() => saveStatus(row.code, "active", undefined, "", row.trade_date)}>
                {busy === row.code ? "保存中…" : row.rolling?.status === "active" ? "已留存" : row.rolling ? "恢复留存" : "加入留存"}
              </button>
              <button className="radar-btn ghost" type="button" disabled={includeST || !!busy || row.is_watchlist}
                onClick={() => addWatch(row.code, row.name)}>{row.is_watchlist ? "已在自选" : "加自选"}</button>
              <button className="radar-btn secondary" type="button" onClick={() => discuss(row)}>问大师</button>
            </div>
          </article>
        ))}

        {totalCount > visibleLimit && (
          <div className="pool-load-more">
            <button type="button" className="radar-btn secondary" onClick={() => setVisibleLimit((n) => n + pageStep)}>
              展开更多（剩余 {totalCount - visibleLimit} 只）
            </button>
          </div>
        )}
      </div>
    </section>
  );
}

function formatSyncTime(value: string): string {
  return new Date(value).toLocaleString("zh-CN", {
    timeZone: "Asia/Shanghai", month: "2-digit", day: "2-digit", hour: "2-digit", minute: "2-digit", hour12: false,
  });
}
