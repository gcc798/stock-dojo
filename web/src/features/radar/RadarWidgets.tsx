import { useState } from "react";
import { Check, Pencil, Plus, Trash2, X } from "lucide-react";

/** 抽样分时点（供轻量 SVG 迷你分时图渲染）。 */
export type SparkPoint = {
  m: string;
  p: number;
  v?: number;
  c: number;
};

/** 账户总资金与交易费率配置（佣金默认万2.5、最低5元，卖出印花税默认千0.5）。 */
export type AccountFeeConfig = {
  total_capital: number;
  commission_rate: number;
  min_commission: number;
  stamp_duty_rate: number;
};

export const DEFAULT_ACCOUNT_CONFIG: AccountFeeConfig = {
  total_capital: 0,
  commission_rate: 0.00025,
  min_commission: 5,
  stamp_duty_rate: 0.0005,
};

/** 持仓逐笔买卖成交流水记录（含单笔税费）。 */
export type PositionTrade = {
  id: string;
  code: string;
  name: string;
  side: "buy" | "sell" | string;
  lots: number;
  shares: number;
  price: number;
  amount: number;
  fee?: number;
  trade_time: string;
  trade_date: string;
  is_initial?: boolean;
  tag?: string;
  note?: string;
};

/** 单只股票基于全部逐笔流水核算出的实时 T+1 仓位、双成本、今日盈亏与券商同口径持仓盈亏。 */
export type PositionSummary = {
  code: string;
  total_lots: number;
  total_shares: number;
  available_lots: number;
  locked_lots: number;
  avg_cost: number;
  diluted_cost: number;
  cost_amount: number;
  net_invested: number;
  market_value: number;
  position_pct: number;
  unrealized_pnl: number;
  unrealized_pct: number;
  realized_pnl: number;
  total_fees: number;
  total_pnl: number;
  total_pnl_pct: number;
  today_pnl: number;
  trade_count: number;
  today_trades?: PositionTrade[];
};

const QUICK_TAGS = ["低吸", "试错", "半路", "打板", "做T", "止盈", "止损", "期初"];

