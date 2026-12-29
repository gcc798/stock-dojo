import { useEffect, useRef, useState, type ReactNode } from "react";
import {
  Activity,
  ArrowRightLeft,
  BookOpen,
  ChevronDown,
} from "lucide-react";

export type Source = {
  ID: string;
  Title: string;
  Text: string;
  Marker: string;
  Line: number;
  SourceType?: string;
};

export type MarketSnapshot = {
  captured_at: string;
  session_state: string;
  stock: {
    code: string;
    market: string;
    name: string;
    industry?: string;
    concepts?: string[];
    profile?: string;
  };
  quote: {
    price: number;
    pct_chg: number;
    open: number;
    open_pct: number;
    high: number;
    high_pct: number;
    low: number;
    low_pct: number;
    turnover: number;
    volume_ratio: number;
    amount_yi: number;
    trade_date: string;
  };
  intraday?: {
    summary: string;
    broken_limit_up?: boolean;
    hit_limit_up?: boolean;
  };
  indices?: { name: string; price: number; pct_chg: number; amount_yi: number }[];
  breadth?: {
    trade_date: string;
    limit_up_count: number;
    broken_board_count: number;
    limit_down_count: number;
    broken_rate_pct: number;
    max_consecutive: number;
    high_leaders?: string[];
    total_amount_yi: number;
  };
  sectors?: { name: string; pct_chg: number }[];
  dragon_tiger?: { trade_date: string; reason: string; net_buy_wan: number }[];
  news?: { title: string; published_at: string; kind: string }[];
  features?: string[];
  missing?: string[];
  source_note?: string;
};

const SOURCE_TYPE_LABELS: Record<string, string> = {
  transcript: "逐字稿",
  article: "文章",
  note: "笔记",
  review: "复盘",
  report: "研报",
};

export type Answer = {
  Topic: string;
  Title: string;
  Message: string;
  Points: string[][] | null;
  Sources: Source[] | null;
  Market?: MarketSnapshot | null;
};

export function record(value: unknown): value is Record<string, unknown> {
  return typeof value === "object" && value !== null;
}

export function strings(value: unknown): value is string[] {
  return (
    Array.isArray(value) && value.every((item) => typeof item === "string")
  );
}

export function validSource(s: unknown): s is Source {
  return (
    record(s) &&
    strings([s.ID, s.Title, s.Text, s.Marker]) &&
    typeof s.Line === "number"
  );
}

export function validMarketSnapshot(m: unknown): m is MarketSnapshot {
  return (
    record(m) &&
    typeof m.captured_at === "string" &&
    typeof m.session_state === "string" &&
    record(m.stock) &&
    typeof m.stock.code === "string" &&
    typeof m.stock.name === "string" &&
    record(m.quote) &&
    typeof m.quote.price === "number" &&
    typeof m.quote.pct_chg === "number"
  );
}

export function validAnswer(a: unknown): a is Answer {
  return (
    record(a) &&
    strings([a.Topic, a.Title, a.Message]) &&
    (a.Points === null ||
      a.Points === undefined ||
      (Array.isArray(a.Points) &&
        a.Points.every((p) => strings(p) && p.length === 4))) &&
    (a.Sources === null ||
      a.Sources === undefined ||
      (Array.isArray(a.Sources) && a.Sources.every(validSource))) &&
    (a.Market === null ||
      a.Market === undefined ||
      validMarketSnapshot(a.Market))
  );
}

function fmtPct(v: number): string {
  return `${v >= 0 ? "+" : ""}${v.toFixed(2)}%`;
}

