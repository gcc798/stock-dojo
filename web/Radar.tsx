import { Component, type ErrorInfo, type ReactNode, useEffect, useId, useMemo, useRef, useState } from "react";
import {
  Activity,
  AlertTriangle,
  ArrowUpRight,
  Check,
  ChevronDown,
  CircleHelp,
  Clock,
  Flame,
  Gauge,
  MessageSquare,
  Pencil,
  Plus,
  ReceiptText,
  RefreshCw,
  ShieldAlert,
  Sparkles,
  Square,
  Star,
  Target,
  Trash2,
  Wallet,
} from "lucide-react";
import {
  DEFAULT_ACCOUNT_CONFIG,
  MiniIntradayChart,
  TradeLedgerModal,
  computePositionClient,
  type AccountFeeConfig,
  type PositionSummary,
  type PositionTrade,
  type SparkPoint,
} from "./RadarWidgets";
import { RadarExternal, RadarQuoteRefresh, type ExternalMarket } from "./RadarExternal";

/** 原子客观因子得分拆解项。 */
type FactorScore = {
  key: string;
  label: string;
  score: number;
  weight: number;
  detail: string;
};

/** 盘中/盘后分时节奏摘要。 */
type IntradaySummary = {
  source?: string;
  interval_minutes?: number;
  trade_date?: string;
  points_count: number;
  limit_up_pct: number;
  hit_limit_up: boolean;
  broken_limit_up: boolean;
  pullback_from_high_pct: number;
  rebound_from_low_pct: number;
  vwap?: number;
  above_vwap_pct: number;
  summary: string;
};

/** 宽基指数实时表现。 */
type IndexQuote = {
  code: string;
  name: string;
  price: number;
  pct_chg: number;
  amount_yi: number;
};

/** 全市场涨停与情绪池指标。 */
type MarketBreadth = {
  trade_date: string;
  limit_up_count: number;
  broken_board_count: number;
  limit_down_count: number;
  broken_rate_pct: number;
  max_consecutive: number;
  high_leaders?: string[];
  total_amount_yi: number;
};

/** 连板天梯中的单只涨停标的。 */
type LadderStock = {
  code: string;
  name: string;
  board_num: number;
};

/** 连板天梯单个板位梯队。 */
type LadderTier = {
  board_num: number;
  label: string;
  count: number;
  stocks: LadderStock[];
};

/** 近 N 日最高板高度序列点。 */
type LadderHeightPoint = {
  date: string;
  max_board: number;
  high_count: number;
};

/** 当日连板天梯与近期高度脉络。 */
type LimitUpLadder = {
  trade_date: string;
  max_board: number;
  tiers: LadderTier[];
  recent_height?: LadderHeightPoint[];
};

/** 同花顺当日个股异动原因。 */
type StockAnomaly = {
  code: string;
  tag_name?: string;
  content: string;
  keywords?: string[];
};

/** 交易所严重异动与重点监控预警。 */
type AbnormalMonitorItem = {
  code: string;
  name?: string;
  monitor_type: number;
  label: string;
  start_date?: string;
  end_date?: string;
};

/** 领涨主线板块条目。 */
type HotSector = {
  code: string;
  name: string;
  kind: string;
  pct_chg: number;
  main_flow_yi: number;
  limit_up_count: number;
  leader_code?: string;
  leader_name?: string;
  leader_pct_chg: number;
};

/** 时段视角指引（支持自动识别与手动切换）。 */
type SessionMode = "auto" | "auction" | "morning" | "intraday" | "closed";

type SessionGuide = {
  mode: SessionMode | string;
  effective_phase: string;
  phase_label: string;
  headline: string;
  tips: string[];
};

/** 账户总资金、交易费率与仓位总览。 */
type AccountProfile = AccountFeeConfig & {
  updated_ns?: number;
};

type ConcentrationRisk = {
  status: "ok" | "warn" | "alert" | "unavailable" | string;
  top_name?: string;
  top_weight_pct: number;
  threshold_pct?: number;
  reason?: string;
};

type PortfolioRiskFlags = {
  single_stock: ConcentrationRisk;
  single_sector: ConcentrationRisk;
  missing_price_count?: number;
  unclassified_count?: number;
};

type AccountOverview = {
  total_capital: number;
  total_market_value: number;
  available_cash: number;
  total_position_pct: number;
  suggested_max_pct: number;
  overweight: boolean;
  total_today_pnl: number;
  total_diluted_pnl: number;
  total_unrealized_pnl: number;
  total_realized_pnl: number;
  total_fees: number;
  holding_count: number;
  risk_flags?: PortfolioRiskFlags;
};

/** 大师对当前市场周期与主线的综合定调。 */
type MasterMarketView = {
  cycle_stage: string;
  stance: string;
  suggested_max_pct?: number;
  action_boundary?: string;
  summary: string;
  mainline_note: string;
  no_buy_mode?: boolean;
  no_buy_reason?: string;
  avoid_warnings?: string[];
  evaluated_at?: string;
  fallback: boolean;
};

/** 大师对单只标的的结构化实战研判结论。 */
type MasterVerdict = {
  verdict: string;
  verdict_label: string;
  strategy_tag: string;
  thesis: string;
  confirm_signal: string;
  trim_signal?: string;
  invalid_signal: string;
  risk_note: string;
  raw_verdict?: string;
  guardrail_reason?: string;
};

/** 单条结构化选股解释（区分客观观测 observed 与模型推演 inferred）。 */
type ExplanationItem = {
  code: string;
  text: string;
  source: string;
  quality: "observed" | "inferred" | "unknown" | string;
  value?: number;
};

type CardExplanations = {
  why_selected?: ExplanationItem[];
  why_now?: ExplanationItem[];
};

/** 看板使用的三日票池徽章。 */
type ThreeDayPoolBadge = {
  status: "active" | "eliminated";
  retention_days: number;
  last_pool_types: string;
  first_seen_date: string;
  last_pool_date: string;
};

function readPoolBadges(value: unknown): Record<string, ThreeDayPoolBadge> {
  if (!isObj(value)) return {};
  const out: Record<string, ThreeDayPoolBadge> = {};
  for (const [code, badge] of Object.entries(value)) {
    if (isObj(badge) && (badge.status === "active" || badge.status === "eliminated") &&
      typeof badge.retention_days === "number" && typeof badge.last_pool_types === "string" &&
      typeof badge.first_seen_date === "string" && typeof badge.last_pool_date === "string") {
      out[code] = {
        status: badge.status, retention_days: badge.retention_days, last_pool_types: badge.last_pool_types,
        first_seen_date: badge.first_seen_date, last_pool_date: badge.last_pool_date,
      };
    }
  }
  return out;
}

function ThreeDayBadge({ badge }: { badge?: ThreeDayPoolBadge }) {
  if (!badge) return null;
  const sources = badge.last_pool_types.split(",").map((source) => {
    if (source === "zt") return "涨停";
    if (source === "zb") return "炸板";
    if (source === "db") return "断板";
    return "";
  }).filter(Boolean).join("、");
  return <span className="radar-mini-tag pool-radar-badge" title={`最近入池 ${badge.last_pool_date} · ${sources}`}>
    {badge.status === "active" ? `三日池·留存${badge.retention_days}天` : "三日池·已归档"}
  </span>;
}

/** 看板候选股或自选股卡片完整数据。 */
export type RadarCandidate = {
  three_day_pool?: ThreeDayPoolBadge;
  code: string;
  market: string;
  name: string;
  track_id: string;
  track_name: string;
  is_watchlist: boolean;
  watch_status?: string;
  cost_price?: number;
  profit_pct?: number;
  entry_note?: string;
  position?: PositionSummary;
  sector_name?: string;
  price: number;
  prev_close?: number;
  pct_chg: number;
  open_pct: number;
  open_price?: number;
  turnover: number;
  amount_yi: number;
  est_daily_amt_yi: number;
  est_vol_ratio_5d: number;
  five_day_pct_chg: number;
  main_flow_wan: number;
  market_cap_yi: number;
  pe?: number;
  consecutive?: number;
  seal_amount_yi?: number;
  intraday?: IntradaySummary;
  sparkline?: SparkPoint[];
  anomaly?: StockAnomaly;
  monitor?: AbnormalMonitorItem;
  score: number;
  factors?: FactorScore[];
  tags?: string[];
  sources?: string[];
  data_quality?: string;
  explanations?: CardExplanations;
  verdict?: MasterVerdict;
};

/** 刷新各阶段耗时与缓存命中可观测统计。 */
type RefreshTiming = {
  wave1_ms: number;
  filter_ms: number;
  wave2_ms: number;
  duckdb_ms: number;
  ai_ms: number;
  total_ms: number;
  seed_count: number;
  candidate_count: number;
  watchlist_count: number;
  daily_cache_hits: number;
  intraday_points: number;
};

/** 第三方行情接口耗时与稳定性统计。 */
type EndpointMetric = {
  provider: string;
  endpoint: string;
  calls: number;
  failures: number;
  cache_hits: number;
  fallbacks: number;
  avg_ms: number;
  p95_ms: number;
  max_ms: number;
  last_status: number;
  last_error?: string;
  last_at: string;
};

type TrackMeta = {
  id: string;
  name: string;
  description: string;
  count: number;
};

type WatchlistRecord = {
  code: string;
  market: string;
  name: string;
  status: string;
  cost_price?: number;
  entry_note?: string;
};

type RadarProfile = {
  version: string;
  style_summary: string;
  tracks: { id: string; name: string; description: string; quota: number }[];
};

type RadarReport = {
  run_id: string;
  master_id: string;
  master_name: string;
  style_summary: string;
  mode: string;
  trade_date: string;
  captured_at: string;
  session_state: string;
  intraday_pending?: boolean;
  session_guide?: SessionGuide;
  account?: AccountOverview;
  indices: IndexQuote[];
  breadth?: MarketBreadth;
  ladder?: LimitUpLadder;
  hot_sectors: HotSector[];
  tracks: TrackMeta[];
  watchlist: RadarCandidate[];
  focus_codes?: string[];
  candidates: RadarCandidate[];
  market_view?: MasterMarketView;
  timing: RefreshTiming;
  api_metrics?: EndpointMetric[];
  missing?: string[];
  disclaimer: string;
};

/** 已与当前大师关联的个股实战会话摘要，用于在看板卡片上标识“继续聊”并复用会话。 */
export type LinkedStockSession = {
  chatId: string;
  turns: number;
  title: string;
};

/** 从看板发起个股深聊时传给主应用的上下文载荷。 */
export type RadarDiscussPayload = {
  code: string;
  name: string;
  handoverNote: string;
  capturedAt: string;
  defaultQuestion: string;
  sceneLabel?: string;
};

type RadarPanelProps = {
  masterId: string;
  masterName: string;
  linkedSessions: Record<string, LinkedStockSession>;
  focusStock: { code: string; name?: string; seq: number } | null;
  onDiscussStock: (payload: RadarDiscussPayload) => void;
};

const SESSION_MODES: { id: SessionMode; label: string }[] = [
  { id: "auto", label: "自动识别" },
  { id: "auction", label: "竞价 09:15" },
  { id: "morning", label: "早盘 09:30-10:15" },
  { id: "intraday", label: "盘中跟踪" },
  { id: "closed", label: "盘后复盘" },
];

/** 前端即时生成时段指引（供用户点击手动切换时段视角时 0ms 响应）。 */
function buildLocalSessionGuide(mode: SessionMode): SessionGuide {
  let effective: Exclude<SessionMode, "auto"> = "closed";
  if (mode === "auto") {
    const now = new Date();
    const day = now.getDay();
    const hm = now.getHours() * 100 + now.getMinutes();
    if (day !== 0 && day !== 6) {
      if (hm >= 915 && hm < 930) effective = "auction";
      else if (hm >= 930 && hm <= 1015) effective = "morning";
      else if ((hm > 1015 && hm <= 1130) || (hm >= 1300 && hm < 1500))
        effective = "intraday";
    }
  } else {
    effective = mode;
  }

  switch (effective) {
    case "auction":
      return {
        mode,
        effective_phase: "auction",
        phase_label: "集合竞价 09:15–09:29",
        headline: "先看昨涨停溢价与主线竞价强弱，09:20 前挂单可撤不做结论",
        tips: [
          "重点观察昨日高标与连板梯队是否高开超预期，判断今日情绪承接。",
          "持仓股若竞价大幅低开且无板块共振，先定好开盘反抽减仓防守位。",
          "新机会在 09:25 竞价定型后再确认，严禁盲目排单追高。",
        ],
      };
    case "morning":
      return {
        mode,
        effective_phase: "morning",
        phase_label: "早盘黄金1小时 09:30–10:15",
        headline: "开盘 15 分钟多为情绪脉冲，盯首次分歧回踩分时均线的承接",
        tips: [
          "早盘急拉偏离均价 >3% 不追高，耐心等回踩均价线不破且放量转强。",
          "重点对照「连板天梯」与「异动原因」，确认今天真主线再看前排焦点。",
          "持仓股可用仓位若冲高滞涨或跌破防守位，优先按剧本落袋或控仓。",
        ],
      };
    case "intraday":
      return {
        mode,
        effective_phase: "intraday",
        phase_label: "盘中持续跟踪",
        headline: "重承接、防炸板回落，优先守好持仓剧本并观察午后资金回流",
        tips: [
          "中盘轮动杂毛多，若未出现明确主线共振，宁可空仓观望也不硬出手。",
          "已持仓标的盯住分时均价与 T+1 可用仓位，不因盘中震荡情绪化补仓。",
        ],
      };
    default:
      return {
        mode,
        effective_phase: "closed",
        phase_label: "盘后复盘总结",
        headline: "对照全天分时与连板梯队复盘得失，定好明日持仓预案与观察池",
        tips: [
          "检查今日持仓每一笔买卖点在分时图上的位置，区分符合体系与冲动追高。",
          "看清当日涨停梯队与主线持续性，明早 09:25 竞价即可直接验证强弱。",
        ],
      };
  }
}