/** 返回当前本地时间的 YYYY-MM-DD HH:MM:SS 字符串，作为流水默认成交时间。 */
export function nowDateTimeString(): string {
  const d = new Date();
  const pad = (n: number) => String(n).padStart(2, "0");
  return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())} ${pad(d.getHours())}:${pad(d.getMinutes())}:${pad(d.getSeconds())}`;
}

/** 按账户默认费率估算单笔成交费用：双向佣金（含最低起步）+ 卖出单边印花税。 */
export function estimateTradeFeeClient(
  side: string,
  amount: number,
  cfg: AccountFeeConfig,
): number {
  if (!Number.isFinite(amount) || amount <= 0) return 0;
  const commRate = cfg.commission_rate > 0 ? cfg.commission_rate : 0.00025;
  const minComm = cfg.min_commission >= 0 ? cfg.min_commission : 5;
  const stampRate = cfg.stamp_duty_rate >= 0 ? cfg.stamp_duty_rate : 0.0005;
  const comm = Math.round(Math.max(minComm, amount * commRate) * 100) / 100;
  const stamp = side === "sell" ? Math.round(amount * stampRate * 100) / 100 : 0;
  return Math.round((comm + stamp) * 100) / 100;
}

/** 在前端同步回放单股流水，精确计算 T+1 仓位、今日盈亏与含税费券商同口径摊薄盈亏。 */
export function computePositionClient(
  code: string,
  trades: PositionTrade[],
  tradeDate: string,
  currentPrice: number,
  prevClose: number,
  cfg: AccountFeeConfig,
): PositionSummary | null {
  if (!trades.length) return null;
  const ordered = [...trades].sort((a, b) => a.trade_time.localeCompare(b.trade_time));
  let priorAvail = 0;
  let todayBuy = 0;
  let priorCloseShares = 0;
  let avgCost = 0;
  let realized = 0;
  let totalBuyAmt = 0;
  let totalSellAmt = 0;
  let totalFees = 0;
  let todayDeltaPnL = 0;
  const todayTrades: PositionTrade[] = [];

  for (const tr of ordered) {
    const shares = tr.shares > 0 ? tr.shares : tr.lots * 100;
    if (shares <= 0 || tr.price <= 0) continue;
    const amt = tr.amount > 0 ? tr.amount : shares * tr.price;
    const fee =
      typeof tr.fee === "number" && tr.fee > 0
        ? tr.fee
        : estimateTradeFeeClient(tr.side, amt, cfg);
    totalFees += fee;

    const tDate = tr.trade_date || tr.trade_time.slice(0, 10);
    const isToday = Boolean(tradeDate) && tDate === tradeDate && !tr.is_initial;
    if (isToday) todayTrades.push({ ...tr, fee });

    if (tr.side === "sell") {
      totalSellAmt += amt;
      const heldBefore = priorAvail + todayBuy;
      if (heldBefore <= 0) continue;
      const sellShares = Math.min(shares, heldBefore);
      realized += (tr.price - avgCost) * sellShares;
      if (priorAvail >= sellShares) {
        priorAvail -= sellShares;
      } else {
        const rem = sellShares - priorAvail;
        priorAvail = 0;
        todayBuy = Math.max(0, todayBuy - rem);
      }
      if (!isToday) {
        priorCloseShares = Math.max(0, priorCloseShares - sellShares);
      } else if (currentPrice > 0) {
        todayDeltaPnL += sellShares * (tr.price - currentPrice) - fee;
      }
      if (priorAvail + todayBuy === 0) avgCost = 0;
      continue;
    }

    totalBuyAmt += amt;
    const heldBefore = priorAvail + todayBuy;
    const newTotal = heldBefore + shares;
    if (newTotal > 0) {
      avgCost = (heldBefore * avgCost + shares * tr.price) / newTotal;
    }
    if (isToday) {
      todayBuy += shares;
      if (currentPrice > 0) {
        todayDeltaPnL += shares * (currentPrice - tr.price) - fee;
      }
    } else {
      priorAvail += shares;
      priorCloseShares += shares;
    }
  }

  const totalShares = priorAvail + todayBuy;
  const netInvested = totalBuyAmt - totalSellAmt + totalFees;
  const costAmount = totalShares * avgCost;
  const mv = currentPrice > 0 ? totalShares * currentPrice : 0;
  const unrealized = currentPrice > 0 && totalShares > 0 ? mv - costAmount : 0;
  const unrealizedPct = costAmount > 0 && currentPrice > 0 ? (unrealized / costAmount) * 100 : 0;
  const totalPnL = totalShares > 0 ? (currentPrice > 0 ? mv - netInvested : 0) : realized - totalFees;
  const totalPnLPct = totalShares > 0 && netInvested > 0 && currentPrice > 0 ? (totalPnL / netInvested) * 100 : 0;
  const posBase = mv > 0 ? mv : costAmount;
  const positionPct = cfg.total_capital > 0 && totalShares > 0 ? (posBase / cfg.total_capital) * 100 : 0;
  const todayPnL =
    currentPrice > 0 && prevClose > 0
      ? priorCloseShares * (currentPrice - prevClose) + todayDeltaPnL
      : 0;

  return {
    code,
    total_shares: totalShares,
    total_lots: Math.floor(totalShares / 100),
    available_lots: Math.floor(priorAvail / 100),
    locked_lots: Math.floor(todayBuy / 100),
    avg_cost: Number(avgCost.toFixed(3)),
    diluted_cost: totalShares > 0 ? Number((netInvested / totalShares).toFixed(3)) : 0,
    cost_amount: Number(costAmount.toFixed(2)),
    net_invested: Number(netInvested.toFixed(2)),
    market_value: Number(mv.toFixed(2)),
    position_pct: Number(positionPct.toFixed(2)),
    unrealized_pnl: Number(unrealized.toFixed(2)),
    unrealized_pct: Number(unrealizedPct.toFixed(2)),
    realized_pnl: Number(realized.toFixed(2)),
    total_fees: Number(totalFees.toFixed(2)),
    total_pnl: Number(totalPnL.toFixed(2)),
    total_pnl_pct: Number(totalPnLPct.toFixed(2)),
    today_pnl: Number(todayPnL.toFixed(2)),
    trade_count: ordered.length,
    today_trades: todayTrades,
  };
}

function minuteToIndex(minute: string, points: SparkPoint[]): number {
  if (!points.length) return 0;
  const hhmm = minute.length >= 16 ? minute.slice(11, 16) : minute.slice(0, 5);
  let bestIdx = points.length - 1;
  for (let i = 0; i < points.length; i++) {
    if (points[i].m >= hhmm) {
      bestIdx = i;
      break;
    }
  }
  return bestIdx;
}

type MiniIntradayChartProps = {
  points?: SparkPoint[];
  prevClose?: number;
  pctChg: number;
  todayTrades?: PositionTrade[];
  tradeDate?: string;
  source?: string;
  intervalMinutes?: number;
  variant?: "card" | "inline" | "drawer";
};

/** 原生轻量 SVG 迷你分时图：支持卡片(card)、表格行内缩略(inline)与右侧详情抽屉大图(drawer)三种尺寸。 */
export function MiniIntradayChart({
  points,
  prevClose,
  pctChg,
  todayTrades,
  tradeDate,
  source,
  intervalMinutes,
  variant = "card",
}: MiniIntradayChartProps) {
  if (!points || points.length < 2) {
    return null;
  }

  const isInline = variant === "inline";
  const sourceName = source ? ({ sina: "新浪", tencent: "腾讯", eastmoney: "东财" } as Record<string, string>)[source] ?? source : "";
  const seriesLabel = intervalMinutes ? [sourceName, `${intervalMinutes} 分钟`].filter(Boolean).join(" · ") : sourceName;
  const isDrawer = variant === "drawer";
  const width = isInline ? 104 : isDrawer ? 420 : 260;
  const height = isInline ? 28 : isDrawer ? 112 : 52;
  const padX = isInline ? 2 : 4;
  const padY = isInline ? 3 : 6;
  const innerW = width - padX * 2;
  const innerH = height - padY * 2;

  const vals: number[] = [];
  for (const pt of points) {
    if (pt.p > 0) vals.push(pt.p);
    if (pt.v && pt.v > 0) vals.push(pt.v);
  }
  if (prevClose && prevClose > 0) vals.push(prevClose);
  for (const tr of todayTrades ?? []) {
    if (tr.price > 0) vals.push(tr.price);
  }
  if (!vals.length) return null;

  let minV = Math.min(...vals);
  let maxV = Math.max(...vals);
  if (maxV - minV < 0.005) {
    minV -= 0.05;
    maxV += 0.05;
  }

  const toX = (idx: number) =>
    padX + (points.length <= 1 ? 0 : (idx / (points.length - 1)) * innerW);
  const toY = (v: number) => padY + ((maxV - v) / (maxV - minV)) * innerH;

  const pricePath = points
    .map((pt, i) => `${i === 0 ? "M" : "L"}${toX(i).toFixed(1)},${toY(pt.p).toFixed(1)}`)
    .join(" ");
  const vwapPoints = points.filter((pt) => (pt.v ?? 0) > 0);
  const vwapPath =
    vwapPoints.length >= 2
      ? points
          .map((pt, i) =>
            pt.v && pt.v > 0
              ? `${i === 0 ? "M" : "L"}${toX(i).toFixed(1)},${toY(pt.v).toFixed(1)}`
              : "",
          )
          .filter(Boolean)
          .join(" ")
      : "";

  const baseY = prevClose && prevClose > 0 ? toY(prevClose) : null;
  const strokeColor =
    pctChg > 0.005
      ? "var(--stock-up)"
      : pctChg < -0.005
        ? "var(--stock-down)"
        : "var(--chart-flat)";

  if (isInline) {
    return (
      <svg
        className="radar-spark-inline"
        viewBox={`0 0 ${width} ${height}`}
        preserveAspectRatio="none"
        role="img"
        aria-label={[tradeDate, "分时缩略图", seriesLabel].filter(Boolean).join(" · ")}
      >
        {baseY !== null && (
          <line
            x1={padX}
            y1={baseY}
            x2={width - padX}
            y2={baseY}
            stroke="var(--chart-ref-line)"
            strokeWidth="0.8"
            strokeDasharray="2 2"
          />
        )}
        {vwapPath && (
          <path d={vwapPath} fill="none" stroke="var(--chart-vwap)" strokeWidth="1" strokeLinejoin="round" />
        )}
        <path d={pricePath} fill="none" stroke={strokeColor} strokeWidth="1.4" strokeLinejoin="round" />
      </svg>
    );
  }

  return (
    <div className={`radar-spark-box ${isDrawer ? "drawer" : ""}`}>
      <svg
        className={`radar-spark-svg ${isDrawer ? "drawer" : ""}`}
        viewBox={`0 0 ${width} ${height}`}
        preserveAspectRatio="none"
        role="img"
        aria-label={tradeDate ? `${tradeDate} 分时走势与均价线` : "分时走势与均价线"}
      >
        {baseY !== null && (
          <line
            x1={padX}
            y1={baseY}
            x2={width - padX}
            y2={baseY}
            stroke="var(--chart-ref-line)"
            strokeWidth="0.9"
            strokeDasharray="3 3"
          />
        )}
        {vwapPath && (
          <path
            d={vwapPath}
            fill="none"
            stroke="var(--chart-vwap)"
            strokeWidth="1.2"
            strokeLinejoin="round"
          />
        )}
        <path
          d={pricePath}
          fill="none"
          stroke={strokeColor}
          strokeWidth="1.6"
          strokeLinejoin="round"
        />
        {(todayTrades ?? []).map((tr) => {
          const idx = minuteToIndex(tr.trade_time, points);
          const cx = toX(idx);
          const cy = toY(tr.price > 0 ? tr.price : points[idx].p);
          const isBuy = tr.side !== "sell";
          return (
            <g key={tr.id}>
              <circle
                cx={cx}
                cy={cy}
                r="4.6"
                fill={isBuy ? "var(--stock-up)" : "var(--info)"}
                stroke="var(--chart-marker-stroke)"
                strokeWidth="1.2"
              />
              <text
                x={cx}
                y={cy + 2.4}
                textAnchor="middle"
                fontSize="6.5"
                fontWeight="700"
                fill="var(--text-on-brand)"
              >
                {isBuy ? "B" : "S"}
              </text>
              <title>
                {`${tr.trade_time} ${isBuy ? "买入" : "卖出"} ${tr.lots}手 @ ${tr.price.toFixed(2)}元`}
              </title>
            </g>
          );
        })}
      </svg>
      <div className="radar-spark-legend">
        {tradeDate && <span>{tradeDate}</span>}
        {seriesLabel && <span>{seriesLabel}</span>}
        <span>
          <i className="dot price" style={{ background: strokeColor }} />
          分时价
        </span>
        <span>
          <i className="dot vwap" />
          均价线
        </span>
        {(todayTrades?.length ?? 0) > 0 && (
          <span className="trade-mark">今日打点 {todayTrades?.length} 笔</span>
        )}
      </div>
    </div>
  );
}

type TradeLedgerModalProps = {
  code?: string;
  name?: string;
  currentPrice?: number;
  feeConfig: AccountFeeConfig;
  trades: PositionTrade[];
  summary: PositionSummary | null;
  onClose: () => void;
  onAddTrade: (payload: {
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
  }) => Promise<boolean>;
  onUpdateTrade: (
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
  ) => Promise<boolean>;
  onDeleteTrade: (id: string) => Promise<void>;
};

/** 持仓逐笔买卖流水弹窗：支持新增/修改精确到秒的买卖记录、自动估算佣金+印花税并实时展示券商同口径汇总。 */
export function TradeLedgerModal({
  code,
  name,
  currentPrice,
  feeConfig,
  trades,
  summary,
  onClose,
  onAddTrade,
  onUpdateTrade,
  onDeleteTrade,
}: TradeLedgerModalProps) {
  const [editingId, setEditingId] = useState<string | null>(null);
  const [stockQuery, setStockQuery] = useState(code || "");
  const [side, setSide] = useState<"buy" | "sell">("buy");
  const [clearMode, setClearMode] = useState(false);
  const [lotsStr, setLotsStr] = useState("10");
  const [priceStr, setPriceStr] = useState(
    currentPrice && currentPrice > 0 ? currentPrice.toFixed(2) : "",
  );
  const [feeStr, setFeeStr] = useState("");
  const [tradeTime, setTradeTime] = useState(() => nowDateTimeString());
  const [isInitial, setIsInitial] = useState(false);
  const [tag, setTag] = useState("低吸");
  const [note, setNote] = useState("");
  const [busy, setBusy] = useState(false);
  const [errMsg, setErrMsg] = useState("");

  const totalHeldLots = summary?.total_lots ?? 0;
  const effectiveLotsNum = clearMode && totalHeldLots > 0 ? totalHeldLots : Math.floor(Number(lotsStr));
  const lotsNum = effectiveLotsNum;
  const priceNum = Number(priceStr);
  const estAmount =
    Number.isFinite(lotsNum) && lotsNum > 0 && Number.isFinite(priceNum) && priceNum > 0
      ? lotsNum * 100 * priceNum
      : 0;
  const estFee = estAmount > 0 ? estimateTradeFeeClient(side, estAmount, feeConfig) : 0;
  const willClearAll = !editingId && side === "sell" && totalHeldLots > 0 && lotsNum >= totalHeldLots;

  function loadForEdit(tr: PositionTrade) {
    setEditingId(tr.id);
    setClearMode(false);
    setSide(tr.side === "sell" ? "sell" : "buy");
    setLotsStr(String(tr.lots));
    setPriceStr(String(tr.price));
    setFeeStr(tr.fee && tr.fee > 0 ? String(tr.fee) : "");
    setTradeTime(tr.trade_time);
    setIsInitial(Boolean(tr.is_initial));
    setTag(tr.tag || "低吸");
    setNote(tr.note || "");
    setErrMsg("");
  }

  function resetForm() {
    setEditingId(null);
    setClearMode(false);
    setSide("buy");
    setLotsStr("10");
    setPriceStr(currentPrice && currentPrice > 0 ? currentPrice.toFixed(2) : "");
    setFeeStr("");
    setTradeTime(nowDateTimeString());
    setIsInitial(false);
    setTag("低吸");
    setNote("");
    setErrMsg("");
  }

  async function handleSubmit() {
    if (busy) return;
    if (!code && !editingId && !stockQuery.trim()) {
      setErrMsg("请输入 6 位股票代码或简称");
      return;
    }
    if (!Number.isFinite(lotsNum) || lotsNum <= 0) {
      setErrMsg("手数须为正整数（1手=100股）");
      return;
    }
    if (!Number.isFinite(priceNum) || priceNum <= 0) {
      setErrMsg("请输入有效的成交价格");
      return;
    }
    const parsedFee = feeStr.trim() ? Number(feeStr.trim()) : 0;
    if (!Number.isFinite(parsedFee) || parsedFee < 0) {
      setErrMsg("实际费用不能为负数");
      return;
    }

    setBusy(true);
    setErrMsg("");
    let ok = false;
    if (editingId) {
      ok = await onUpdateTrade(editingId, {
        side,
        lots: lotsNum,
        price: priceNum,
        fee: parsedFee,
        trade_time: tradeTime.trim(),
        is_initial: side === "buy" && isInitial,
        tag,
        note: note.trim(),
      });
    } else {
      ok = await onAddTrade({
        query: code || stockQuery.trim(),
        code: code || "",
        name: name || "",
        side,
        lots: lotsNum,
        price: priceNum,
        fee: parsedFee,
        trade_time: tradeTime.trim(),
        is_initial: side === "buy" && isInitial,
        tag,
        note: note.trim(),
      });
    }
    setBusy(false);
    if (ok) {
      resetForm();
      if (!code) {
        onClose();
      }
    }
  }

  return (
    <div className="radar-modal-backdrop" onClick={onClose}>
      <div
        className="radar-modal"
        role="dialog"
        aria-modal="true"
        onClick={(e) => e.stopPropagation()}
      >
        <div className="radar-modal-head">
          <div>
            <h3>
              {code ? `${name || code}（${code}）· 持仓逐笔流水` : "记录一笔买卖交易"}
            </h3>
            <small>
              默认费率：佣金万{(feeConfig.commission_rate * 10000).toFixed(1)}（最低
              {feeConfig.min_commission}元）+ 卖出印花税千
              {(feeConfig.stamp_duty_rate * 1000).toFixed(1)}，单笔可手改实际费用
            </small>
          </div>
          <button type="button" className="radar-icon-btn" onClick={onClose} aria-label="关闭">
            <X size={16} />
          </button>
        </div>

        {summary && (
          <div className="radar-ledger-summary">
            <div>
              <small>剩余持仓 / T+1</small>
              <b>
                {summary.total_lots}手（可用{summary.available_lots}/锁{summary.locked_lots}）
              </b>
            </div>
            <div>
              <small>均价 / 含费摊薄</small>
              <b>
                {summary.avg_cost > 0 ? summary.avg_cost.toFixed(2) : "--"} /{" "}
                {summary.total_shares > 0 ? summary.diluted_cost.toFixed(2) : "--"}
              </b>
            </div>
            <div>
              <small>持仓盈亏（含税费）</small>
              <b className={summary.total_pnl > 0 ? "up" : summary.total_pnl < 0 ? "down" : ""}>
                {summary.total_pnl >= 0 ? "+" : ""}
                {summary.total_pnl.toFixed(2)}元
              </b>
            </div>
            <div>
              <small>累计税费 / 今日盈亏</small>
              <b>
                费 {summary.total_fees.toFixed(2)} · 今
                {summary.today_pnl >= 0 ? "+" : ""}
                {summary.today_pnl.toFixed(0)}
              </b>
            </div>
          </div>
        )}

        <div className="radar-trade-form">
          {editingId && (
            <div className="radar-editing-bar">
              <span>正在修改已有流水，保存后自动重算成本、T+1 与今日盈亏</span>
              <button type="button" onClick={resetForm}>
                取消修改
              </button>
            </div>
          )}
          {!code && !editingId && (
            <label className="radar-field full">
              <span>股票代码或简称</span>
              <input
                value={stockQuery}
                placeholder="如 300059 / 东方财富"
                onChange={(e) => setStockQuery(e.target.value)}
              />
            </label>
          )}
          <div className={`radar-side-toggle ${!editingId && totalHeldLots > 0 ? "three" : ""}`}>
            <button
              type="button"
              className={side === "buy" ? "buy active" : "buy"}
              onClick={() => {
                setClearMode(false);
                setSide("buy");
              }}
            >
              买入
            </button>
            <button
              type="button"
              className={side === "sell" && !clearMode ? "sell active" : "sell"}
              onClick={() => {
                setClearMode(false);
                setSide("sell");
              }}
            >
              卖出
            </button>
            {!editingId && totalHeldLots > 0 && (
              <button
                type="button"
                className={clearMode ? "clear active" : "clear"}
                onClick={() => {
                  setSide("sell");
                  setClearMode(true);
                  setLotsStr(String(totalHeldLots));
                  if (tag === "低吸" || tag === "试错" || tag === "打板" || tag === "半路") {
                    setTag("止盈");
                  }
                }}
              >
                一键清仓（{totalHeldLots}手）
              </button>
            )}
          </div>

          <div className="radar-trade-grid">
            <label className="radar-field">
              <span>
                {clearMode
                  ? `清仓手数（自动推算全部 ${totalHeldLots} 手）`
                  : "手数（1手=100股）"}
              </span>
              <input
                type="number"
                min="1"
                step="1"
                value={clearMode ? String(totalHeldLots) : lotsStr}
                disabled={clearMode}
                onChange={(e) => setLotsStr(e.target.value)}
              />
            </label>
            <label className="radar-field">
              <span>成交价（元）</span>
              <input
                type="number"
                min="0.01"
                step="0.001"
                value={priceStr}
                placeholder="如 18.50"
                onChange={(e) => setPriceStr(e.target.value)}
              />
            </label>
            <label className="radar-field">
              <span>操作时间（精确到秒）</span>
              <input
                value={tradeTime}
                placeholder="YYYY-MM-DD HH:MM:SS"
                onChange={(e) => setTradeTime(e.target.value)}
              />
            </label>
            <label className="radar-field">
              <span>
                税费（元，留空自动估 ¥{estFee.toFixed(2)}）
              </span>
              <input
                type="number"
                min="0"
                step="0.01"
                value={feeStr}
                placeholder={`默认 ${estFee.toFixed(2)} 元（可手填）`}
                onChange={(e) => setFeeStr(e.target.value)}
              />
            </label>
          </div>

          <div className="radar-amount-strip">
            <span>
              成交额：
              <b>
                {estAmount > 0
                  ? `¥${estAmount.toLocaleString("zh-CN", { maximumFractionDigits: 2 })}`
                  : "--"}
              </b>
            </span>
            <span>
              预计费用：
              <b>
                ¥{(feeStr.trim() ? Number(feeStr) || 0 : estFee).toFixed(2)}
              </b>
            </span>
          </div>
          {willClearAll && (
            <div className="radar-clear-tip">
              本次将卖出全部剩余 <b>{totalHeldLots}手</b>，保存后自动将该股状态切换为「观察中（非持仓）」
            </div>
          )}

          {side === "buy" && (
            <label className="radar-check-line">
              <input
                type="checkbox"
                checked={isInitial}
                onChange={(e) => setIsInitial(e.target.checked)}
              />
              <span>标记为「历史期初建仓」（昨日及之前买入，今日可直接卖出不锁 T+1）</span>
            </label>
          )}

          <div className="radar-tag-picker">
            {QUICK_TAGS.map((t) => (
              <button
                type="button"
                key={t}
                className={tag === t ? "active" : ""}
                onClick={() => setTag(t)}
              >
                {t}
              </button>
            ))}
          </div>

          <div className="radar-trade-submit-row">
            <input
              value={note}
              placeholder="简短记录当时买/卖理由（可选，方便盘后复盘）"
              onChange={(e) => setNote(e.target.value)}
            />
            <button
              type="button"
              className="radar-btn primary"
              disabled={busy}
              onClick={() => void handleSubmit()}
            >
              {editingId ? <Check size={13} /> : <Plus size={13} />}
              {editingId ? "保存修改" : "保存流水"}
            </button>
          </div>
          {errMsg && <p className="radar-form-err">{errMsg}</p>}
        </div>

        {code && (
          <div className="radar-trade-history">
            <div className="radar-history-head">
              <strong>已记录流水（{trades.length} 笔）</strong>
              <small>点击铅笔可修改操作时间、成交价或实际费用</small>
            </div>
            {trades.length === 0 ? (
              <p className="radar-empty-tip">暂无该股买卖流水，上方录入首笔买单即可启用精准持仓核算。</p>
            ) : (
              <div className="radar-history-list">
                {[...trades].reverse().map((tr) => {
                  const rowFee =
                    tr.fee && tr.fee > 0
                      ? tr.fee
                      : estimateTradeFeeClient(tr.side, tr.amount, feeConfig);
                  return (
                    <div
                      className={`radar-history-item ${editingId === tr.id ? "editing" : ""}`}
                      key={tr.id}
                    >
                      <span className={`radar-trade-badge ${tr.side === "sell" ? "sell" : "buy"}`}>
                        {tr.side === "sell" ? "卖" : tr.is_initial ? "期初" : "买"}
                      </span>
                      <span className="radar-history-time">{tr.trade_time}</span>
                      <b>
                        {tr.lots}手 @ {tr.price.toFixed(3).replace(/0$/, "")}
                      </b>
                      <small>
                        ¥{tr.amount.toLocaleString("zh-CN", { maximumFractionDigits: 1 })} · 费¥
                        {rowFee.toFixed(2)}
                      </small>
                      {tr.tag && <span className="radar-mini-tag">{tr.tag}</span>}
                      {tr.note && <small className="radar-history-note">{tr.note}</small>}
                      <div className="radar-history-ops">
                        <button
                          type="button"
                          className="radar-history-edit"
                          aria-label="修改该笔流水"
                          onClick={() => loadForEdit(tr)}
                        >
                          <Pencil size={12} />
                        </button>
                        <button
                          type="button"
                          className="radar-history-del"
                          aria-label="删除该笔流水"
                          onClick={() => void onDeleteTrade(tr.id)}
                        >
                          <Trash2 size={12} />
                        </button>
                      </div>
                    </div>
                  );
                })}
              </div>
            )}
          </div>
        )}
      </div>
    </div>
  );
}