/** 安全解析行内加粗和行内代码，不使用原始 HTML 注入。 */
function renderInline(text: string): ReactNode[] {
  const nodes: ReactNode[] = [];
  const pattern = /\*\*([^*]+)\*\*|`([^`]+)`/g;
  let last = 0;
  let match: RegExpExecArray | null;
  let key = 0;
  while ((match = pattern.exec(text)) !== null) {
    if (match.index > last) {
      nodes.push(text.slice(last, match.index));
    }
    if (match[1] !== undefined) {
      nodes.push(<strong key={key++}>{match[1]}</strong>);
    } else if (match[2] !== undefined) {
      nodes.push(<code key={key++}>{match[2]}</code>);
    }
    last = match.index + match[0].length;
  }
  if (last < text.length) {
    nodes.push(text.slice(last));
  }
  return nodes;
}

/** 将模型返回的常用 Markdown 结构渲染为语义化元素。 */
function renderMarkdown(text: string): ReactNode[] {
  const lines = text.replace(/\r\n/g, "\n").split("\n");
  const blocks: ReactNode[] = [];
  let key = 0;
  let i = 0;

  while (i < lines.length) {
    const line = lines[i].trim();
    if (!line) {
      i++;
      continue;
    }
    // 分隔线（--- / ***）
    if (/^(-{3,}|\*{3,})$/.test(line)) {
      blocks.push(<hr key={key++} className="prose-hr" />);
      i++;
      continue;
    }
    // 标题行（# / ## / ###）
    const heading = line.match(/^#{1,4}\s+(.+)$/);
    if (heading) {
      blocks.push(<h3 key={key++}>{renderInline(heading[1])}</h3>);
      i++;
      continue;
    }
    // 无序列表块
    if (/^[-*•]\s+/.test(line)) {
      const items: string[] = [];
      while (i < lines.length && /^[-*•]\s+/.test(lines[i].trim())) {
        items.push(lines[i].trim().replace(/^[-*•]\s+/, ""));
        i++;
      }
      blocks.push(
        <ul key={key++}>
          {items.map((item, idx) => (
            <li key={idx}>{renderInline(item)}</li>
          ))}
        </ul>,
      );
      continue;
    }
    // 有序列表块
    if (/^\d+[.、)]\s+/.test(line)) {
      const items: string[] = [];
      while (i < lines.length && /^\d+[.、)]\s+/.test(lines[i].trim())) {
        items.push(lines[i].trim().replace(/^\d+[.、)]\s+/, ""));
        i++;
      }
      blocks.push(
        <ol key={key++}>
          {items.map((item, idx) => (
            <li key={idx}>{renderInline(item)}</li>
          ))}
        </ol>,
      );
      continue;
    }
    // 普通段落：合并相邻非空普通行
    const para: string[] = [line];
    i++;
    while (
      i < lines.length &&
      lines[i].trim() !== "" &&
      !/^(#{1,4}\s+|[-*•]\s+|\d+[.、)]\s+|-{3,}$|\*{3,}$)/.test(lines[i].trim())
    ) {
      para.push(lines[i].trim());
      i++;
    }
    blocks.push(<p key={key++}>{renderInline(para.join(" "))}</p>);
  }
  return blocks;
}

export function Response({
  answer,
  masterName = "大师",
  otherMasters = [],
  onAskOtherMaster,
  streaming = false,
  statusLabel = "",
}: {
  answer: Answer;
  masterName?: string;
  otherMasters?: { id: string; name: string }[];
  onAskOtherMaster?: (targetMasterId: string) => void;
  streaming?: boolean;
  statusLabel?: string;
}) {
  const [selected, select] = useState("");
  const [sourcesOpen, setSourcesOpen] = useState(false);
  const [marketOpen, setMarketOpen] = useState(false);
  const [handoverOpen, setHandoverOpen] = useState(false);
  const opened = useRef<HTMLQuoteElement>(null);

  useEffect(() => {
    opened.current?.scrollIntoView({ block: "nearest" });
  }, [selected]);

  const sources = answer.Sources ?? [];
  const market = answer.Market ?? null;
  const hasMessage = answer.Message.trim().length > 0;
  const pctClass =
    market && market.quote.pct_chg > 0
      ? "up"
      : market && market.quote.pct_chg < 0
        ? "down"
        : "";

  return (
    <article className={streaming ? "streaming" : ""}>
      <div className="reply-head">
        <h2>{answer.Title || masterName}</h2>
        {market && (
          <button
            type="button"
            className={`sources-toggle market-toggle ${pctClass}`}
            aria-expanded={marketOpen}
            onClick={() => {
              setMarketOpen(!marketOpen);
              if (!marketOpen) setSourcesOpen(false);
            }}
          >
            <Activity size={14} />
            <span>
              盘面快照 · {market.stock.name}({market.stock.code}){" "}
              {fmtPct(market.quote.pct_chg)}
            </span>
            <ChevronDown size={14} />
          </button>
        )}
        {sources.length > 0 && (
          <button
            type="button"
            className="sources-toggle"
            aria-expanded={sourcesOpen}
            onClick={() => {
              setSourcesOpen(!sourcesOpen);
              if (!sourcesOpen) setMarketOpen(false);
            }}
          >
            <BookOpen size={14} />
            <span>参考依据 · {sources.length} 条</span>
            <ChevronDown size={14} />
          </button>
        )}
        {!streaming &&
          hasMessage &&
          otherMasters.length > 0 &&
          onAskOtherMaster && (
            <div className="handover-wrap">
              <button
                type="button"
                className="sources-toggle"
                aria-expanded={handoverOpen}
                onClick={() => setHandoverOpen(!handoverOpen)}
              >
                <ArrowRightLeft size={13} />
                <span>换位大师看这轮</span>
              </button>
              {handoverOpen && (
                <div className="handover-menu">
                  {otherMasters.map((m) => (
                    <button
                      type="button"
                      key={m.id}
                      onClick={() => {
                        setHandoverOpen(false);
                        onAskOtherMaster(m.id);
                      }}
                    >
                      请「{m.name}」独立分析
                    </button>
                  ))}
                </div>
              )}
            </div>
          )}
        {streaming && statusLabel && (
          <span className="status-pill" role="status">
            <i />
            {statusLabel}
          </span>
        )}
      </div>

      {market && marketOpen && (
        <div className="market-panel">
          <div className="market-meta">
            <strong>
              {market.stock.name}（{market.stock.code}.
              {market.stock.market.toUpperCase()}）
            </strong>
            <small>
              {market.session_state} · {market.captured_at}
              {market.stock.industry ? ` · ${market.stock.industry}` : ""}
            </small>
          </div>
          <div className="market-grid">
            <span>
              现价 <b className={pctClass}>{market.quote.price.toFixed(2)}</b> (
              {fmtPct(market.quote.pct_chg)})
            </span>
            <span>
              今开 {market.quote.open.toFixed(2)} ({fmtPct(market.quote.open_pct)}
              )
            </span>
            <span>
              最高/低 {market.quote.high.toFixed(2)} /{" "}
              {market.quote.low.toFixed(2)}
            </span>
            <span>
              成交额 {market.quote.amount_yi.toFixed(2)} 亿 · 换手{" "}
              {market.quote.turnover.toFixed(2)}% · 量比{" "}
              {market.quote.volume_ratio.toFixed(2)}
            </span>
          </div>
          {market.intraday?.summary && (
            <p className="market-line">
              <b>分时：</b>
              {market.intraday.summary}
            </p>
          )}
          {market.indices && market.indices.length > 0 && (
            <p className="market-line">
              <b>大盘：</b>
              {market.indices
                .map((i) => `${i.name} ${fmtPct(i.pct_chg)}`)
                .join(" · ")}
            </p>
          )}
          {market.breadth && (
            <p className="market-line">
              <b>情绪：</b>涨停 {market.breadth.limit_up_count} · 炸板{" "}
              {market.breadth.broken_board_count}（
              {market.breadth.broken_rate_pct.toFixed(1)}%）· 跌停{" "}
              {market.breadth.limit_down_count} · 最高{" "}
              {market.breadth.max_consecutive} 板
              {market.breadth.total_amount_yi > 0
                ? ` · 两市约 ${Math.round(market.breadth.total_amount_yi)} 亿`
                : ""}
            </p>
          )}
          {market.sectors && market.sectors.length > 0 && (
            <p className="market-line">
              <b>板块：</b>
              {market.sectors
                .map((s) => `${s.name}(${fmtPct(s.pct_chg)})`)
                .join("、")}
            </p>
          )}
          {market.news && market.news.length > 0 && (
            <div className="market-news">
              <b>近期催化：</b>
              <ul>
                {market.news.slice(0, 4).map((n, idx) => (
                  <li key={idx}>
                    [{n.kind} {n.published_at}] {n.title}
                  </li>
                ))}
              </ul>
            </div>
          )}
        </div>
      )}

      {sources.length > 0 && sourcesOpen && (
        <div className="sources">
          {sources.map((s, i) => (
            <div key={s.ID}>
              <button
                type="button"
                aria-expanded={selected === s.ID}
                onClick={() => select(selected === s.ID ? "" : s.ID)}
              >
                <span>
                  {i + 1}　{s.Title}　
                  <small>
                    {SOURCE_TYPE_LABELS[s.SourceType ?? ""] ?? "知识"} · 片段{" "}
                    {s.ID.split(":")[1]}
                  </small>
                </span>
                <ChevronDown size={15} />
              </button>
              {selected === s.ID && (
                <blockquote ref={opened}>
                  <small>
                    {s.ID} · 第 {s.Line} 行
                    <br />
                    {s.Marker}
                  </small>
                  {s.Text}
                </blockquote>
              )}
            </div>
          ))}
        </div>
      )}

      {hasMessage ? (
        <div className="prose">
          {renderMarkdown(answer.Message)}
          {streaming && <span className="cursor" aria-hidden="true" />}
        </div>
      ) : streaming ? (
        <p className="thinking-hint">{statusLabel || "正在思考…"}</p>
      ) : null}

      {answer.Points?.map(([label, text, id], i) => (
        <p key={i}>
          <b>{label}</b>　{text}{" "}
          <button
            className="cite"
            aria-label={`查看引文 ${id}`}
            onClick={() => {
              setSourcesOpen(true);
              select(selected === id ? "" : id);
            }}
          >
            {sources.findIndex((s) => s.ID === id) + 1}
          </button>
        </p>
      ))}
    </article>
  );
}