function isObj(v: unknown): v is Record<string, unknown> {
  return Boolean(v) && typeof v === "object" && !Array.isArray(v);
}

/** 在前端边界对服务端或历史快照中的 Report 做空数组兜底规整，彻底杜绝集合竞价期 Go nil 切片序列化为 null 引发渲染崩溃。 */
function normalizeRadarReport(raw: unknown): RadarReport | null {
  if (!isObj(raw)) return null;
  const rep = { ...(raw as unknown as RadarReport) };
  rep.indices = Array.isArray(rep.indices) ? rep.indices : [];
  rep.hot_sectors = Array.isArray(rep.hot_sectors) ? rep.hot_sectors : [];
  rep.tracks = Array.isArray(rep.tracks) ? rep.tracks : [];
  rep.watchlist = Array.isArray(rep.watchlist) ? rep.watchlist : [];
  rep.candidates = Array.isArray(rep.candidates) ? rep.candidates : [];
  rep.focus_codes = Array.isArray(rep.focus_codes) ? rep.focus_codes : [];
  rep.api_metrics = Array.isArray(rep.api_metrics) ? rep.api_metrics : [];
  rep.missing = Array.isArray(rep.missing) ? rep.missing : [];
  if (isObj(rep.ladder)) {
    const tiers = Array.isArray(rep.ladder.tiers) ? rep.ladder.tiers : [];
    rep.ladder = {
      ...rep.ladder,
      tiers: tiers.map((t) => ({
        ...t,
        stocks: Array.isArray(t?.stocks) ? t.stocks : [],
      })),
      recent_height: Array.isArray(rep.ladder.recent_height)
        ? rep.ladder.recent_height
        : [],
    };
  } else {
    rep.ladder = undefined;
  }
  if (isObj(rep.market_view)) {
    rep.market_view = {
      ...rep.market_view,
      avoid_warnings: Array.isArray(rep.market_view.avoid_warnings)
        ? rep.market_view.avoid_warnings
        : [],
    };
  }
  if (isObj(rep.session_guide)) {
    rep.session_guide = {
      ...rep.session_guide,
      tips: Array.isArray(rep.session_guide.tips) ? rep.session_guide.tips : [],
    };
  }
  return rep;
}

/** 看板局部错误边界：即使遇到极端脏数据也只局部提示重新刷新，绝不让整页白屏丢失左侧导航。 */
class RadarSafeBoundary extends Component<
  { children: ReactNode },
  { hasError: boolean; message: string }
> {
  state = { hasError: false, message: "" };

  static getDerivedStateFromError(err: Error) {
    return { hasError: true, message: err?.message || "渲染异常" };
  }

  componentDidCatch(_err: Error, _info: ErrorInfo) {
    // 保留组件边界恢复能力，不让异常冒泡卸载根应用。
  }

  render() {
    if (this.state.hasError) {
      return (
        <section className="radar-panel">
          <div className="radar-notice error">
            <span>看板快照数据字段异常（{this.state.message}），请点击重试恢复。</span>
            <button
              type="button"
              className="radar-btn secondary"
              onClick={() => this.setState({ hasError: false, message: "" })}
            >
              重新加载看板
            </button>
          </div>
        </section>
      );
    }
    return this.props.children;
  }
}

/** 解析单个 SSE 文本块中的事件类型与 JSON 数据。 */
function parseSSEBlock(block: string): { event: string; data: string } | null {
  let event = "message";
  const lines: string[] = [];
  for (const raw of block.split("\n")) {
    const line = raw.replace(/\r$/, "");
    if (!line || line.startsWith(":")) continue;
    if (line.startsWith("event:")) {
      event = line.slice(6).trim();
    } else if (line.startsWith("data:")) {
      lines.push(line.slice(5).trim());
    }
  }
  if (!lines.length) return null;
  return { event, data: lines.join("\n") };
}

function fmtSigned(v: number, suffix = "%"): string {
  return `${v >= 0 ? "+" : ""}${v.toFixed(2)}${suffix}`;
}

function fmtMoney(v: number): string {
  const abs = Math.abs(v);
  if (abs >= 10000) {
    return `${(v / 10000).toFixed(2)}万`;
  }
  return `${v.toLocaleString("zh-CN", { maximumFractionDigits: 2 })}元`;
}

function fmtPnL(v: number): string {
  const sign = v > 0 ? "+" : "";
  if (Math.abs(v) >= 100000) {
    return `${sign}${(v / 10000).toFixed(2)}万`;
  }
  return `${sign}${v.toLocaleString("zh-CN", { minimumFractionDigits: 2, maximumFractionDigits: 2 })}元`;
}

function pctClass(v: number): string {
  if (v > 0.005) return "up";
  if (v < -0.005) return "down";
  return "flat";
}

function formatOpenChange(card: RadarCandidate): string {
  return (card.open_price ?? 0) > 0 ? fmtSigned(card.open_pct) : "—";
}

function verdictTone(verdict: string): string {
  switch (verdict) {
    case "focus":
    case "hold":
      return "positive";
    case "reduce":
    case "avoid":
      return "warn";
    default:
      return "neutral";
  }
}

/** 构造看板跳转深聊时携带的纯客观盘面、异动与真实 T+1 持仓摘要。 */
function buildStockHandover(
  c: RadarCandidate,
  report: RadarReport | null,
  pos: PositionSummary | null,
): string {
  const parts = [
    `标的：${c.name}（${c.code}.${c.market.toUpperCase()}）`,
    `行情：现价 ${c.price.toFixed(2)}（${fmtSigned(c.pct_chg)}），开盘 ${formatOpenChange(c)}，换手 ${c.turnover.toFixed(2)}%，成交额 ${c.amount_yi.toFixed(2)} 亿（折算全天 ${c.est_daily_amt_yi.toFixed(1)} 亿，5日量比 ${c.est_vol_ratio_5d.toFixed(2)}x），主力资金 ${c.main_flow_wan >= 0 ? "+" : ""}${c.main_flow_wan.toFixed(0)} 万`,
  ];
  if (c.sector_name) parts.push(`所属板块：${c.sector_name}`);
  if (c.anomaly?.content) parts.push(`今日异动原因：${c.anomaly.content}`);
  if (c.monitor) parts.push(`监管预警：当前处于交易所「${c.monitor.label}」区间`);
  if (c.intraday?.summary) parts.push(`分时特征：${c.intraday.summary}`);
  if (pos && pos.total_shares > 0) {
    parts.push(
      `真实持仓：共 ${pos.total_lots} 手（今日可用 ${pos.available_lots} 手 / 今日锁定 ${pos.locked_lots} 手），持仓均价 ${pos.avg_cost.toFixed(2)}，含费摊薄成本 ${pos.diluted_cost.toFixed(2)}，持仓盈亏 ${pos.total_pnl >= 0 ? "+" : ""}${pos.total_pnl.toFixed(0)}元（${fmtSigned(pos.total_pnl_pct)}），今日盈亏 ${pos.today_pnl >= 0 ? "+" : ""}${pos.today_pnl.toFixed(0)}元${pos.position_pct > 0 ? `，占总资金 ${pos.position_pct.toFixed(1)}%` : ""}`,
    );
    if (pos.today_trades && pos.today_trades.length > 0) {
      const tList = pos.today_trades
        .map(
          (tr) =>
            `${tr.trade_time.slice(11, 19)} ${tr.side === "sell" ? "卖" : "买"}${tr.lots}手@${tr.price.toFixed(2)}`,
        )
        .join("；");
      parts.push(`今日已录操作：${tList}`);
    }
  } else if (c.is_watchlist) {
    if (c.watch_status === "holding") {
      parts.push(
        `持仓状态：已持仓${c.cost_price ? `（成本 ${c.cost_price.toFixed(2)}，盈亏 ${fmtSigned(c.profit_pct ?? 0)}）` : ""}${c.entry_note ? `，备注：${c.entry_note}` : ""}`,
      );
    } else {
      parts.push(
        `持仓状态：自选观察中（未持仓）${c.entry_note ? `，备注：${c.entry_note}` : ""}`,
      );
    }
  } else {
    parts.push("持仓状态：未持仓（看板初筛候选）");
  }
  if (report?.breadth) {
    parts.push(
      `大盘环境（${report.captured_at} ${report.session_state}）：涨停 ${report.breadth.limit_up_count} 家、炸板 ${report.breadth.broken_board_count} 家（炸板率 ${report.breadth.broken_rate_pct.toFixed(1)}%）、跌停 ${report.breadth.limit_down_count} 家、最高 ${report.breadth.max_consecutive} 连板`,
    );
  }
  return parts.join("\n");
}

/** 大师实战看板主组件：账户总资金与逐笔流水、连板天梯、异动解读、迷你分时打点与宁缺毋滥精选推荐。 */
export function RadarPanel(props: RadarPanelProps) {
  return (
    <RadarSafeBoundary>
      <RadarPanelInner {...props} />
    </RadarSafeBoundary>
  );
}

function RadarPanelInner({
  masterId,
  masterName,
  linkedSessions,
  focusStock,
  onDiscussStock,
}: RadarPanelProps) {
  const focusRulesId = useId();
  const [profile, setProfile] = useState<RadarProfile | null>(null);
  const [report, setReport] = useState<RadarReport | null>(null);
  const [watchlist, setWatchlist] = useState<WatchlistRecord[]>([]);
  const [poolBadges, setPoolBadges] = useState<Record<string, ThreeDayPoolBadge>>({});
  const [account, setAccount] = useState<AccountProfile>(DEFAULT_ACCOUNT_CONFIG);
  const [trades, setTrades] = useState<PositionTrade[]>([]);
  const [apiMetrics, setApiMetrics] = useState<EndpointMetric[]>([]);

  const [sessionMode, setSessionMode] = useState<SessionMode>("auto");
  const [activeTrack, setActiveTrack] = useState("all");
  // 各区域折叠状态（默认全部不折叠，手动折叠后持久化在本地）。
  const [collapsed, setCollapsed] = useState<Record<string, boolean>>(() => {
    const defaults: Record<string, boolean> = {
      sessionTips: false,
      ladder: false,
      sectors: false,
      watchlist: false,
      focus: false,
      pool: false,
    };
    try {
      const raw = window.localStorage.getItem("stock_dojo_radar_collapsed_v2");
      if (raw) {
        const parsed: unknown = JSON.parse(raw);
        if (isObj(parsed)) {
          for (const k of Object.keys(defaults)) {
            if (typeof parsed[k] === "boolean") {
              defaults[k] = parsed[k] as boolean;
            }
          }
        }
      }
    } catch {
      // 忽略隐私模式或存储受限错误。
    }
    return defaults;
  });
  const [loadingLatest, setLoadingLatest] = useState(false);

  function toggleSection(key: string) {
    setCollapsed((prev) => {
      const next = { ...prev, [key]: !prev[key] };
      try {
        window.localStorage.setItem("stock_dojo_radar_collapsed_v2", JSON.stringify(next));
      } catch {
        // 忽略本地存储写入失败。
      }
      return next;
    });
  }
  const [refreshing, setRefreshing] = useState(false);
  const [refreshMode, setRefreshMode] = useState<"fast" | "ai">("fast");
  const [statusText, setStatusText] = useState("");
  const [errorText, setErrorText] = useState("");
  const [showMetrics, setShowMetrics] = useState(false);
  const [highlightedCode, setHighlightedCode] = useState("");
  const [missingFocus, setMissingFocus] = useState<{ code: string; name?: string } | null>(null);

  // 账户总资金与交易费率行内编辑状态。
  const [editingCapital, setEditingCapital] = useState(false);
  const [capitalInput, setCapitalInput] = useState("");
  const [commWanInput, setCommWanInput] = useState("2.5");
  const [minCommInput, setMinCommInput] = useState("5");
  const [stampQianInput, setStampQianInput] = useState("0.5");
  const [capitalBusy, setCapitalBusy] = useState(false);

  // 逐笔交易流水弹窗目标（null 表示关闭；code 为空表示自由录入任意标的）。
  const [ledgerTarget, setLedgerTarget] = useState<{
    code?: string;
    name?: string;
    price?: number;
  } | null>(null);
  // 右侧详情抽屉当前选中的股票代码（集中展示完整异动、大师剧本与 5 项因子，不撑高卡片）。
  const [detailCode, setDetailCode] = useState("");

  // 自选录入表单状态。
  const [watchQuery, setWatchQuery] = useState("");
  const [watchStatus, setWatchStatus] = useState<"watching" | "holding">("watching");
  const [watchCost, setWatchCost] = useState("");
  const [watchNote, setWatchNote] = useState("");
  const [watchBusy, setWatchBusy] = useState(false);

  const panelRef = useRef<HTMLElement | null>(null);
  const streamAbortRef = useRef<AbortController | null>(null);
  const highlightTimerRef = useRef<number | null>(null);
  const manualVersionRef = useRef(0);
  const [externalMarket, setExternalMarket] = useState<ExternalMarket>({});
  const [backgroundRunning, setBackgroundRunning] = useState(false);
  const [backgroundNotice, setBackgroundNotice] = useState("");
  const [deliveryStatus, setDeliveryStatus] = useState("");
  const [dependencyStatus, setDependencyStatus] = useState("");
  const [recentSignals, setRecentSignals] = useState<
    Array<{
      id: string;
      event_type: string;
      action: string;
      priority: string;
      code?: string;
      name?: string;
      title: string;
      summary: string;
      guard_status?: string;
      guard_reason?: string;
      created_ns?: number;
    }>
  >([]);
  const [showSignals, setShowSignals] = useState(false);

  useEffect(() => {
    let active = true;
    streamAbortRef.current?.abort();
    streamAbortRef.current = null;
    setRefreshing(false);
    setStatusText("");
    setErrorText("");
    setActiveTrack("all");
    setLoadingLatest(true);
    setBackgroundRunning(false);
    setBackgroundNotice("");
    setDeliveryStatus("");
    setDependencyStatus("");
    setReport(null);
    let pollMs = 10000;
    let timer: number | undefined;
    let loading = false;
    let hydrated = false;

    const readLatest = (initial = false) => {
      if (loading || (!initial && (document.hidden || streamAbortRef.current))) return;
      loading = true;
      const manualVersion = manualVersionRef.current;
      void fetch(`/api/radar/latest?master=${encodeURIComponent(masterId)}`, {
        signal: AbortSignal.timeout(8000),
      })
        .then((res) => (res.ok ? res.json() : Promise.reject(new Error("加载看板失败"))))
        .then((data: unknown) => {
          if (!active || !isObj(data)) return;
          if (typeof data.poll_interval_ms === "number" && data.poll_interval_ms >= 1000) {
            pollMs = data.poll_interval_ms;
          }
          setBackgroundRunning(isObj(data.job) && data.job.master_id === masterId);
          if (isObj(data.background)) {
            const status = data.background;
            setBackgroundNotice(
              typeof status.last_error === "string" ? status.last_error
                : typeof status.calendar === "string" ? status.calendar
                : status.stale === true ? "行情快照已过期" : "",
            );
          }
          if (isObj(data.notifications)) {
            const notification = data.notifications;
            const pending = typeof notification.pending === "number" ? notification.pending : 0;
            const failed = typeof notification.last_error === "string" && notification.last_error !== "";
            const sentAt = typeof notification.last_sent_at === "string" ? new Date(notification.last_sent_at) : undefined;
            const sentTime = sentAt && !Number.isNaN(sentAt.getTime())
              ? sentAt.toLocaleString("zh-CN", { timeZone: "Asia/Shanghai", month: "2-digit", day: "2-digit", hour: "2-digit", minute: "2-digit" })
              : "";
            setDeliveryStatus(failed ? `飞书发送异常 · 待发送 ${pending} 条`
              : pending > 0 ? `飞书待发送 ${pending} 条`
              : sentTime ? `飞书最近发送 ${sentTime}` : "");
            if (Array.isArray(notification.recent_signals)) {
              setRecentSignals(
                notification.recent_signals.filter((item): item is {
                  id: string;
                  event_type: string;
                  action: string;
                  priority: string;
                  code?: string;
                  name?: string;
                  title: string;
                  summary: string;
                  guard_status?: string;
                  guard_reason?: string;
                  created_ns?: number;
                } => isObj(item) && typeof item.id === "string" && typeof item.title === "string"),
              );
            }
          }
          const marketBlocked = isObj(data.market_breakers)
            ? Object.entries(data.market_breakers)
              .filter(([, until]) => typeof until === "string" && Date.parse(until) > Date.now())
              .map(([source]) => ({ fuyao: "扶摇", eastmoney: "东财", tencent: "腾讯", sina: "新浪" })[source] ?? source)
            : [];
          const modelBlocked = typeof data.model_blocked_until === "string" && Date.parse(data.model_blocked_until) > Date.now();
          setDependencyStatus([
            marketBlocked.length > 0 ? `行情源冷却中（${marketBlocked.join("、")}）` : "",
            modelBlocked ? "大师模型冷却中" : "",
          ].filter(Boolean).join(" · "));
          if (manualVersion === manualVersionRef.current) {
            const snapshot = normalizeRadarReport(data.report);
            if (snapshot) setReport(snapshot);
          }
          setPoolBadges(readPoolBadges(data.three_day_pools));
          setExternalMarket(isObj(data.external_market) ? data.external_market : {});
          setApiMetrics(
            Array.isArray(data.api_metrics) ? (data.api_metrics as EndpointMetric[]) : [],
          );
          if (hydrated) return;
          hydrated = true;
          setErrorText("");
          if (isObj(data.profile)) {
            setProfile(data.profile as unknown as RadarProfile);
          }
          setWatchlist(
            Array.isArray(data.watchlist) ? (data.watchlist as WatchlistRecord[]) : [],
          );
          if (isObj(data.account) && typeof data.account.total_capital === "number") {
            setAccount({
              total_capital: data.account.total_capital,
              commission_rate:
                typeof data.account.commission_rate === "number" && data.account.commission_rate > 0
                  ? data.account.commission_rate
                  : DEFAULT_ACCOUNT_CONFIG.commission_rate,
              min_commission:
                typeof data.account.min_commission === "number" && data.account.min_commission >= 0
                  ? data.account.min_commission
                  : DEFAULT_ACCOUNT_CONFIG.min_commission,
              stamp_duty_rate:
                typeof data.account.stamp_duty_rate === "number" && data.account.stamp_duty_rate >= 0
                  ? data.account.stamp_duty_rate
                  : DEFAULT_ACCOUNT_CONFIG.stamp_duty_rate,
            });
          }
          setTrades(Array.isArray(data.trades) ? (data.trades as PositionTrade[]) : []);
        })
        .catch(() => {
          if (active && initial) setErrorText("加载最近看板快照失败，页面会继续尝试读取。");
        })
        .finally(() => {
          loading = false;
          if (active && initial) setLoadingLatest(false);
        });
    };

    const scheduleRead = () => {
      timer = window.setTimeout(() => {
        readLatest();
        scheduleRead();
      }, pollMs);
    };
    const onVisibility = () => readLatest();
    readLatest(true);
    scheduleRead();
    document.addEventListener("visibilitychange", onVisibility);

    return () => {
      active = false;
      window.clearTimeout(timer);
      document.removeEventListener("visibilitychange", onVisibility);
      streamAbortRef.current?.abort();
    };
  }, [masterId]);

  // 响应从会话页跳回看板定位指定股票：若在折叠区里自动展开，滚到对应卡片并高亮。
  useEffect(() => {
    if (!focusStock?.code || loadingLatest) return;
    setActiveTrack("all");
    setCollapsed((prev) => ({ ...prev, watchlist: false, focus: false, pool: false }));
    setMissingFocus(null);

    const frame = window.requestAnimationFrame(() => {
      const root = panelRef.current;
      if (!root) return;
      const target = root.querySelector<HTMLElement>(
        `[data-stock-code="${focusStock.code}"]`,
      );
      if (target) {
        target.scrollIntoView({ behavior: "smooth", block: "center" });
        setHighlightedCode(focusStock.code);
        if (highlightTimerRef.current !== null) {
          window.clearTimeout(highlightTimerRef.current);
        }
        highlightTimerRef.current = window.setTimeout(() => {
          setHighlightedCode("");
        }, 2800);
      } else {
        setMissingFocus({ code: focusStock.code, name: focusStock.name });
      }
    });
    return () => window.cancelAnimationFrame(frame);
  }, [focusStock, loadingLatest, report, watchlist.length]);

  useEffect(() => {
    if (!detailCode) return;
    const onKey = (e: KeyboardEvent) => {
      if (e.key === "Escape") setDetailCode("");
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, [detailCode]);

  useEffect(() => {
    return () => {
      if (highlightTimerRef.current !== null) {
        window.clearTimeout(highlightTimerRef.current);
      }
    };
  }, []);

  /** 按代码聚合全部逐笔流水，并实时结合最新价与账户总资金计算 T+1 持仓汇总。 */
  const tradesByCode = useMemo(() => {
    const map = new Map<string, PositionTrade[]>();
    for (const tr of trades) {
      const list = map.get(tr.code) ?? [];
      list.push(tr);
      map.set(tr.code, list);
    }
    return map;
  }, [trades]);

  const effectiveTradeDate = useMemo(() => {
    if (report?.trade_date) return report.trade_date;
    const d = new Date();
    const pad = (n: number) => String(n).padStart(2, "0");
    return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())}`;
  }, [report?.trade_date]);

  const watchCardByCode = useMemo(
    () => new Map((report?.watchlist ?? []).map((c) => [c.code, c])),
    [report?.watchlist],
  );

  function derivePrevClose(card?: RadarCandidate): number {
    if (!card) return 0;
    if (card.prev_close && card.prev_close > 0) return card.prev_close;
    if (card.price > 0 && card.pct_chg !== -100) {
      return Number((card.price / (1 + card.pct_chg / 100)).toFixed(2));
    }
    return 0;
  }

  /** 动态计算实时账户仓位、今日盈亏与券商同口径含税费持仓盈亏（改资金/费率/流水立刻刷新）。 */
  const liveAccount = useMemo<AccountOverview>(() => {
    const suggestedMax = report?.market_view?.suggested_max_pct ?? report?.account?.suggested_max_pct ?? 40;
    let totalMV = 0;
    let totalToday = 0;
    let totalDiluted = 0;
    let totalUnrealized = 0;
    let totalRealized = 0;
    let totalFees = 0;
    let holdingCount = 0;
    const codes = new Set<string>([
      ...watchlist.map((w) => w.code),
      ...Array.from(tradesByCode.keys()),
    ]);
    for (const code of codes) {
      const card = watchCardByCode.get(code);
      const trs = tradesByCode.get(code) ?? [];
      const sum =
        trs.length > 0
          ? computePositionClient(
              code,
              trs,
              effectiveTradeDate,
              card?.price ?? 0,
              derivePrevClose(card),
              account,
            )
          : card?.position ?? null;
      if (!sum) continue;
      totalRealized += sum.realized_pnl;
      totalFees += sum.total_fees ?? 0;
      totalToday += sum.today_pnl ?? 0;
      if (sum.total_shares > 0) {
        holdingCount++;
        totalMV += sum.market_value > 0 ? sum.market_value : sum.cost_amount;
        totalUnrealized += sum.unrealized_pnl;
        totalDiluted += sum.total_pnl;
      } else if ((sum.today_trades?.length ?? 0) > 0) {
        // 与东方财富日内规则一致：当日盘中清仓标的在日终清算前仍计入当日持仓盈亏。
        totalDiluted += sum.total_pnl;
      }
    }
    const cap = account.total_capital;
    const posPct = cap > 0 ? Number(((totalMV / cap) * 100).toFixed(1)) : 0;
    const availCash = cap > 0 ? Math.max(0, cap - totalMV) : 0;
    return {
      total_capital: cap,
      total_market_value: totalMV,
      available_cash: availCash,
      total_position_pct: posPct,
      suggested_max_pct: suggestedMax,
      overweight: cap > 0 && suggestedMax > 0 && posPct > suggestedMax + 5,
      total_today_pnl: totalToday,
      total_diluted_pnl: totalDiluted,
      total_unrealized_pnl: totalUnrealized,
      total_realized_pnl: totalRealized,
      total_fees: totalFees,
      holding_count: holdingCount,
    };
  }, [account, effectiveTradeDate, report, tradesByCode, watchCardByCode, watchlist]);

  const activeSessionGuide = useMemo(() => {
    if (sessionMode === "auto" && report?.session_guide && report.session_guide.mode === "auto") {
      return report.session_guide;
    }
    return buildLocalSessionGuide(sessionMode);
  }, [sessionMode, report?.session_guide]);

  /** 触发两阶段 SSE 看板刷新：阶段 1 秒出客观看板，阶段 2（ai 模式）流式补全大师点评与持仓剧本。 */
  async function triggerRefresh(mode: "fast" | "ai") {
    if (streamAbortRef.current) return;
    manualVersionRef.current += 1;
    const controller = new AbortController();
    streamAbortRef.current = controller;
    setRefreshing(true);
    setRefreshMode(mode);
    setErrorText("");
    setMissingFocus(null);
    setStatusText("正在连接后台任务…");

    try {
      const res = await fetch("/api/radar/refresh", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({
          master_id: masterId,
          mode,
          session_mode: sessionMode,
        }),
        signal: controller.signal,
      });
      if (!res.ok || !res.body) {
        const msg = await res.text().catch(() => "");
        throw new Error(msg || "看板刷新接口返回异常");
      }

      const reader = res.body.getReader();
      const decoder = new TextDecoder();
      let buffer = "";
      for (;;) {
        const { done, value } = await reader.read();
        if (done || controller.signal.aborted) break;
        buffer += decoder.decode(value, { stream: true });
        for (;;) {
          const splitIdx = buffer.indexOf("\n\n");
          if (splitIdx < 0) break;
          const block = buffer.slice(0, splitIdx);
          buffer = buffer.slice(splitIdx + 2);
          const ev = parseSSEBlock(block);
          if (!ev) continue;
          let payload: unknown;
          try {
            payload = JSON.parse(ev.data);
          } catch {
            continue;
          }
          if (ev.event === "status" && isObj(payload) && typeof payload.label === "string") {
            setStatusText(payload.label);
          } else if ((ev.event === "objective" || ev.event === "done") && isObj(payload)) {
            const nextReport = normalizeRadarReport(payload);
            if (!nextReport) continue;
            setReport(nextReport);
            if (Array.isArray(nextReport.api_metrics)) {
              setApiMetrics(nextReport.api_metrics);
            }
            if (ev.event === "objective" && mode === "ai") {
              setStatusText(`客观盘面已就绪，「${masterName}」正在生成持仓剧本与精选研判…`);
            }
          } else if (ev.event === "error" && isObj(payload) && typeof payload.error === "string") {
            setErrorText(payload.error);
          }
        }
      }
    } catch {
      if (!controller.signal.aborted) {
        setErrorText("连接后台任务失败，请稍后重试。");
      }
    } finally {
      if (streamAbortRef.current === controller) {
        streamAbortRef.current = null;
        setRefreshing(false);
        setStatusText("");
      }
    }
  }

  /** 保存用户录入的账户总资金与默认佣金/印花税费率。 */
  async function handleSaveCapital() {
    if (capitalBusy) return;
    const raw = Number(capitalInput.trim());
    const commWan = Number(commWanInput.trim());
    const minComm = Number(minCommInput.trim());
    const stampQian = Number(stampQianInput.trim());
    if (!Number.isFinite(raw) || raw < 0) {
      setErrorText("请输入有效的账户总资金（单位：元，非负数）");
      return;
    }
    if (!Number.isFinite(commWan) || commWan < 0 || !Number.isFinite(minComm) || minComm < 0 || !Number.isFinite(stampQian) || stampQian < 0) {
      setErrorText("佣金与印花税费率不能为负数");
      return;
    }
    setCapitalBusy(true);
    setErrorText("");
    try {
      const res = await fetch("/api/portfolio/account", {
        method: "PUT",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({
          total_capital: raw,
          commission_rate: commWan / 10000,
          min_commission: minComm,
          stamp_duty_rate: stampQian / 1000,
        }),
        signal: AbortSignal.timeout(8000),
      });
      const data: unknown = await res.json().catch(() => ({}));
      if (!res.ok || !isObj(data)) {
        const msg = isObj(data) && typeof data.error === "string" ? data.error : "保存账户配置失败";
        setErrorText(msg);
        return;
      }
      setAccount({
        total_capital: Number(data.total_capital ?? raw),
        commission_rate: Number(data.commission_rate ?? commWan / 10000),
        min_commission: Number(data.min_commission ?? minComm),
        stamp_duty_rate: Number(data.stamp_duty_rate ?? stampQian / 1000),
      });
      setEditingCapital(false);
    } catch {
      setErrorText("保存账户配置失败，请稍后重试。");
    } finally {
      setCapitalBusy(false);
    }
  }

  /** 同步最新 watchlist 状态到当前看板 report.watchlist，确保清仓/加仓后卡片标签 0ms 切换。 */
  function syncWatchlistStatusToReport(nextList: WatchlistRecord[]) {
    const statusByCode = new Map(nextList.map((w) => [w.code, w]));
    setReport((prev) =>
      prev
        ? {
            ...prev,
            watchlist: prev.watchlist.map((c) => {
              const rec = statusByCode.get(c.code);
              if (!rec) return c;
              return {
                ...c,
                watch_status: rec.status,
                cost_price: rec.cost_price ?? 0,
              };
            }),
          }
        : prev,
    );
  }

  /** 新增一笔买卖交易流水并立刻同步本地流水与自选列表。 */
  async function handleAddTrade(payload: {
    query: string;
    code: string;
    name: string;
    side: "buy" | "sell";
    lots: number;
    price: number;
    fee: number;
    trade_time: string;
    is_initial: boolean;
    tag: string;
    note: string;
  }): Promise<boolean> {
    setErrorText("");
    try {
      const res = await fetch("/api/portfolio/trades", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify(payload),
        signal: AbortSignal.timeout(10000),
      });
      const data: unknown = await res.json().catch(() => ({}));
      if (!res.ok || !isObj(data) || !isObj(data.trade)) {
        const msg = isObj(data) && typeof data.error === "string" ? data.error : "保存交易流水失败";
        setErrorText(msg);
        return false;
      }
      const saved = data.trade as unknown as PositionTrade;
      setTrades((prev) => [...prev, saved]);
      if (Array.isArray(data.watchlist)) {
        const nextList = data.watchlist as WatchlistRecord[];
        setWatchlist(nextList);
        syncWatchlistStatusToReport(nextList);
      }
      return true;
    } catch {
      setErrorText("保存交易流水超时，请稍后重试。");
      return false;
    }
  }

  /** 修改已有单笔流水（例如修正历史卖出日期或实际费用）并同步本地状态。 */
  async function handleUpdateTrade(
    id: string,
    payload: {
      side: "buy" | "sell";
      lots: number;
      price: number;
      fee: number;
      trade_time: string;
      is_initial: boolean;
      tag: string;
      note: string;
    },
  ): Promise<boolean> {
    setErrorText("");
    try {
      const res = await fetch(`/api/portfolio/trades/${encodeURIComponent(id)}`, {
        method: "PUT",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify(payload),
        signal: AbortSignal.timeout(10000),
      });
      const data: unknown = await res.json().catch(() => ({}));
      if (!res.ok || !isObj(data) || !isObj(data.trade)) {
        const msg = isObj(data) && typeof data.error === "string" ? data.error : "修改交易流水失败";
        setErrorText(msg);
        return false;
      }
      const updated = data.trade as unknown as PositionTrade;
      setTrades((prev) => prev.map((t) => (t.id === updated.id ? updated : t)));
      if (Array.isArray(data.watchlist)) {
        const nextList = data.watchlist as WatchlistRecord[];
        setWatchlist(nextList);
        syncWatchlistStatusToReport(nextList);
      }
      return true;
    } catch {
      setErrorText("修改交易流水超时，请稍后重试。");
      return false;
    }
  }

  /** 删除单笔交易流水并同步刷新自选状态。 */
  async function handleDeleteTrade(id: string) {
    try {
      const res = await fetch(`/api/portfolio/trades/${encodeURIComponent(id)}`, {
        method: "DELETE",
        signal: AbortSignal.timeout(8000),
      });
      if (!res.ok) return;
      setTrades((prev) => prev.filter((t) => t.id !== id));
      const wRes = await fetch("/api/watchlist", { signal: AbortSignal.timeout(6000) });
      if (wRes.ok) {
        const wList = (await wRes.json()) as WatchlistRecord[];
        if (Array.isArray(wList)) {
          setWatchlist(wList);
          syncWatchlistStatusToReport(wList);
        }
      }
    } catch {
      setErrorText("删除交易流水失败，请稍后重试。");
    }
  }

  /** 添加自选股（支持 6 位代码、简称或俗称，后端自动核验并持久化）。 */
  async function handleAddWatchlist(overrideQuery?: string) {
    const q = (overrideQuery ?? watchQuery).trim();
    if (!q || watchBusy) return;
    setWatchBusy(true);
    setErrorText("");
    try {
      const parsedCost = !overrideQuery && watchCost.trim() ? Number(watchCost.trim()) : 0;
      const res = await fetch("/api/watchlist", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({
          query: q,
          status: overrideQuery ? "watching" : watchStatus,
          cost_price: Number.isFinite(parsedCost) && parsedCost > 0 ? parsedCost : 0,
          entry_note: overrideQuery ? "" : watchNote.trim(),
        }),
        signal: AbortSignal.timeout(10000),
      });
      const data: unknown = await res.json().catch(() => ({}));
      if (!res.ok || !isObj(data)) {
        const msg = isObj(data) && typeof data.error === "string" ? data.error : "添加自选失败";
        setErrorText(msg);
        return;
      }
      const saved = data as unknown as WatchlistRecord;
      setWatchlist((prev) => [saved, ...prev.filter((item) => item.code !== saved.code)]);
      setMissingFocus(null);
      if (!overrideQuery) {
        setWatchQuery("");
        setWatchCost("");
        setWatchNote("");
      }
    } catch {
      setErrorText("添加自选股超时或失败，请检查代码或网络。");
    } finally {
      setWatchBusy(false);
    }
  }

  async function toggleWatchStatus(item: WatchlistRecord) {
    if (watchBusy) return;
    const nextStatus = item.status === "holding" ? "watching" : "holding";
    setWatchBusy(true);
    try {
      const res = await fetch(`/api/watchlist/${encodeURIComponent(item.code)}`, {
        method: "PATCH",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({
          status: nextStatus,
          cost_price: item.cost_price ?? 0,
          entry_note: item.entry_note ?? "",
        }),
        signal: AbortSignal.timeout(8000),
      });
      if (!res.ok) return;
      const updated = (await res.json()) as WatchlistRecord;
      setWatchlist((prev) => prev.map((w) => (w.code === updated.code ? updated : w)));
      setReport((prev) =>
        prev
          ? {
              ...prev,
              watchlist: prev.watchlist.map((c) =>
                c.code === updated.code ? { ...c, watch_status: updated.status } : c,
              ),
            }
          : prev,
      );
    } finally {
      setWatchBusy(false);
    }
  }

  async function removeWatchlist(code: string) {
    if (watchBusy) return;
    setWatchBusy(true);
    try {
      const res = await fetch(`/api/watchlist/${encodeURIComponent(code)}`, {
        method: "DELETE",
        signal: AbortSignal.timeout(8000),
      });
      if (!res.ok) return;
      setWatchlist((prev) => prev.filter((w) => w.code !== code));
      setReport((prev) =>
        prev
          ? { ...prev, watchlist: prev.watchlist.filter((c) => c.code !== code) }
          : prev,
      );
    } finally {
      setWatchBusy(false);
    }
  }

  const tracks = report?.tracks ?? [];
  const focusCodeSet = useMemo(() => new Set(report?.focus_codes ?? []), [report?.focus_codes]);
  const focusCards = useMemo(
    () =>
      (report?.candidates ?? [])
        .filter((c) => focusCodeSet.has(c.code))
        .sort((a, b) => b.score - a.score || a.code.localeCompare(b.code)),
    [report?.candidates, focusCodeSet],
  );
  const filteredCandidates = useMemo(
    () =>
      (report?.candidates ?? [])
        .filter((c) => activeTrack === "all" || c.track_id === activeTrack)
        .sort((a, b) => b.score - a.score || a.code.localeCompare(b.code)),
    [report?.candidates, activeTrack],
  );
  const sortedWatchlist = useMemo(() => {
    return [...watchlist].sort((a, b) => {
      const sa = watchCardByCode.get(a.code)?.score ?? -1;
      const sb = watchCardByCode.get(b.code)?.score ?? -1;
      if (sa !== sb) return sb - sa;
      return a.code.localeCompare(b.code);
    });
  }, [watchlist, watchCardByCode]);

  function getLivePosition(
    code: string,
    price: number,
    prevClose: number,
    fallback?: PositionSummary,
  ): PositionSummary | null {
    const trs = tradesByCode.get(code) ?? [];
    if (trs.length > 0) {
      return computePositionClient(code, trs, effectiveTradeDate, price, prevClose, account);
    }
    return fallback ?? null;
  }

  function renderStockCard(
    c: RadarCandidate,
    opts?: { watchRec?: WatchlistRecord; variant?: "focus" | "holding" | "pool" },
  ) {
    const watchRec = opts?.watchRec;
    const variant = opts?.variant ?? "pool";
    const linked = linkedSessions[c.code];
    const isFocused = highlightedCode === c.code;
    const livePos = c.is_watchlist
      ? getLivePosition(c.code, c.price, derivePrevClose(c), c.position)
      : null;
    const isHolding =
      livePos !== null
        ? livePos.total_shares > 0
        : watchRec
          ? watchRec.status === "holding"
          : c.watch_status === "holding";
    const tradeCount = (tradesByCode.get(c.code) ?? []).length;
    const isCompactCard = variant === "holding";

    return (
      <article
        className={`radar-card ${variant === "focus" ? "focus-pick" : ""} ${isFocused ? "focused" : ""}`}
        data-stock-code={c.code}
        key={`${variant}-${c.code}`}
      >
        <div className="radar-card-top">
          <div className="radar-stock-id">
            <strong>{c.name}</strong>
            <span className="radar-code">{c.code}</span>
            <ThreeDayBadge badge={c.three_day_pool} />
            {c.sector_name && <span className="radar-chip">{c.sector_name}</span>}
            {c.is_watchlist && (
              <span className={`radar-chip ${isHolding ? "holding" : "watching"}`}>
                {isHolding ? "持仓" : "观察"}
              </span>
            )}
            {c.monitor && (
              <span
                className="radar-chip monitor-warn"
                title={`交易所${c.monitor.label}${c.monitor.start_date ? `（自 ${c.monitor.start_date}）` : ""}`}
              >
                <ShieldAlert size={10} />
                {c.monitor.label}
              </span>
            )}
          </div>
          <div className="radar-card-score">
            <span className="radar-score-pill" title="当前大师动态多维客观综合分">
              {c.score.toFixed(1)}分
            </span>
            <button
              type="button"
              className={`radar-ask-btn ${linked ? "linked" : ""}`}
              title={
                linked
                  ? `复用已有会话「${linked.title}」（已聊 ${linked.turns} 轮）并带入最新盘面`
                  : `为 ${c.name}/${c.code} 创建专属实战会话并请大师拆解`
              }
              onClick={() =>
                onDiscussStock({
                  code: c.code,
                  name: c.name,
                  handoverNote: buildStockHandover(c, report, livePos),
                  capturedAt: report?.captured_at || "",
                  defaultQuestion: isHolding
                    ? `我目前持有 ${c.name}（${c.code}），请结合我的真实仓位、T+1 可用份额和最新盘面，帮我细化接下来的持有/减仓/防守应对方案。`
                    : `按你的体系帮我深拆一下 ${c.name}（${c.code}）当前这份盘面，值不值得出手、确认条件和放弃条件是什么？`,
                })
              }
            >
              {linked ? (
                <>
                  <MessageSquare size={12} />
                  继续聊·{linked.turns}轮
                </>
              ) : (
                <>
                  问大师
                  <ArrowUpRight size={12} />
                </>
              )}
            </button>
          </div>
        </div>

        {/* 持仓专属：T+1 可用/锁仓 + 双成本 + 实时盈亏条 */}
        {livePos && livePos.total_shares > 0 && (
          <div className="radar-pos-strip">
            <div className="radar-pos-main">
              <span>
                持仓 <b>{livePos.total_lots}手</b>
                {livePos.position_pct > 0 && (
                  <small>（占总仓 {livePos.position_pct.toFixed(1)}%）</small>
                )}
              </span>
              <span className="radar-t1-badges">
                <i className="avail">可用 {livePos.available_lots}手</i>
                {livePos.locked_lots > 0 && (
                  <i className="locked">今锁 {livePos.locked_lots}手</i>
                )}
              </span>
            </div>
            <div className="radar-pos-sub">
              <span>
                均价 <b>{livePos.avg_cost.toFixed(2)}</b> · 含费摊薄{" "}
                <b>{livePos.diluted_cost.toFixed(2)}</b>
              </span>
              <span
                className={pctClass(livePos.total_pnl)}
                title={`券商同口径（含已实现 ${livePos.realized_pnl >= 0 ? "+" : ""}${livePos.realized_pnl.toFixed(2)}元，税费 ${livePos.total_fees.toFixed(2)}元；均价浮盈 ${livePos.unrealized_pnl >= 0 ? "+" : ""}${livePos.unrealized_pnl.toFixed(2)}元）`}
              >
                盈亏 {fmtPnL(livePos.total_pnl)} ({fmtSigned(livePos.total_pnl_pct)})
              </span>
              <span className={pctClass(livePos.today_pnl)}>
                今日 {fmtPnL(livePos.today_pnl)}
              </span>
            </div>
          </div>
        )}

        <div className="radar-metrics-row">
          <div className={`radar-price ${pctClass(c.pct_chg)}`}>
            <b>{c.price > 0 ? c.price.toFixed(2) : "--"}</b>
            <span>{fmtSigned(c.pct_chg)}</span>
          </div>
          <div className="radar-kv-grid">
            <div className="radar-kv">
              <span>开盘</span>
              <b className={c.open_price ? pctClass(c.open_pct) : undefined}>{formatOpenChange(c)}</b>
            </div>
            <div className="radar-kv">
              <span>换手</span>
              <b>{c.turnover.toFixed(1)}%</b>
            </div>
            <div className="radar-kv">
              <span>额/预估</span>
              <b>
                {c.amount_yi.toFixed(1)}/{c.est_daily_amt_yi.toFixed(1)}亿
              </b>
            </div>
            <div className="radar-kv">
              <span>量比</span>
              <b>{c.est_vol_ratio_5d.toFixed(2)}x</b>
            </div>
            <div className="radar-kv">
              <span>主力</span>
              <b className={pctClass(c.main_flow_wan)}>
                {c.main_flow_wan >= 0 ? "+" : ""}
                {(c.main_flow_wan / 10000).toFixed(2)}亿
              </b>
            </div>
            <div className="radar-kv">
              <span>近5日</span>
              <b className={pctClass(c.five_day_pct_chg)}>
                {fmtSigned(c.five_day_pct_chg)}
              </b>
            </div>
          </div>
        </div>

        {/* 原生轻量 SVG 迷你分时图（持仓股同时打点标出当日买卖点） */}
        {report?.intraday_pending ? (
          <p className="radar-intraday-line">今日分时将在 09:30 开盘后显示</p>
        ) : (c.sparkline?.length ?? 0) >= 2 && (
          <MiniIntradayChart
            points={c.sparkline}
            prevClose={c.prev_close}
            pctChg={c.pct_chg}
            tradeDate={c.intraday?.trade_date}
            source={c.intraday?.source}
            intervalMinutes={c.intraday?.interval_minutes}
            todayTrades={livePos?.today_trades}
          />
        )}

        {/* 紧凑持仓卡：严格控高（最多 2 行精华摘要，彻底消灭重复异动与留白大洞）；完整异动与剧本进右侧详情抽屉 */}
        {isCompactCard ? (
          <>
            {c.verdict ? (
              <div className={`radar-verdict compact ${verdictTone(c.verdict.verdict)}`}>
                <div className="radar-verdict-head">
                  <span className="radar-verdict-badge">{c.verdict.verdict_label}</span>
                  {c.verdict.strategy_tag && <strong>{c.verdict.strategy_tag}</strong>}
                </div>
                <p className="radar-verdict-clamp">{c.verdict.thesis}</p>
              </div>
            ) : c.anomaly?.content ? (
              <p className="radar-anomaly-line" title={c.anomaly.content}>
                <span>{c.anomaly.tag_name || "异动"}</span>
                {c.anomaly.content}
              </p>
            ) : c.intraday?.summary ? (
              <p className="radar-intraday-line" title={c.intraday.summary}>
                <span>分时</span>
                {c.intraday.summary}
              </p>
            ) : null}

            <div className="radar-tag-row">
              {c.track_name && <span className="radar-mini-tag track">{c.track_name}</span>}
              {(c.tags ?? []).slice(0, 3).map((t) => (
                <span className="radar-mini-tag" key={t}>
                  {t}
                </span>
              ))}
              {c.entry_note && (
                <span className="radar-mini-tag note" title={c.entry_note}>
                  注：{c.entry_note}
                </span>
              )}
            </div>
          </>
        ) : (
          <>
            {/* 焦点新机会宽卡：保留 2 行异动摘要 + 大师完整 4 句带教拆解 */}
            {c.anomaly?.content && (
              <p className="radar-anomaly-line" title={c.anomaly.content}>
                <span>{c.anomaly.tag_name || "异动"}</span>
                {c.anomaly.content}
              </p>
            )}
            {c.intraday?.summary && (
              <p className="radar-intraday-line" title={c.intraday.summary}>
                <span>分时</span>
                {c.intraday.summary}
              </p>
            )}
            <div className="radar-tag-row">
              {c.track_name && <span className="radar-mini-tag track">{c.track_name}</span>}
              {(c.tags ?? []).slice(0, 3).map((t) => (
                <span className="radar-mini-tag" key={t}>
                  {t}
                </span>
              ))}
            </div>
            {c.verdict && (
              <div className={`radar-verdict ${verdictTone(c.verdict.verdict)}`}>
                <div className="radar-verdict-head">
                  <span className="radar-verdict-badge">{c.verdict.verdict_label}</span>
                  {c.verdict.strategy_tag && <strong>{c.verdict.strategy_tag}</strong>}
                </div>
                <p className="radar-verdict-thesis">{c.verdict.thesis}</p>
                <div className="radar-verdict-grid">
                  <div>
                    <small>{isHolding ? "继续持有条件" : "可出手条件"}</small>
                    <span>{c.verdict.confirm_signal}</span>
                  </div>
                  <div>
                    <small>{isHolding ? "防守止损红线" : "直接放弃条件"}</small>
                    <span>{c.verdict.invalid_signal}</span>
                  </div>
                </div>
                {isHolding && c.verdict.trim_signal && (
                  <p className="radar-verdict-trim">
                    <b>减仓 / 做T：</b>
                    {c.verdict.trim_signal}
                  </p>
                )}
                {c.verdict.guardrail_reason && (
                  <p className="radar-verdict-risk" style={{ color: "var(--warn, #d97706)" }}>
                    护栏修正：{c.verdict.guardrail_reason}
                  </p>
                )}
                {c.verdict.risk_note && (
                  <p className="radar-verdict-risk">风险：{c.verdict.risk_note}</p>
                )}
              </div>
            )}
            {c.explanations && ((c.explanations.why_selected?.length ?? 0) > 0 || (c.explanations.why_now?.length ?? 0) > 0) && (
              <div style={{ marginTop: "8px", padding: "8px 10px", borderRadius: "6px", background: "var(--panel-subtle, rgba(148,163,184,0.08))", fontSize: "12px", display: "flex", flexDirection: "column", gap: "4px" }}>
                {c.explanations.why_selected && c.explanations.why_selected.length > 0 && (
                  <div>
                    <strong style={{ marginRight: "6px" }}>入选依据：</strong>
                    {c.explanations.why_selected.slice(0, 2).map((item, idx) => (
                      <span key={idx} style={{ marginRight: "8px" }}>
                        [{item.quality === "observed" ? "客观" : "推演"}] {item.text}
                      </span>
                    ))}
                  </div>
                )}
                {c.explanations.why_now && c.explanations.why_now.length > 0 && (
                  <div>
                    <strong style={{ marginRight: "6px" }}>当下催化：</strong>
                    {c.explanations.why_now.slice(0, 2).map((item, idx) => (
                      <span key={idx} style={{ marginRight: "8px" }}>
                        [{item.quality === "observed" ? "客观" : item.quality === "inferred" ? "推演" : "待证"}] {item.text}
                      </span>
                    ))}
                  </div>
                )}
              </div>
            )}
          </>
        )}

        <div className="radar-card-foot">
          <button
            type="button"
            className="radar-expand-btn"
            onClick={() => setDetailCode(c.code)}
          >
            详情 · 因子({c.factors?.length ?? 0})
            <ArrowUpRight size={12} />
          </button>
          <div className="radar-watch-actions">
            <button
              type="button"
              className="radar-trade-trigger"
              onClick={() =>
                setLedgerTarget({ code: c.code, name: c.name, price: c.price })
              }
            >
              <ReceiptText size={12} />
              {tradeCount > 0 ? `流水(${tradeCount})` : "+ 记一笔"}
            </button>
            {watchRec && (
              <>
                <button
                  type="button"
                  disabled={watchBusy}
                  onClick={() => void toggleWatchStatus(watchRec)}
                >
                  切{watchRec.status === "holding" ? "观察" : "持仓"}
                </button>
                <button
                  type="button"
                  aria-label="移除自选"
                  disabled={watchBusy}
                  onClick={() => void removeWatchlist(watchRec.code)}
                >
                  <Trash2 size={13} />
                </button>
              </>
            )}
          </div>
        </div>
      </article>
    );
  }

  const ledgerTrades = ledgerTarget?.code ? tradesByCode.get(ledgerTarget.code) ?? [] : [];
  const ledgerCard = ledgerTarget?.code ? watchCardByCode.get(ledgerTarget.code) : undefined;
  const ledgerSummary = ledgerTarget?.code
    ? getLivePosition(ledgerTarget.code, ledgerTarget.price ?? ledgerCard?.price ?? 0, derivePrevClose(ledgerCard))
    : null;

  return (
    <section className="radar-panel" ref={panelRef}>
      {/* 顶部标题与双模式刷新操作 */}
      <div className="radar-header">
        <div className="radar-header-title">
          <h1>{masterName} · 实战看板</h1>
          <p className="radar-subtitle">
            {report?.style_summary ||
              profile?.style_summary ||
              "3 分钟看懂大盘行动边界、管好 T+1 真实持仓剧本、宁缺毋滥聚焦高胜率新机会。"}
          </p>
        </div>
        <div className="radar-actions">
          {backgroundRunning && <span className="radar-pause-tag" role="status">后台更新中</span>}
          <button
            type="button"
            className="radar-btn ghost"
            onClick={() => setShowMetrics((v) => !v)}
          >
            <Gauge size={13} />
            耗时监控({apiMetrics.length})
          </button>
          {refreshing ? (
            <button
              type="button"
              className="radar-btn stop"
              onClick={() => streamAbortRef.current?.abort()}
            >
              <Square size={13} />
              停止等待
            </button>
          ) : (
            <>
              <div className="radar-tip-wrap">
                <button
                  type="button"
                  className="radar-btn secondary"
                  onClick={() => void triggerRefresh("fast")}
                >
                  <RefreshCw size={13} />
                  快刷盘面（0 Token）
                </button>
                <div className="radar-tooltip" role="tooltip">
                  <strong>快刷盘面 · 0 Token</strong>
                  <p>
                    后台采集行情、分时和连板天梯。如果已有更新正在运行，会共享该任务的结果。
                  </p>
                </div>
              </div>
              <div className="radar-tip-wrap">
                <button
                  type="button"
                  className="radar-btn primary"
                  onClick={() => void triggerRefresh("ai")}
                >
                  <Sparkles size={13} />
                  大师重评
                </button>
                <div className="radar-tooltip align-right" role="tooltip">
                  <strong>大师重评 · 复用有效行情快照</strong>
                  <p>
                    结合你的真实仓位、T+1 可用份额与当日操作，由「{masterName}」给出持仓剧本、行动红线与宁缺毋滥精选。
                  </p>

                </div>
              </div>
            </>
          )}
        </div>
      </div>

      {/* 时段节奏栏：支持自动识别 + 一键手动切换视角 + 要点折叠 */}
      <div className="radar-session-strip">
        <div className="radar-session-head">
          <div className="radar-session-title">
            <button
              type="button"
              className="radar-section-toggle compact"
              onClick={() => toggleSection("sessionTips")}
              aria-expanded={!collapsed.sessionTips}
              title={collapsed.sessionTips ? "展开看盘要点" : "收起看盘要点"}
            >
              <ChevronDown size={13} className={!collapsed.sessionTips ? "rotated" : ""} />
              <Clock size={14} />
              <strong>{activeSessionGuide.phase_label}</strong>
            </button>
            <span>{activeSessionGuide.headline}</span>
          </div>
          <div className="radar-session-tabs" role="tablist" aria-label="看盘时段视角">
            {SESSION_MODES.map((m) => (
              <button
                type="button"
                key={m.id}
                className={sessionMode === m.id ? "active" : ""}
                onClick={() => setSessionMode(m.id)}
              >
                {m.label}
              </button>
            ))}
          </div>
        </div>
        {!collapsed.sessionTips && (
          <div className="radar-session-tips">
            {activeSessionGuide.tips.map((tip, i) => (
              <span key={i}>
                <b>{i + 1}.</b> {tip}
              </span>
            ))}
          </div>
        )}
      </div>

      {/* 账户总资金、费率与双盈亏红绿灯条 */}
      <div className={`radar-account-bar ${liveAccount.overweight ? "overweight" : ""}`}>
        <div className="radar-account-capital">
          <Wallet size={15} />
          <span>账户总资产</span>
          {editingCapital ? (
            <div className="radar-capital-edit">
              <input
                type="number"
                min="0"
                step="100"
                placeholder="总资产(元)"
                value={capitalInput}
                onChange={(e) => setCapitalInput(e.target.value)}
                onKeyDown={(e) => {
                  if (e.key === "Enter") void handleSaveCapital();
                  if (e.key === "Escape") setEditingCapital(false);
                }}
                autoFocus
              />
              <label className="radar-fee-mini" title="双向佣金万分比（如 2.5 表示万分之 2.5）">
                佣万
                <input
                  type="number"
                  min="0"
                  step="0.1"
                  value={commWanInput}
                  onChange={(e) => setCommWanInput(e.target.value)}
                />
              </label>
              <label className="radar-fee-mini" title="单笔最低佣金（元，默认 5 元）">
                低
                <input
                  type="number"
                  min="0"
                  step="1"
                  value={minCommInput}
                  onChange={(e) => setMinCommInput(e.target.value)}
                />
                元
              </label>
              <label className="radar-fee-mini" title="卖出单边印花税千分比（A 股现行 0.5‰）">
                印千
                <input
                  type="number"
                  min="0"
                  step="0.1"
                  value={stampQianInput}
                  onChange={(e) => setStampQianInput(e.target.value)}
                />
              </label>
              <button
                type="button"
                className="radar-btn primary"
                disabled={capitalBusy}
                onClick={() => void handleSaveCapital()}
              >
                <Check size={12} />
                保存
              </button>
            </div>
          ) : (
            <button
              type="button"
              className="radar-capital-btn"
              title={`点击修改总资产与费率（当前：佣金万${(account.commission_rate * 10000).toFixed(1)}/最低${account.min_commission}元 · 印花税千${(account.stamp_duty_rate * 1000).toFixed(1)}）`}
              onClick={() => {
                setCapitalInput(account.total_capital > 0 ? String(account.total_capital) : "");
                setCommWanInput(String(Number((account.commission_rate * 10000).toFixed(2))));
                setMinCommInput(String(account.min_commission));
                setStampQianInput(String(Number((account.stamp_duty_rate * 1000).toFixed(2))));
                setEditingCapital(true);
              }}
            >
              <b>
                {account.total_capital > 0
                  ? fmtMoney(account.total_capital)
                  : "未设置（点击录入）"}
              </b>
              <Pencil size={11} />
            </button>
          )}
        </div>

        <div className="radar-account-stats">
          <div>
            <small>证券市值</small>
            <b>{fmtMoney(liveAccount.total_market_value)}</b>
          </div>
          <div>
            <small>总仓位 / 建议上限</small>
            <b className={liveAccount.overweight ? "warn-text" : ""}>
              {account.total_capital > 0 ? `${liveAccount.total_position_pct.toFixed(1)}%` : "--"}
              <small> / ≤{liveAccount.suggested_max_pct.toFixed(0)}%</small>
            </b>
          </div>
          <div>
            <small>今日盈亏</small>
            <b className={pctClass(liveAccount.total_today_pnl)}>
              {fmtPnL(liveAccount.total_today_pnl)}
            </b>
          </div>
          <div
            title={`券商同口径摊薄持仓盈亏 = 均价浮盈(${liveAccount.total_unrealized_pnl >= 0 ? "+" : ""}${liveAccount.total_unrealized_pnl.toFixed(2)}元) + 已实现(${liveAccount.total_realized_pnl >= 0 ? "+" : ""}${liveAccount.total_realized_pnl.toFixed(2)}元) - 累计税费(${liveAccount.total_fees.toFixed(2)}元)`}
          >
            <small>持仓盈亏(含税费)</small>
            <b className={pctClass(liveAccount.total_diluted_pnl)}>
              {fmtPnL(liveAccount.total_diluted_pnl)}
            </b>
          </div>
          <div>
            <small>估算可用现金</small>
            <b>{account.total_capital > 0 ? fmtMoney(liveAccount.available_cash) : "--"}</b>
          </div>
          {liveAccount.overweight && (
            <span className="radar-overweight-pill">
              <AlertTriangle size={12} />
              仓位超上限，优先做减法
            </span>
          )}
          {report?.account?.risk_flags && (
            <>
              {report.account.risk_flags.single_stock.status !== "ok" && (
                <span
                  className="radar-overweight-pill"
                  title={report.account.risk_flags.single_stock.reason || "单票集中度提醒"}
                >
                  <AlertTriangle size={12} />
                  {report.account.risk_flags.single_stock.status === "unavailable"
                    ? "单票集中度：缺价不可用"
                    : `单票重仓 ${report.account.risk_flags.single_stock.top_name || ""} ${report.account.risk_flags.single_stock.top_weight_pct.toFixed(1)}%`}
                </span>
              )}
              {report.account.risk_flags.single_sector.status !== "ok" && (
                <span
                  className="radar-overweight-pill"
                  title={report.account.risk_flags.single_sector.reason || "单板块集中度提醒"}
                >
                  <AlertTriangle size={12} />
                  {report.account.risk_flags.single_sector.status === "unavailable"
                    ? "板块集中度：分类/报价不全"
                    : `单板块集中 ${report.account.risk_flags.single_sector.top_name || ""} ${report.account.risk_flags.single_sector.top_weight_pct.toFixed(1)}%`}
                </span>
              )}
            </>
          )}
        </div>

        <button
          type="button"
          className="radar-btn secondary"
          onClick={() => setLedgerTarget({})}
        >
          <Plus size={13} />
          记一笔交易
        </button>
      </div>

      {/* 元信息与耗时状态条 */}
      <div className="radar-meta-bar">
        {report ? (
          <>
            <span className="radar-pill">{report.session_state}</span>
            <span>采集 {report.captured_at}</span>
            <span>
              总耗时 {(report.timing.total_ms / 1000).toFixed(2)}s（W1{" "}
              {report.timing.wave1_ms}ms · W2 {report.timing.wave2_ms}ms ·
              DuckDB {report.timing.duckdb_ms}ms
              {report.timing.ai_ms > 0 ? ` · AI ${report.timing.ai_ms}ms` : ""}）
            </span>
            <span>
              种子 {report.timing.seed_count} → 精选 {focusCards.length} / 观察池{" "}
              {report.timing.candidate_count} · 日K缓存 {report.timing.daily_cache_hits}
            </span>
          </>
        ) : (
          <span>
            {loadingLatest
              ? "正在加载最近快照…"
              : "尚未扫描今日盘面，点击右上角「快刷盘面」或「大师重评」立刻获取实时数据。"}
          </span>
        )}
      </div>

      <RadarExternal data={externalMarket} />

      {(backgroundNotice || deliveryStatus || dependencyStatus || recentSignals.length > 0) && (
        <div className="radar-notice info" role="status" style={{ flexWrap: "wrap", gap: "8px" }}>
          <Activity size={14} />
          <span>{[backgroundNotice, dependencyStatus, deliveryStatus].filter(Boolean).join(" · ") || "主动哨兵已就绪"}</span>
          {recentSignals.length > 0 && (
            <button
              type="button"
              className="radar-inline-action"
              onClick={() => setShowSignals((prev) => !prev)}
            >
              {showSignals ? "收起主动信号" : `主动信号（${recentSignals.length}）`}
            </button>
          )}
        </div>
      )}

      {showSignals && recentSignals.length > 0 && (
        <div className="radar-notice info" style={{ flexDirection: "column", alignItems: "stretch", gap: "6px" }}>
          {recentSignals.slice(0, 8).map((sig) => (
            <div key={sig.id} style={{ display: "flex", justifyContent: "space-between", gap: "12px", fontSize: "12px" }}>
              <span>
                <strong>[{sig.priority} · {sig.action}]</strong> {sig.title} — {sig.summary}
                {sig.guard_status && sig.guard_status !== "passed" && sig.guard_reason ? `（护栏：${sig.guard_reason}）` : ""}
              </span>
              {sig.created_ns ? (
                <span style={{ opacity: 0.7, whiteSpace: "nowrap" }}>
                  {new Date(sig.created_ns / 1e6).toLocaleString("zh-CN", {
                    timeZone: "Asia/Shanghai",
                    month: "2-digit",
                    day: "2-digit",
                    hour: "2-digit",
                    minute: "2-digit",
                  })}
                </span>
              ) : null}
            </div>
          ))}
        </div>
      )}

      {missingFocus && (
        <div className="radar-notice info">
          <Activity size={14} />
          <span>
            {missingFocus.name
              ? `${missingFocus.name}（${missingFocus.code}）`
              : missingFocus.code}{" "}
            目前不在本轮候选池或自选列表中。
          </span>
          <button
            type="button"
            className="radar-inline-action"
            disabled={watchBusy}
            onClick={() => void handleAddWatchlist(missingFocus.code)}
          >
            <Plus size={12} />
            加入自选跟踪
          </button>
        </div>
      )}

      {(statusText || errorText) && (
        <div className={`radar-notice ${errorText ? "error" : "info"}`}>
          <Activity size={14} />
          <span>{errorText || statusText}</span>
          {refreshing && (
            <small>{refreshMode === "ai" ? "两阶段渐进加载" : "纯 Go 并发快刷"}</small>
          )}
        </div>
      )}

      {showMetrics && (
        <div className="radar-metrics-drawer">
          <div className="radar-drawer-head">
            <strong>第三方行情与推理接口实时耗时统计</strong>
            <small>用于盘中分析慢源、失败率与缓存命中率</small>
          </div>
          {apiMetrics.length === 0 ? (
            <small>暂无接口调用记录，刷新一次看板后即可查看。</small>
          ) : (
            <div className="radar-metrics-table-wrap">
              <table className="radar-metrics-table">
                <thead>
                  <tr>
                    <th>服务商</th>
                    <th>接口口径</th>
                    <th>调用</th>
                    <th>失败</th>
                    <th>缓存命中</th>
                    <th>均值</th>
                    <th>P95</th>
                    <th>最大</th>
                    <th>最近时间</th>
                  </tr>
                </thead>
                <tbody>
                  {apiMetrics.map((m) => (
                    <tr key={`${m.provider}-${m.endpoint}`}>
                      <td>{m.provider}</td>
                      <td>{m.endpoint}</td>
                      <td>{m.calls}</td>
                      <td className={m.failures > 0 ? "down" : ""}>{m.failures}</td>
                      <td>{m.cache_hits}</td>
                      <td>{m.avg_ms.toFixed(0)}ms</td>
                      <td>{m.p95_ms.toFixed(0)}ms</td>
                      <td>{m.max_ms.toFixed(0)}ms</td>
                      <td>{m.last_at}</td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          )}
        </div>
      )}

      {/* 一、大盘指数 + 情绪温度计 + 大师大白话定调与行动红线 */}
      {report && (
        <div className="radar-overview-grid">
          <div className="radar-overview-left">
            <div className="radar-index-grid">
              {report.indices.map((idx) => (
                <div className="radar-index-card" key={idx.code}>
                  <div className="radar-index-head">
                    <span>{idx.name}</span>
                    <small>{idx.amount_yi.toFixed(0)}亿</small>
                  </div>
                  <div className={`radar-index-val ${pctClass(idx.pct_chg)}`}>
                    <strong>{idx.price.toFixed(2)}</strong>
                    <span>{fmtSigned(idx.pct_chg)}</span>
                  </div>
                </div>
              ))}
            </div>
            {report.breadth && (
              <div className="radar-breadth-bar">
                <div>
                  <small>两市成交</small>
                  <b>{report.breadth.total_amount_yi.toFixed(0)}亿</b>
                </div>
                <div>
                  <small>涨停</small>
                  <b className="up">{report.breadth.limit_up_count}家</b>
                </div>
                <div>
                  <small>炸板 / 率</small>
                  <b>
                    {report.breadth.broken_board_count}家(
                    {report.breadth.broken_rate_pct.toFixed(0)}%)
                  </b>
                </div>
                <div>
                  <small>跌停</small>
                  <b className="down">{report.breadth.limit_down_count}家</b>
                </div>
                <div>
                  <small>连板高度</small>
                  <b className="up">{report.breadth.max_consecutive}板</b>
                </div>
              </div>
            )}
          </div>

          {report.market_view && (
            <div className="radar-view-banner">
              <div className="radar-view-head">
                <span className="radar-cycle-badge">
                  {report.market_view.cycle_stage}
                </span>
                <strong>{report.market_view.stance}</strong>
                <small>
                  {report.market_view.fallback
                    ? "快刷客观定调"
                    : `${masterName} · 思想研判${report.market_view.evaluated_at ? ` (${report.market_view.evaluated_at.slice(11, 19)})` : ""}`}
                </small>
              </div>
              {report.market_view.action_boundary && (
                <p className="radar-action-boundary">
                  <b>今日红线：</b>
                  {report.market_view.action_boundary}
                </p>
              )}
              <p>{report.market_view.summary}</p>
              {report.market_view.mainline_note && (
                <p className="radar-view-mainline">
                  主线：{report.market_view.mainline_note}
                </p>
              )}
            </div>
          )}
        </div>
      )}

      {/* 紧凑连板天梯带（支持一键折叠） */}
      {report?.ladder && report.ladder.tiers.length > 0 && (
        <div className="radar-ladder-box">
          <div className="radar-ladder-head">
            <button
              type="button"
              className="radar-section-toggle"
              onClick={() => toggleSection("ladder")}
              aria-expanded={!collapsed.ladder}
            >
              <ChevronDown size={14} className={!collapsed.ladder ? "rotated" : ""} />
              <Flame size={14} />
              <strong>
                连板天梯（{report.ladder.trade_date} · 最高 {report.ladder.max_board} 板）
              </strong>
            </button>
            {report.ladder.recent_height && report.ladder.recent_height.length > 0 && (
              <div className="radar-ladder-trend" title="近 10 个交易日最高连板高度变化">
                <small>近{report.ladder.recent_height.length}日高度</small>
                <div className="radar-height-bars">
                  {report.ladder.recent_height.map((pt) => (
                    <span
                      key={pt.date}
                      title={`${pt.date}：最高 ${pt.max_board} 板（2板+共 ${pt.high_count} 只）`}
                    >
                      <i
                        style={{
                          height: `${Math.max(20, Math.min(100, pt.max_board * 12))}%`,
                        }}
                      />
                      <em>{pt.max_board}</em>
                    </span>
                  ))}
                </div>
              </div>
            )}
          </div>
          {!collapsed.ladder && (
            <div className="radar-ladder-tiers">
              {report.ladder.tiers.map((tier) => (
                <div className="radar-ladder-row" key={tier.board_num}>
                  <span className="radar-tier-badge">
                    {tier.label}
                    <small>{tier.count}</small>
                  </span>
                  <div className="radar-tier-stocks">
                    {tier.stocks.slice(0, 10).map((st) => (
                      <span className="radar-tier-stock" key={st.code}>
                        {st.name}
                      </span>
                    ))}
                    {tier.stocks.length > 10 && (
                      <small className="radar-tier-more">+{tier.stocks.length - 10}只</small>
                    )}
                  </div>
                </div>
              ))}
            </div>
          )}
        </div>
      )}

      {/* 主线题材与行业强弱带（支持一键折叠） */}
      {report && report.hot_sectors.length > 0 && (
        <div className="radar-section">
          <div className="radar-section-head">
            <button
              type="button"
              className="radar-section-toggle"
              onClick={() => toggleSection("sectors")}
              aria-expanded={!collapsed.sectors}
            >
              <ChevronDown size={15} className={!collapsed.sectors ? "rotated" : ""} />
              <Flame size={15} />
              <span>主线题材与行业强弱榜（{report.hot_sectors.length}）</span>
            </button>
            <small>自动聚合当日涨停原因主线与同花顺标准行业</small>
          </div>
          {!collapsed.sectors && (
            <div className="radar-sector-list">
              {report.hot_sectors.map((sec) => (
                <div className="radar-sector-chip" key={`${sec.kind}-${sec.code}`}>
                  <div className="radar-sector-top">
                    <strong>{sec.name}</strong>
                    <span className={pctClass(sec.pct_chg)}>
                      {fmtSigned(sec.pct_chg)}
                    </span>
                  </div>
                  <div className="radar-sector-sub">
                    <span>涨停{sec.limit_up_count}</span>
                    {sec.leader_name && <span>{sec.leader_name}</span>}
                  </div>
                </div>
              ))}
            </div>
          )}
        </div>
      )}

      {/* 二、我的持仓与自选跟踪区（支持折叠） */}
      <div className="radar-section">
        <div className="radar-section-head">
          <button
            type="button"
            className="radar-section-toggle"
            onClick={() => toggleSection("watchlist")}
            aria-expanded={!collapsed.watchlist}
          >
            <ChevronDown size={15} className={!collapsed.watchlist ? "rotated" : ""} />
            <Star size={15} />
            <span>我的持仓与自选跟踪（{watchlist.length}）</span>
          </button>
          <small>
            点每只票右下角「+ 记一笔 / 流水」录入精确到秒的买卖单，分时图自动打点并核算 T+1 可用仓位
          </small>
        </div>

        {!collapsed.watchlist && (
          <>
            <div className="radar-watch-form">
          <input
            value={watchQuery}
            placeholder="输入 6 位代码、名称或俗称（如 300059 / 东财 / 宁王）"
            onChange={(e) => setWatchQuery(e.target.value)}
            onKeyDown={(e) => {
              if (e.key === "Enter") {
                e.preventDefault();
                void handleAddWatchlist();
              }
            }}
          />
          <select
            aria-label="跟踪状态"
            value={watchStatus}
            onChange={(e) =>
              setWatchStatus(e.target.value === "holding" ? "holding" : "watching")
            }
          >
            <option value="watching">观察中</option>
            <option value="holding">已持仓</option>
          </select>
          {watchStatus === "holding" && (
            <input
              className="radar-cost-input"
              type="number"
              step="0.01"
              min="0"
              placeholder="成本价(可选)"
              value={watchCost}
              onChange={(e) => setWatchCost(e.target.value)}
            />
          )}
          <input
            className="radar-note-input"
            placeholder="关注或入场逻辑备注（可选）"
            value={watchNote}
            onChange={(e) => setWatchNote(e.target.value)}
            onKeyDown={(e) => {
              if (e.key === "Enter") {
                e.preventDefault();
                void handleAddWatchlist();
              }
            }}
          />
          <button
            type="button"
            className="radar-btn secondary"
            disabled={watchBusy || !watchQuery.trim()}
            onClick={() => void handleAddWatchlist()}
          >
            <Plus size={13} />
            加入跟踪
          </button>
        </div>

        {watchlist.length === 0 ? (
          <p className="radar-empty-tip">
            还没有自选或持仓股。上方直接添加观察标的，或点顶部「+ 记一笔交易」录入真实持仓即可启用 T+1 剧本盯盘。
          </p>
        ) : (
          <div className="radar-card-grid holding-grid">
            {sortedWatchlist.map((w) => {
              const card = watchCardByCode.get(w.code);
              if (card) {
                return renderStockCard(card, { watchRec: w, variant: "holding" });
              }
              const linked = linkedSessions[w.code];
              const pos = getLivePosition(w.code, 0, 0);
              const tCount = (tradesByCode.get(w.code) ?? []).length;
              return (
                <article
                  className={`radar-card compact ${highlightedCode === w.code ? "focused" : ""}`}
                  data-stock-code={w.code}
                  key={`raw-w-${w.code}`}
                >
                  <div className="radar-card-top">
                    <div className="radar-stock-id">
                      <strong>{w.name}</strong>
                      <span className="radar-code">{w.code}</span>
                      <ThreeDayBadge badge={poolBadges[w.code]} />
                      <span
                        className={`radar-chip ${w.status === "holding" || (pos?.total_lots ?? 0) > 0 ? "holding" : "watching"}`}
                      >
                        {w.status === "holding" || (pos?.total_lots ?? 0) > 0 ? "持仓" : "观察"}
                      </span>
                    </div>
                    <div className="radar-watch-actions">
                      <button
                        type="button"
                        className={`radar-ask-btn ${linked ? "linked" : ""}`}
                        onClick={() =>
                          onDiscussStock({
                            code: w.code,
                            name: w.name,
                            handoverNote: "",
                            capturedAt: "",
                            defaultQuestion: `帮我看看 ${w.name}（${w.code}）当前盘面走势如何？按你的思路怎么看？`,
                          })
                        }
                      >
                        {linked ? `继续聊·${linked.turns}轮` : "问大师"}
                      </button>
                      <button
                        type="button"
                        className="radar-trade-trigger"
                        onClick={() => setLedgerTarget({ code: w.code, name: w.name })}
                      >
                        <ReceiptText size={12} />
                        {tCount > 0 ? `流水(${tCount})` : "+ 记一笔"}
                      </button>
                      <button
                        type="button"
                        aria-label="移除自选"
                        disabled={watchBusy}
                        onClick={() => void removeWatchlist(w.code)}
                      >
                        <Trash2 size={13} />
                      </button>
                    </div>
                  </div>
                  {pos && pos.total_lots > 0 && (
                    <small>
                      持仓 {pos.total_lots}手（可用 {pos.available_lots}手 / 锁 {pos.locked_lots}手）· 均价 {pos.avg_cost.toFixed(2)}
                    </small>
                  )}
                  <small>
                    {w.entry_note ? `注：${w.entry_note} · ` : ""}
                    点右上角「快刷盘面」获取实时行情、分时图与评分
                  </small>
                </article>
              );
            })}
          </div>
        )}
          </>
        )}
      </div>

      {/* 三、今日精选新机会（0~3 只 · 宁缺毋滥，绝不硬推荐，支持折叠） */}
      <div className="radar-section">
        <div className="radar-section-head radar-focus-heading">
          <button
            type="button"
            className="radar-section-toggle"
            onClick={() => toggleSection("focus")}
            aria-expanded={!collapsed.focus}
          >
            <ChevronDown size={15} className={!collapsed.focus ? "rotated" : ""} />
            <Target size={15} />
            <span>
              {masterName} · 今日精选新机会（{focusCards.length}）
            </span>
          </button>
          <div className="radar-tip-wrap radar-focus-help">
            <button type="button" className="radar-focus-rules" aria-describedby={focusRulesId}>
              <CircleHelp size={13} aria-hidden="true" />
              入选规则
            </button>
            {/* 门槛对应 internal/radar/decision.go 中的 SelectFocusCandidates。 */}
            <div id={focusRulesId} className="radar-tooltip radar-focus-tooltip" role="tooltip">
              <strong>哪些票会进入今日精选？</strong>
              <p><b>市场过滤</b> · 退潮、冰点或大师判定观望时，精选为 0 只。跌停达到 20 家，或涨停只有 1～24 家且炸板率达到 35%，也会暂停精选。</p>
              <p><b>个股过滤</b> · 从客观观察池中筛选，剔除有监管预警的票。有分时数据时，炸板或较日内高点回撤达到 4.5% 的票也会剔除。</p>
              <p><b>纯客观门槛</b> · 综合分至少 68 分；有分时时，最新价低于分时均价的幅度须在 0.5% 以内。</p>
              <p><b>大师研判门槛</b> · 综合分至少 64 分，且获评「重点观察」。快刷沿用当日大师研判时也适用此门槛。</p>
              <small>达标后按综合分从高到低排序，最多取 3 只。</small>
            </div>
          </div>
        </div>

        {!collapsed.focus && (
          <>
            {!report ? (
              <p className="radar-empty-tip">
                点击右上角「快刷盘面（0 Token）」或「大师重评」，系统会按「{masterName}」体系筛选今日高胜率焦点。
              </p>
            ) : report.market_view?.no_buy_mode || focusCards.length === 0 ? (
              <div className="radar-nobuy-banner">
                <div className="radar-nobuy-head">
                  <ShieldAlert size={18} />
                  <strong>今日暂不推荐新股 · 宁缺毋滥</strong>
                </div>
                <p>
                  {report.market_view?.no_buy_reason ||
                    "当前盘面暂无同时满足主线共振、分时承接健康且无监管风险的高胜率标的；按体系管住手即是防守，重心放回现有持仓剧本。"}
                </p>
              </div>
            ) : (
              <div className={`radar-focus-grid cols-${Math.min(3, focusCards.length)}`}>
                {focusCards.map((c) => renderStockCard(c, { variant: "focus" }))}
              </div>
            )}

            {/* 今日高危避坑警示条 */}
            {report?.market_view?.avoid_warnings &&
              report.market_view.avoid_warnings.length > 0 && (
                <div className="radar-avoid-box">
                  <strong>
                    <AlertTriangle size={14} />
                    今日盘面避坑警示
                  </strong>
                  <ul>
                    {report.market_view.avoid_warnings.map((w, i) => (
                      <li key={i}>{w}</li>
                    ))}
                  </ul>
                </div>
              )}
          </>
        )}
      </div>

      {/* 四、更多客观观察池（默认展开，支持手动折叠） */}
      {report && (
        <div className="radar-section">
          <div className="radar-section-head">
            <button
              type="button"
              className="radar-section-toggle"
              onClick={() => toggleSection("pool")}
              aria-expanded={!collapsed.pool}
            >
              <ChevronDown size={15} className={!collapsed.pool ? "rotated" : ""} />
              <span>更多客观观察池（{report.candidates.length}）</span>
            </button>
            <small>
              由 masters/{masterId}/radar.json 动态打分生成，支持按赛道筛选或点击标题折叠
            </small>
          </div>

          {!collapsed.pool && (
            <>
              {tracks.length > 0 && (
                <div className="radar-track-tabs">
                  <button
                    type="button"
                    className={activeTrack === "all" ? "active" : ""}
                    onClick={() => setActiveTrack("all")}
                  >
                    全部观察 <small>{report.candidates.length}</small>
                  </button>
                  {tracks.map((tr) => (
                    <button
                      type="button"
                      key={tr.id}
                      className={activeTrack === tr.id ? "active" : ""}
                      title={tr.description}
                      onClick={() => setActiveTrack(tr.id)}
                    >
                      {tr.name} <small>{tr.count}</small>
                    </button>
                  ))}
                </div>
              )}

              {filteredCandidates.length === 0 ? (
                <p className="radar-empty-tip">当前赛道暂无候选标的。</p>
              ) : (
                <div className="radar-pool-table-wrap">
                  <table className="radar-pool-table">
                    <thead>
                      <tr>
                        <th>股票 / 板块</th>
                        <th>评分</th>
                        <th>现价 / 涨跌</th>
                        <th>换手 / 量比 / 预估额</th>
                        <th>分时</th>
                        <th>异动 / 结论</th>
                        <th>操作</th>
                      </tr>
                    </thead>
                    <tbody>
                      {filteredCandidates.map((c) => {
                        const linked = linkedSessions[c.code];
                        const isFocused = highlightedCode === c.code;
                        return (
                          <tr
                            key={`pool-row-${c.code}`}
                            data-stock-code={c.code}
                            className={isFocused ? "focused" : ""}
                            onClick={() => setDetailCode(c.code)}
                          >
                            <td>
                              <div className="radar-tbl-stock">
                                <strong>{c.name}</strong>
                                <span className="radar-code">{c.code}</span>
                                <ThreeDayBadge badge={c.three_day_pool} />
                                {c.sector_name && (
                                  <span className="radar-chip">{c.sector_name}</span>
                                )}
                                {c.monitor && (
                                  <span className="radar-chip monitor-warn">
                                    {c.monitor.label}
                                  </span>
                                )}
                              </div>
                              <div className="radar-tbl-sub">
                                <span className="radar-mini-tag track">{c.track_name}</span>
                                {(c.tags ?? []).slice(0, 2).map((t) => (
                                  <span className="radar-mini-tag" key={t}>
                                    {t}
                                  </span>
                                ))}
                              </div>
                            </td>
                            <td>
                              <span className="radar-score-pill">{c.score.toFixed(1)}</span>
                            </td>
                            <td>
                              <div className={`radar-tbl-price ${pctClass(c.pct_chg)}`}>
                                <b>{c.price > 0 ? c.price.toFixed(2) : "--"}</b>
                                <span>{fmtSigned(c.pct_chg)}</span>
                              </div>
                            </td>
                            <td>
                              <div className="radar-tbl-metrics">
                                <span>
                                  换 {c.turnover.toFixed(1)}% · 量 {c.est_vol_ratio_5d.toFixed(1)}x
                                </span>
                                <small>
                                  额 {c.amount_yi.toFixed(1)}/{c.est_daily_amt_yi.toFixed(1)}亿 · 5日{" "}
                                  {fmtSigned(c.five_day_pct_chg)}
                                </small>
                              </div>
                            </td>
                            <td>
                              {(c.sparkline?.length ?? 0) >= 2 ? (
                                <MiniIntradayChart
                                  points={c.sparkline}
                                  prevClose={c.prev_close}
                                  pctChg={c.pct_chg}
                                  tradeDate={c.intraday?.trade_date}
                                  source={c.intraday?.source}
                                  intervalMinutes={c.intraday?.interval_minutes}
                                  variant="inline"
                                />
                              ) : (
                                <small className="radar-muted">--</small>
                              )}
                            </td>
                            <td>
                              <div className="radar-tbl-note">
                                {c.verdict && (
                                  <span className={`radar-verdict-badge mini ${verdictTone(c.verdict.verdict)}`}>
                                    {c.verdict.verdict_label}
                                  </span>
                                )}
                                <span
                                  className="radar-tbl-summary"
                                  title={c.verdict?.thesis || c.anomaly?.content || c.intraday?.summary || ""}
                                >
                                  {c.verdict?.thesis ||
                                    c.anomaly?.content ||
                                    c.intraday?.summary ||
                                    "点击查看完整因子与详情"}
                                </span>
                              </div>
                            </td>
                            <td onClick={(e) => e.stopPropagation()}>
                              <div className="radar-tbl-ops">
                                <button
                                  type="button"
                                  className="radar-tbl-detail-btn"
                                  onClick={() => setDetailCode(c.code)}
                                >
                                  详情
                                </button>
                                <button
                                  type="button"
                                  className="radar-trade-trigger"
                                  onClick={() =>
                                    setLedgerTarget({ code: c.code, name: c.name, price: c.price })
                                  }
                                >
                                  +记
                                </button>
                                <button
                                  type="button"
                                  className={`radar-ask-btn ${linked ? "linked" : ""}`}
                                  onClick={() =>
                                    onDiscussStock({
                                      code: c.code,
                                      name: c.name,
                                      handoverNote: buildStockHandover(c, report, null),
                                      capturedAt: report?.captured_at || "",
                                      defaultQuestion: `按你的体系帮我深拆一下 ${c.name}（${c.code}）当前这份盘面，值不值得出手、确认条件和放弃条件是什么？`,
                                    })
                                  }
                                >
                                  {linked ? `聊·${linked.turns}` : "问大师"}
                                </button>
                              </div>
                            </td>
                          </tr>
                        );
                      })}
                    </tbody>
                  </table>
                </div>
              )}
            </>
          )}
        </div>
      )}

      {report?.missing && report.missing.length > 0 && (
        <p className="radar-disclaimer">
          本轮部分辅助源暂未响应已自动降级：{report.missing.join("、")}
        </p>
      )}
      <p className="radar-disclaimer">
        {report?.disclaimer ||
          "看板基于公开实时行情与大师思想模型做客观筛选与实战推演，仅供学习与个人复盘参考，不构成任何投资建议，买卖操作请自主决策。"}
      </p>

      {(() => {
        if (!detailCode) return null;
        const dc =
          watchCardByCode.get(detailCode) ??
          (report?.candidates ?? []).find((c) => c.code === detailCode);
        if (!dc) return null;
        const dPos = dc.is_watchlist
          ? getLivePosition(dc.code, dc.price, derivePrevClose(dc), dc.position)
          : null;
        const dHolding = dPos !== null ? dPos.total_shares > 0 : dc.watch_status === "holding";
        const dLinked = linkedSessions[dc.code];
        const dTradeCount = (tradesByCode.get(dc.code) ?? []).length;
        return (
          <div className="radar-drawer-backdrop" onClick={() => setDetailCode("")}>
            <aside
              className="radar-detail-drawer"
              role="dialog"
              aria-label={`${dc.name} 完整拆解`}
              onClick={(e) => e.stopPropagation()}
            >
              <div className="radar-drawer-top">
                <div>
                  <div className="radar-stock-id">
                    <h3>{dc.name}</h3>
                    <span className="radar-code">{dc.code}</span>
                    <ThreeDayBadge badge={dc.three_day_pool} />
                    {dc.sector_name && <span className="radar-chip">{dc.sector_name}</span>}
                    <span className="radar-score-pill">{dc.score.toFixed(1)}分</span>
                  </div>
                  <div className={`radar-drawer-price ${pctClass(dc.pct_chg)}`}>
                    <b>{dc.price > 0 ? dc.price.toFixed(2) : "--"}</b>
                    <span>{fmtSigned(dc.pct_chg)}</span>
                    <small>
                      开 {formatOpenChange(dc)} · 换 {dc.turnover.toFixed(1)}% · 量{" "}
                      {dc.est_vol_ratio_5d.toFixed(2)}x · 额 {dc.amount_yi.toFixed(1)}亿
                    </small>
                  </div>
                </div>
                <button
                  type="button"
                  className="radar-icon-btn"
                  aria-label="关闭详情"
                  onClick={() => setDetailCode("")}
                >
                  ✕
                </button>
              </div>

              <div className="radar-drawer-actions">
                <RadarQuoteRefresh key={dc.code} code={dc.code} />
                <button
                  type="button"
                  className="radar-btn secondary"
                  onClick={() =>
                    setLedgerTarget({ code: dc.code, name: dc.name, price: dc.price })
                  }
                >
                  <ReceiptText size={13} />
                  {dTradeCount > 0 ? `交易流水 (${dTradeCount})` : "+ 记一笔交易"}
                </button>
                <button
                  type="button"
                  className="radar-btn primary"
                  onClick={() => {
                    setDetailCode("");
                    onDiscussStock({
                      code: dc.code,
                      name: dc.name,
                      handoverNote: buildStockHandover(dc, report, dPos),
                      capturedAt: report?.captured_at || "",
                      defaultQuestion: dHolding
                        ? `我目前持有 ${dc.name}（${dc.code}），请结合我的真实仓位、T+1 可用份额和最新盘面，帮我细化接下来的持有/减仓/防守应对方案。`
                        : `按你的体系帮我深拆一下 ${dc.name}（${dc.code}）当前这份盘面，值不值得出手、确认条件和放弃条件是什么？`,
                    });
                  }}
                >
                  <MessageSquare size={13} />
                  {dLinked ? `继续聊 · ${dLinked.turns}轮` : "问大师深聊"}
                </button>
              </div>

              {dPos && dPos.total_shares > 0 && (
                <div className="radar-pos-strip">
                  <div className="radar-pos-main">
                    <span>
                      持仓 <b>{dPos.total_lots}手</b>
                      {dPos.position_pct > 0 && (
                        <small>（占总仓 {dPos.position_pct.toFixed(1)}%）</small>
                      )}
                    </span>
                    <span className="radar-t1-badges">
                      <i className="avail">可用 {dPos.available_lots}手</i>
                      {dPos.locked_lots > 0 && (
                        <i className="locked">今锁 {dPos.locked_lots}手</i>
                      )}
                    </span>
                  </div>
                  <div className="radar-pos-sub">
                    <span>
                      均价 <b>{dPos.avg_cost.toFixed(2)}</b> · 含费摊薄{" "}
                      <b>{dPos.diluted_cost.toFixed(2)}</b>
                    </span>
                    <span className={pctClass(dPos.total_pnl)}>
                      盈亏 {fmtPnL(dPos.total_pnl)} ({fmtSigned(dPos.total_pnl_pct)})
                    </span>
                    <span className={pctClass(dPos.today_pnl)}>
                      今日 {fmtPnL(dPos.today_pnl)}
                    </span>
                  </div>
                </div>
              )}

              {(dc.sparkline?.length ?? 0) >= 2 && (
                <div className="radar-drawer-block">
                  <h4>分时与均价线</h4>
                  <MiniIntradayChart
                    points={dc.sparkline}
                    prevClose={dc.prev_close}
                    pctChg={dc.pct_chg}
                    tradeDate={dc.intraday?.trade_date}
                    source={dc.intraday?.source}
                    intervalMinutes={dc.intraday?.interval_minutes}
                    todayTrades={dPos?.today_trades}
                    variant="drawer"
                  />
                  {dc.intraday?.summary && (
                    <p className="radar-drawer-text">{dc.intraday.summary}</p>
                  )}
                </div>
              )}

              {dc.verdict ? (
                <div className="radar-drawer-block">
                  <h4>
                    {masterName} · 实战剧本与研判
                    <span className={`radar-verdict-badge mini ${verdictTone(dc.verdict.verdict)}`}>
                      {dc.verdict.verdict_label}
                    </span>
                  </h4>
                  <p className="radar-drawer-text">{dc.verdict.thesis}</p>
                  <div className="radar-drawer-kv">
                    <div>
                      <small>{dHolding ? "继续持有条件" : "可出手条件"}</small>
                      <p>{dc.verdict.confirm_signal}</p>
                    </div>
                    {dHolding && dc.verdict.trim_signal && (
                      <div>
                        <small>减仓 / 做T 提示（T+1）</small>
                        <p>{dc.verdict.trim_signal}</p>
                      </div>
                    )}
                    <div>
                      <small>{dHolding ? "防守止损红线" : "直接放弃条件"}</small>
                      <p>{dc.verdict.invalid_signal}</p>
                    </div>
                    {dc.verdict.risk_note && (
                      <div>
                        <small>核心风险</small>
                        <p className="warn">{dc.verdict.risk_note}</p>
                      </div>
                    )}
                  </div>
                </div>
              ) : (
                <div className="radar-drawer-block">
                  <h4>{masterName} · 实战剧本</h4>
                  <p className="radar-drawer-muted">
                    当前为「快刷盘面」客观数据，点击顶部「大师重评」后将在此生成针对该股的专属实战剧本与应对条件。
                  </p>
                </div>
              )}

              {dc.anomaly?.content && (
                <div className="radar-drawer-block">
                  <h4>当日异动原因全文（{dc.anomaly.tag_name || "同花顺解读"}）</h4>
                  <p className="radar-drawer-text">{dc.anomaly.content}</p>
                </div>
              )}

              {dc.factors && dc.factors.length > 0 && (
                <div className="radar-drawer-block">
                  <h4>多维原子因子拆解（{dc.factors.length} 项）</h4>
                  <div className="radar-factors-grid">
                    {dc.factors.map((f) => (
                      <div className="radar-factor-item" key={f.key}>
                        <div className="radar-factor-head">
                          <span>
                            {f.label} <small>({Math.round(f.weight * 100)}%)</small>
                          </span>
                          <b>{f.score.toFixed(0)}</b>
                        </div>
                        <div className="radar-factor-bar">
                          <i style={{ width: `${Math.max(4, Math.min(100, f.score))}%` }} />
                        </div>
                        <small>{f.detail}</small>
                      </div>
                    ))}
                  </div>
                </div>
              )}
            </aside>
          </div>
        );
      })()}

      {ledgerTarget && (
        <TradeLedgerModal
          code={ledgerTarget.code}
          name={ledgerTarget.name}
          currentPrice={ledgerTarget.price}
          feeConfig={account}
          trades={ledgerTrades}
          summary={ledgerSummary}
          onClose={() => setLedgerTarget(null)}
          onAddTrade={handleAddTrade}
          onUpdateTrade={handleUpdateTrade}
          onDeleteTrade={handleDeleteTrade}
        />
      )}
    </section>
  );
}
