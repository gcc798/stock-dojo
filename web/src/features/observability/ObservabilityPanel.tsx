import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { MarketHealthPanel } from "./MarketHealthPanel";
import { OutcomesPanel } from "./OutcomesPanel";
import {
  Activity,
  AlertTriangle,
  Check,
  ChevronDown,
  ChevronRight,
  Clock,
  Copy,
  ExternalLink,
  Maximize2,
  Minimize2,
  RefreshCw,
  Search,
  Sparkles,
  ThumbsDown,
  ThumbsUp,
  Trash2,
  Wrench,
  X,
} from "lucide-react";

type TraceStats = {
  days: number;
  total_traces: number;
  today_traces: number;
  today_errors: number;
  success_count: number;
  error_count: number;
  success_rate: number;
  total_tokens: number;
  cache_hit_tokens: number;
  cache_miss_tokens: number;
  output_tokens: number;
  cache_hit_rate: number;
  total_cost_rmb: number;
  avg_ttft_ms: number;
  avg_total_ms: number;
  total_tool_calls: number;
  chat_count: number;
  chat_session_cnt: number;
  radar_ai_count: number;
  pool_ai_count: number;
  aux_count: number;
};

type ChatSessionSummary = {
  chat_id: string;
  chat_title: string;
  master_id: string;
  stock_code: string;
  stock_name: string;
  source_scene: string;
  turn_count: number;
  error_count: number;
  down_count: number;
  total_tokens: number;
  cache_hit_rate: number;
  total_cost_rmb: number;
  avg_ttft_ms: number;
  avg_total_ms: number;
  tool_call_cnt: number;
  skills: string[];
  tools: string[];
  last_at: string;
  last_ns: number;
  last_question: string;
};

type LLMTrace = {
  trace_id: string;
  req_id: string;
  scene: string;
  master_id: string;
  chat_id: string;
  chat_title: string;
  stock_code: string;
  stock_name: string;
  source_scene: string;
  provider: string;
  model: string;
  thinking: boolean;
  skills: string[];
  tools: string[];
  llm_step_cnt: number;
  tool_call_cnt: number;
  ttft_ms: number;
  total_ms: number;
  cache_hit_tokens: number;
  cache_miss_tokens: number;
  output_tokens: number;
  total_tokens: number;
  cache_hit_rate: number;
  est_cost_rmb: number;
  status: string;
  error_msg: string;
  input_preview: string;
  output_preview: string;
  rating: number;
  review_note: string;
  started_at: string;
  created_ns: number;
};

type LLMObservation = {
  obs_id: string;
  trace_id: string;
  seq: number;
  kind: "context" | "knowledge" | "llm" | "tool" | string;
  name: string;
  model: string;
  thinking: boolean;
  started_offset_ms: number;
  duration_ms: number;
  ttft_ms: number;
  cache_hit_tokens: number;
  cache_miss_tokens: number;
  output_tokens: number;
  finish_reason: string;
  status: string;
  error_msg: string;
  input_text: string;
  reasoning_text: string;
  output_text: string;
  truncated: boolean;
};

type TraceDetail = {
  trace: LLMTrace;
  observations: LLMObservation[];
};

type ObsTab = "chat" | "radar_ai" | "pool_ai" | "aux";
type ObsSection = "ai" | "outcomes" | "health";

const TURN_PAGE_SIZE = 5;

export type ObservabilityProps = {
  masterId: string;
  masterName: string;
  onOpenChat: (chatId: string) => void;
  onStatsUpdated?: (todayTraces: number, todayErrors: number) => void;
};

function fmtMs(ms: number): string {
  if (!Number.isFinite(ms) || ms <= 0) return "0ms";
  if (ms >= 1000) return `${(ms / 1000).toFixed(2)}s`;
  return `${Math.round(ms)}ms`;
}

function fmtTokens(n: number): string {
  if (!Number.isFinite(n) || n <= 0) return "0";
  if (n >= 10000) return `${(n / 1000).toFixed(1)}k`;
  return n.toLocaleString();
}

function fmtRMB(v: number): string {
  if (!Number.isFinite(v) || v <= 0) return "¥0.000";
  if (v >= 0.1) return `¥${v.toFixed(3)}`;
  return `¥${v.toFixed(4)}`;
}

function prettyText(raw: string): string {
  const s = (raw || "").trim();
  if (!s) return "";
  if ((s.startsWith("{") && s.endsWith("}")) || (s.startsWith("[") && s.endsWith("]"))) {
    try {
      return JSON.stringify(JSON.parse(s), null, 2);
    } catch {
      return s;
    }
  }
  return s;
}

function kindLabel(kind: string): string {
  switch (kind) {
    case "context":
      return "上下文";
    case "knowledge":
      return "知识库";
    case "llm":
      return "模型推理";
    case "tool":
      return "工具调用";
    default:
      return kind;
  }
}

function statusBadge(status: string): { text: string; cls: string } {
  switch (status) {
    case "ok":
      return { text: "成功", cls: "ok" };
    case "fallback":
      return { text: "降级", cls: "warn" };
    case "error":
      return { text: "失败", cls: "err" };
    default:
      return { text: status || "未知", cls: "ok" };
  }
}

async function readErrorMessage(res: Response, fallback: string): Promise<string> {
  try {
    const body = (await res.json()) as { error?: unknown };
    if (body && typeof body.error === "string" && body.error.trim()) {
      return body.error;
    }
  } catch {
    // 响应非 JSON 时使用默认文案。
  }
  return fallback;
}

type TraceDetailCardProps = {
  trace: LLMTrace;
  detail?: TraceDetail;
  loading?: boolean;
  error?: string;
  turnLabel?: string;
  highlighted?: boolean;
  onFeedbackSaved: (traceId: string, rating: number, note: string) => void;
};

/** 单条 Trace 的全链路详情卡片，可在会话流中纵向堆叠，也可在单条视图中独立展示。 */
function TraceDetailCard({
  trace,
  detail,
  loading,
  error,
  turnLabel,
  highlighted,
  onFeedbackSaved,
}: TraceDetailCardProps) {
  const effectiveTrace = detail?.trace ?? trace;
  const observations = detail?.observations ?? [];

  const [selectedObsId, setSelectedObsId] = useState("");
  const [expandedBlocks, setExpandedBlocks] = useState<Record<string, boolean>>({});
  const [fbRating, setFbRating] = useState(effectiveTrace.rating || 0);
  const [fbNote, setFbNote] = useState(effectiveTrace.review_note || "");
  const [fbSaving, setFbSaving] = useState(false);
  const [fbSaved, setFbSaved] = useState(false);
  const [fbError, setFbError] = useState("");
  const [copiedKey, setCopiedKey] = useState("");
  const copyTimerRef = useRef<number | undefined>(undefined);
  const fbTimerRef = useRef<number | undefined>(undefined);

  useEffect(() => {
    setFbRating(effectiveTrace.rating || 0);
    setFbNote(effectiveTrace.review_note || "");
  }, [effectiveTrace.trace_id, effectiveTrace.rating, effectiveTrace.review_note]);

  useEffect(() => {
    if (!observations.length) {
      setSelectedObsId("");
      return;
    }
    setSelectedObsId((prev) => {
      if (prev && observations.some((o) => o.obs_id === prev)) return prev;
      const lastLLM = [...observations].reverse().find((o) => o.kind === "llm");
      return lastLLM?.obs_id || observations[0]?.obs_id || "";
    });
  }, [observations]);

  useEffect(() => () => {
    if (copyTimerRef.current !== undefined) window.clearTimeout(copyTimerRef.current);
    if (fbTimerRef.current !== undefined) window.clearTimeout(fbTimerRef.current);
  }, []);

  const activeObs = useMemo(() => {
    if (!observations.length) return null;
    return observations.find((o) => o.obs_id === selectedObsId) || observations[0];
  }, [observations, selectedObsId]);

  const formattedInput = useMemo(() => (activeObs ? prettyText(activeObs.input_text) : ""), [activeObs]);
  const formattedOutput = useMemo(() => (activeObs ? prettyText(activeObs.output_text) : ""), [activeObs]);

  async function saveFeedback(nextRating: number, nextNote: string) {
    if (fbSaving) return;
    setFbSaving(true);
    setFbError("");
    setFbRating(nextRating);
    setFbNote(nextNote);
    try {
      const res = await fetch(`/api/traces/${encodeURIComponent(effectiveTrace.trace_id)}/feedback`, {
        method: "PUT",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ rating: nextRating, note: nextNote }),
      });
      if (!res.ok) {
        throw new Error(await readErrorMessage(res, "保存复盘标注失败"));
      }
      setFbSaved(true);
      if (fbTimerRef.current !== undefined) window.clearTimeout(fbTimerRef.current);
      fbTimerRef.current = window.setTimeout(() => setFbSaved(false), 1800);
      onFeedbackSaved(effectiveTrace.trace_id, nextRating, nextNote);
    } catch (err: unknown) {
      setFbError(err instanceof Error ? err.message : "保存复盘标注失败");
    } finally {
      setFbSaving(false);
    }
  }

  function copyBlock(key: string, text: string) {
    if (!text) return;
    void navigator.clipboard?.writeText(text);
    setCopiedKey(key);
    if (copyTimerRef.current !== undefined) window.clearTimeout(copyTimerRef.current);
    copyTimerRef.current = window.setTimeout(() => setCopiedKey(""), 1500);
  }

  function toggleBlockExpand(key: string) {
    setExpandedBlocks((prev) => ({ ...prev, [key]: !prev[key] }));
  }

  const totalBarMS = Math.max(effectiveTrace.total_ms || 1, 1);
  const sb = statusBadge(effectiveTrace.status);

  return (
    <article
      id={`obs-trace-${effectiveTrace.trace_id}`}
      className={`obs-detail-card ${highlighted ? "highlighted" : ""}`}
    >
      <div className="obs-detail-head">
        <div className="obs-detail-title-row">
          {turnLabel && <span className="obs-turn-badge">{turnLabel}</span>}
          <span className={`obs-badge ${sb.cls}`}>{sb.text}</span>
          <h2>{effectiveTrace.input_preview || effectiveTrace.chat_title || effectiveTrace.trace_id}</h2>
          <span className="obs-detail-time">{effectiveTrace.started_at}</span>
        </div>
        <div className="obs-detail-meta">
          <span>模型：{effectiveTrace.provider}/{effectiveTrace.model || "-"}</span>
          {effectiveTrace.thinking && <span className="obs-pill-accent">思考模式</span>}
          <span><Clock size={12} /> 总计 {fmtMs(effectiveTrace.total_ms)}</span>
          {effectiveTrace.ttft_ms > 0 && <span>TTFT {fmtMs(effectiveTrace.ttft_ms)}</span>}
          <span>
            Token {fmtTokens(effectiveTrace.total_tokens)}（命中 {fmtTokens(effectiveTrace.cache_hit_tokens)} / 未命中{" "}
            {fmtTokens(effectiveTrace.cache_miss_tokens)} / 输出 {fmtTokens(effectiveTrace.output_tokens)}）
          </span>
          <span>缓存命中 {effectiveTrace.cache_hit_rate.toFixed(1)}%</span>
          <span>估算 {fmtRMB(effectiveTrace.est_cost_rmb)}</span>
          {effectiveTrace.req_id && <span className="obs-mono">req_id={effectiveTrace.req_id}</span>}
        </div>
        {effectiveTrace.error_msg && (
          <div className="obs-error-banner">异常/降级原因：{effectiveTrace.error_msg}</div>
        )}
        <div className="obs-skill-tool-row">
          <span className="obs-st-label"><Sparkles size={12} /> 技能：</span>
          {(effectiveTrace.skills || []).length > 0 ? (
            effectiveTrace.skills.map((s) => (
              <span key={s} className="obs-skill-pill">{s}</span>
            ))
          ) : (
            <span className="obs-muted">无</span>
          )}
          <span className="obs-st-label"><Wrench size={12} /> 工具：</span>
          {(effectiveTrace.tools || []).length > 0 ? (
            effectiveTrace.tools.map((tl) => (
              <span key={tl} className="obs-tool-pill">{tl}</span>
            ))
          ) : (
            <span className="obs-muted">无</span>
          )}
        </div>

        {/* 人工复盘标注条 */}
        <div className="obs-feedback-bar">
          <button
            type="button"
            disabled={fbSaving}
            className={`obs-rate-btn ${fbRating === 1 ? "up" : ""}`}
            onClick={() => void saveFeedback(fbRating === 1 ? 0 : 1, fbNote)}
          >
            <ThumbsUp size={13} /> 满意
          </button>
          <button
            type="button"
            disabled={fbSaving}
            className={`obs-rate-btn ${fbRating === -1 ? "down" : ""}`}
            onClick={() => void saveFeedback(fbRating === -1 ? 0 : -1, fbNote)}
          >
            <ThumbsDown size={13} /> 待优化
          </button>
          <input
            className="obs-note-input"
            maxLength={500}
            placeholder="写一句调优复盘备忘（如：漏调了分时工具 / Prompt 太长）…"
            value={fbNote}
            onChange={(e) => setFbNote(e.target.value)}
            onKeyDown={(e) => {
              if (e.key === "Enter") void saveFeedback(fbRating, fbNote);
            }}
          />
          <button
            type="button"
            className="radar-btn secondary"
            disabled={fbSaving}
            onClick={() => void saveFeedback(fbRating, fbNote)}
          >
            {fbSaved ? (
              <>
                <Check size={13} /> 已保存
              </>
            ) : fbSaving ? "保存中…" : "保存复盘"}
          </button>
        </div>
        {fbError && <div className="obs-error-banner">{fbError}</div>}
      </div>

      {loading && !detail ? (
        <div className="obs-empty">正在加载本轮执行步骤…</div>
      ) : error && !detail ? (
        <div className="obs-error-banner">{error}</div>
      ) : observations.length > 0 ? (
        <>
          <div className="obs-waterfall">
            <div className="obs-section-title">
              执行链路时间轴（{observations.length} 步）· 点击任意节点查看完整输入输出
            </div>
            <div className="obs-wf-list">
              {observations.map((ob) => {
                const leftPct = Math.min(95, (Math.max(0, ob.started_offset_ms) / totalBarMS) * 100);
                const widthPct = Math.max(2, Math.min(100 - leftPct, (Math.max(1, ob.duration_ms) / totalBarMS) * 100));
                const obTok = ob.cache_hit_tokens + ob.cache_miss_tokens + ob.output_tokens;
                return (
                  <button
                    type="button"
                    key={ob.obs_id}
                    className={`obs-wf-row ${activeObs?.obs_id === ob.obs_id ? "active" : ""}`}
                    onClick={() => setSelectedObsId(ob.obs_id)}
                  >
                    <div className="obs-wf-label">
                      <span className={`obs-kind-dot kind-${ob.kind}`} />
                      <span className="obs-kind-tag">{kindLabel(ob.kind)}</span>
                      <strong>{ob.name}</strong>
                      {ob.status !== "ok" && <span className="obs-badge err">失败</span>}
                    </div>
                    <div className="obs-wf-track">
                      <div
                        className={`obs-wf-bar kind-${ob.kind}`}
                        style={{ left: `${leftPct}%`, width: `${widthPct}%` }}
                      />
                    </div>
                    <div className="obs-wf-stat">
                      <span>{fmtMs(ob.duration_ms)}</span>
                      {obTok > 0 && <small>{fmtTokens(obTok)} tok</small>}
                    </div>
                  </button>
                );
              })}
            </div>
          </div>

          {activeObs && (
            <div className="obs-inspector">
              <div className="obs-inspector-head">
                <strong>
                  #{activeObs.seq} · {activeObs.name}（{kindLabel(activeObs.kind)}）
                </strong>
                <div className="obs-inspector-meta">
                  <span>耗时 {fmtMs(activeObs.duration_ms)}</span>
                  {activeObs.ttft_ms > 0 && <span>TTFT {fmtMs(activeObs.ttft_ms)}</span>}
                  {activeObs.finish_reason && <span>结束原因：{activeObs.finish_reason}</span>}
                  {activeObs.truncated && <span className="obs-badge warn">已截断（&gt;64KiB）</span>}
                </div>
              </div>
              {activeObs.error_msg && (
                <div className="obs-error-banner">节点错误：{activeObs.error_msg}</div>
              )}

              {formattedInput && (
                <div className="obs-code-block">
                  <div className="obs-code-head">
                    <span>
                      {activeObs.kind === "tool"
                        ? "工具入参 (Arguments)"
                        : activeObs.kind === "context"
                          ? "系统提示词 (System Prompt)"
                          : "输入提示词 / Messages"}
                    </span>
                    <div className="obs-code-actions">
                      <button
                        type="button"
                        className="obs-copy-btn"
                        onClick={() => toggleBlockExpand("in")}
                      >
                        {expandedBlocks.in ? <Minimize2 size={12} /> : <Maximize2 size={12} />}
                        {expandedBlocks.in ? "收起" : "展开"}
                      </button>
                      <button
                        type="button"
                        className="obs-copy-btn"
                        onClick={() => copyBlock("in", activeObs.input_text)}
                      >
                        {copiedKey === "in" ? <Check size={12} /> : <Copy size={12} />}
                        {copiedKey === "in" ? "已复制" : "复制"}
                      </button>
                    </div>
                  </div>
                  <pre className={expandedBlocks.in ? "expanded" : ""}>{formattedInput}</pre>
                </div>
              )}

              {activeObs.reasoning_text && (
                <div className="obs-code-block reasoning">
                  <div className="obs-code-head">
                    <span>思考链 (Reasoning Content)</span>
                    <div className="obs-code-actions">
                      <button
                        type="button"
                        className="obs-copy-btn"
                        onClick={() => toggleBlockExpand("reason")}
                      >
                        {expandedBlocks.reason ? <Minimize2 size={12} /> : <Maximize2 size={12} />}
                        {expandedBlocks.reason ? "收起" : "展开"}
                      </button>
                      <button
                        type="button"
                        className="obs-copy-btn"
                        onClick={() => copyBlock("reason", activeObs.reasoning_text)}
                      >
                        {copiedKey === "reason" ? <Check size={12} /> : <Copy size={12} />}
                        {copiedKey === "reason" ? "已复制" : "复制"}
                      </button>
                    </div>
                  </div>
                  <pre className={expandedBlocks.reason ? "expanded" : ""}>{activeObs.reasoning_text}</pre>
                </div>
              )}

              {formattedOutput && (
                <div className="obs-code-block">
                  <div className="obs-code-head">
                    <span>
                      {activeObs.kind === "tool"
                        ? "工具返回结果 (Observation)"
                        : activeObs.kind === "context"
                          ? "技能与实盘持仓上下文摘要"
                          : "模型响应 (Output)"}
                    </span>
                    <div className="obs-code-actions">
                      <button
                        type="button"
                        className="obs-copy-btn"
                        onClick={() => toggleBlockExpand("out")}
                      >
                        {expandedBlocks.out ? <Minimize2 size={12} /> : <Maximize2 size={12} />}
                        {expandedBlocks.out ? "收起" : "展开"}
                      </button>
                      <button
                        type="button"
                        className="obs-copy-btn"
                        onClick={() => copyBlock("out", activeObs.output_text)}
                      >
                        {copiedKey === "out" ? <Check size={12} /> : <Copy size={12} />}
                        {copiedKey === "out" ? "已复制" : "复制"}
                      </button>
                    </div>
                  </div>
                  <pre className={expandedBlocks.out ? "expanded" : ""}>{formattedOutput}</pre>
                </div>
              )}
            </div>
          )}
        </>
      ) : null}
    </article>
  );
}

/** AI 观测台：基于 DuckDB 呈现对话 Agent（按会话→最新到最老滚动分页）、大师重评、三日票池复核与后台辅助的全链路指标与黑盒检视器。 */
export function ObservabilityPanel({
  masterId,
  masterName,
  onOpenChat,
  onStatsUpdated,
}: ObservabilityProps) {
  const [section, setSection] = useState<ObsSection>("ai");
  const [tab, setTab] = useState<ObsTab>("chat");
  const [days, setDays] = useState<number>(7);
  const [statusFilter, setStatusFilter] = useState<"" | "issue">("");
  const [ratingFilter, setRatingFilter] = useState<"" | "down">("");
  const [keyword, setKeyword] = useState("");
  const [debouncedKeyword, setDebouncedKeyword] = useState("");
  const [refreshTick, setRefreshTick] = useState(0);

  const [statsLoading, setStatsLoading] = useState(false);
  const [listLoading, setListLoading] = useState(false);
  const [listError, setListError] = useState("");

  const [stats, setStats] = useState<TraceStats | null>(null);
  const [sessions, setSessions] = useState<ChatSessionSummary[]>([]);
  const [selectedChatId, setSelectedChatId] = useState<string>("");

  // 对话会话分页状态（按最新 → 最老分页加载）
  const [sessionTurns, setSessionTurns] = useState<LLMTrace[]>([]);
  const [turnsLoading, setTurnsLoading] = useState(false);
  const [turnsLoadingMore, setTurnsLoadingMore] = useState(false);
  const [turnsError, setTurnsError] = useState("");
  const [hasMoreTurns, setHasMoreTurns] = useState(false);
  const [turnDetails, setTurnDetails] = useState<Record<string, TraceDetail>>({});
  const [turnDetailErrors, setTurnDetailErrors] = useState<Record<string, string>>({});
  const [focusedTraceId, setFocusedTraceId] = useState("");

  // 非会话 Tab（大师重评 / 票池复核 / 后台辅助）
  const [flatTraces, setFlatTraces] = useState<LLMTrace[]>([]);
  const [selectedFlatId, setSelectedFlatId] = useState<string>("");
  const [flatDetail, setFlatDetail] = useState<TraceDetail | null>(null);
  const [flatDetailLoading, setFlatDetailLoading] = useState(false);
  const [flatDetailError, setFlatDetailError] = useState("");

  // 手动清理面板
  const [cleanupOpen, setCleanupOpen] = useState(false);
  const [cleanupChoice, setCleanupChoice] = useState<"30d" | "7d" | "tab" | "all">("30d");
  const [cleanupConfirmAll, setCleanupConfirmAll] = useState(false);
  const [cleanupBusy, setCleanupBusy] = useState(false);
  const [cleanupMsg, setCleanupMsg] = useState("");
  const [cleanupErr, setCleanupErr] = useState("");

  const cleanWrapRef = useRef<HTMLDivElement | null>(null);
  const loadMoreRef = useRef<HTMLDivElement | null>(null);
  const turnsAbortRef = useRef<AbortController | null>(null);

  const onStatsUpdatedRef = useRef(onStatsUpdated);
  onStatsUpdatedRef.current = onStatsUpdated;

  const selectedSession = useMemo(
    () => sessions.find((s) => s.chat_id === selectedChatId) || null,
    [sessions, selectedChatId],
  );

  useEffect(() => {
    const timer = window.setTimeout(() => setDebouncedKeyword(keyword.trim()), 250);
    return () => window.clearTimeout(timer);
  }, [keyword]);

  useEffect(() => {
    if (!cleanupMsg) return;
    const timer = window.setTimeout(() => setCleanupMsg(""), 3500);
    return () => window.clearTimeout(timer);
  }, [cleanupMsg]);

  useEffect(() => {
    if (!cleanupOpen) return;
    const onPointerDown = (event: MouseEvent) => {
      if (cleanWrapRef.current && !cleanWrapRef.current.contains(event.target as Node)) {
        setCleanupOpen(false);
        setCleanupConfirmAll(false);
      }
    };
    const onKeyDown = (event: KeyboardEvent) => {
      if (event.key === "Escape") {
        setCleanupOpen(false);
        setCleanupConfirmAll(false);
      }
    };
    document.addEventListener("mousedown", onPointerDown);
    window.addEventListener("keydown", onKeyDown);
    return () => {
      document.removeEventListener("mousedown", onPointerDown);
      window.removeEventListener("keydown", onKeyDown);
    };
  }, [cleanupOpen]);

  // 1：独立拉取大盘 KPI。
  useEffect(() => {
    if (section !== "ai") return;
    const controller = new AbortController();
    setStatsLoading(true);
    const statsQs = new URLSearchParams();
    if (days > 0) statsQs.set("days", String(days));
    if (masterId) statsQs.set("master", masterId);

    fetch(`/api/traces/stats?${statsQs.toString()}`, { signal: controller.signal })
      .then(async (res) => {
        if (!res.ok) throw new Error(await readErrorMessage(res, "读取观测统计失败"));
        return (await res.json()) as TraceStats;
      })
      .then((st) => {
        if (controller.signal.aborted) return;
        setStats(st);
        onStatsUpdatedRef.current?.(st.today_traces || 0, st.today_errors || 0);
      })
      .catch((err: unknown) => {
        if (controller.signal.aborted) return;
        setListError(err instanceof Error ? err.message : "读取观测统计失败");
      })
      .finally(() => {
        if (!controller.signal.aborted) setStatsLoading(false);
      });
    return () => controller.abort();
  }, [days, masterId, refreshTick]);

  // 2：拉取当前 Tab 下的会话列表或扁平 Trace 列表。
  useEffect(() => {
    if (section !== "ai") return;
    const controller = new AbortController();
    setListLoading(true);
    setListError("");

    const qs = new URLSearchParams();
    if (days > 0) qs.set("days", String(days));
    if (masterId) qs.set("master", masterId);
    if (statusFilter) qs.set("status", statusFilter);
    if (ratingFilter) qs.set("rating", ratingFilter);
    if (debouncedKeyword) qs.set("q", debouncedKeyword);

    const listUrl =
      tab === "chat"
        ? `/api/traces/sessions?${qs.toString()}`
        : `/api/traces?scene=${tab}&${qs.toString()}`;

    fetch(listUrl, { signal: controller.signal })
      .then(async (res) => {
        if (!res.ok) throw new Error(await readErrorMessage(res, "读取追踪列表失败"));
        return res.json();
      })
      .then((items: unknown) => {
        if (controller.signal.aborted) return;
        if (tab === "chat") {
          const list = Array.isArray(items) ? (items as ChatSessionSummary[]) : [];
          setSessions(list);
          setSelectedChatId((prev) => {
            if (prev && list.some((s) => s.chat_id === prev)) return prev;
            return list[0]?.chat_id || "";
          });
        } else {
          const list = Array.isArray(items) ? (items as LLMTrace[]) : [];
          setFlatTraces(list);
          setSelectedFlatId((prev) => {
            if (prev && list.some((t) => t.trace_id === prev)) return prev;
            return list[0]?.trace_id || "";
          });
        }
      })
      .catch((err: unknown) => {
        if (controller.signal.aborted) return;
        setListError(err instanceof Error ? err.message : "读取追踪列表失败");
      })
      .finally(() => {
        if (!controller.signal.aborted) setListLoading(false);
      });
    return () => controller.abort();
  }, [days, debouncedKeyword, masterId, ratingFilter, refreshTick, statusFilter, tab]);

  // 批量并发补齐一页对话轮次的步骤明细。
  const fetchTurnDetails = useCallback(async (turns: LLMTrace[], signal: AbortSignal) => {
    await Promise.all(
      turns.map(async (turn) => {
        try {
          const res = await fetch(`/api/traces/${encodeURIComponent(turn.trace_id)}`, { signal });
          if (!res.ok) {
            const msg = await readErrorMessage(res, "加载步骤明细失败");
            if (!signal.aborted) {
              setTurnDetailErrors((prev) => ({ ...prev, [turn.trace_id]: msg }));
            }
            return;
          }
          const d = (await res.json()) as TraceDetail;
          if (!signal.aborted) {
            setTurnDetails((prev) => ({ ...prev, [turn.trace_id]: d }));
          }
        } catch (err: unknown) {
          if (!signal.aborted) {
            setTurnDetailErrors((prev) => ({
              ...prev,
              [turn.trace_id]: err instanceof Error ? err.message : "加载步骤明细失败",
            }));
          }
        }
      }),
    );
  }, []);

  // 3：选中会话时加载首页对话（按最新 → 最老分页）。
  useEffect(() => {
    if (tab !== "chat") return;
    turnsAbortRef.current?.abort();
    if (!selectedChatId) {
      setSessionTurns([]);
      setTurnDetails({});
      setTurnDetailErrors({});
      setTurnsLoading(false);
      setTurnsLoadingMore(false);
      setTurnsError("");
      setHasMoreTurns(false);
      setFocusedTraceId("");
      return;
    }

    const controller = new AbortController();
    turnsAbortRef.current = controller;
    setTurnsLoading(true);
    setTurnsError("");
    setSessionTurns([]);
    setTurnDetails({});
    setTurnDetailErrors({});
    setHasMoreTurns(false);

    const qs = new URLSearchParams({
      scene: "chat",
      chat_id: selectedChatId,
      limit: String(TURN_PAGE_SIZE),
      offset: "0",
    });
    if (statusFilter) qs.set("status", statusFilter);
    if (ratingFilter) qs.set("rating", ratingFilter);

    fetch(`/api/traces?${qs.toString()}`, { signal: controller.signal })
      .then(async (res) => {
        if (!res.ok) throw new Error(await readErrorMessage(res, "加载对话轮次失败"));
        return (await res.json()) as LLMTrace[];
      })
      .then((turns) => {
        if (controller.signal.aborted) return;
        const list = Array.isArray(turns) ? turns : [];
        setSessionTurns(list);
        setHasMoreTurns(list.length === TURN_PAGE_SIZE);
        setFocusedTraceId(list[0]?.trace_id || "");
        void fetchTurnDetails(list, controller.signal);
      })
      .catch((err: unknown) => {
        if (controller.signal.aborted) return;
        setTurnsError(err instanceof Error ? err.message : "加载对话轮次失败");
      })
      .finally(() => {
        if (!controller.signal.aborted) setTurnsLoading(false);
      });

    return () => controller.abort();
  }, [tab, selectedChatId, statusFilter, ratingFilter, refreshTick, fetchTurnDetails]);

  // 加载更早一页对话轮次。
  const loadMoreTurns = useCallback(() => {
    if (tab !== "chat" || !selectedChatId || turnsLoading || turnsLoadingMore || !hasMoreTurns) return;
    const controller = turnsAbortRef.current ?? new AbortController();
    turnsAbortRef.current = controller;
    setTurnsLoadingMore(true);

    const offset = sessionTurns.length;
    const qs = new URLSearchParams({
      scene: "chat",
      chat_id: selectedChatId,
      limit: String(TURN_PAGE_SIZE),
      offset: String(offset),
    });
    if (statusFilter) qs.set("status", statusFilter);
    if (ratingFilter) qs.set("rating", ratingFilter);

    fetch(`/api/traces?${qs.toString()}`, { signal: controller.signal })
      .then(async (res) => {
        if (!res.ok) throw new Error(await readErrorMessage(res, "加载更早轮次失败"));
        return (await res.json()) as LLMTrace[];
      })
      .then((more) => {
        if (controller.signal.aborted) return;
        const list = Array.isArray(more) ? more : [];
        setSessionTurns((prev) => {
          const seen = new Set(prev.map((t) => t.trace_id));
          return [...prev, ...list.filter((t) => !seen.has(t.trace_id))];
        });
        setHasMoreTurns(list.length === TURN_PAGE_SIZE);
        void fetchTurnDetails(list, controller.signal);
      })
      .catch((err: unknown) => {
        if (controller.signal.aborted) return;
        setTurnsError(err instanceof Error ? err.message : "加载更早轮次失败");
      })
      .finally(() => {
        if (!controller.signal.aborted) setTurnsLoadingMore(false);
      });
  }, [tab, selectedChatId, turnsLoading, turnsLoadingMore, hasMoreTurns, sessionTurns.length, statusFilter, ratingFilter, fetchTurnDetails]);

  // 右侧会话流滚动到底部时自动触发下一页加载。
  useEffect(() => {
    const sentinel = loadMoreRef.current;
    if (!sentinel || tab !== "chat" || !hasMoreTurns) return;
    const observer = new IntersectionObserver(
      (entries) => {
        if (entries.some((e) => e.isIntersecting)) {
          loadMoreTurns();
        }
      },
      { rootMargin: "200px 0px" },
    );
    observer.observe(sentinel);
    return () => observer.disconnect();
  }, [tab, hasMoreTurns, loadMoreTurns]);

  // 4：非会话 Tab 选中单条 Trace 时拉取完整步骤。
  useEffect(() => {
    if (tab === "chat") return;
    if (!selectedFlatId) {
      setFlatDetail(null);
      setFlatDetailError("");
      setFlatDetailLoading(false);
      return;
    }
    const controller = new AbortController();
    setFlatDetailLoading(true);
    setFlatDetailError("");

    fetch(`/api/traces/${encodeURIComponent(selectedFlatId)}`, { signal: controller.signal })
      .then(async (res) => {
        if (!res.ok) throw new Error(await readErrorMessage(res, "读取追踪详情失败"));
        return (await res.json()) as TraceDetail;
      })
      .then((d) => {
        if (controller.signal.aborted) return;
        setFlatDetail(d);
      })
      .catch((err: unknown) => {
        if (controller.signal.aborted) return;
        setFlatDetailError(err instanceof Error ? err.message : "读取追踪详情失败");
      })
      .finally(() => {
        if (!controller.signal.aborted) setFlatDetailLoading(false);
      });
    return () => controller.abort();
  }, [tab, selectedFlatId]);

  const handleFeedbackSaved = useCallback((traceId: string, rating: number, note: string) => {
    setSessionTurns((prev) =>
      prev.map((t) => (t.trace_id === traceId ? { ...t, rating, review_note: note } : t)),
    );
    setTurnDetails((prev) => {
      const existing = prev[traceId];
      if (!existing) return prev;
      return {
        ...prev,
        [traceId]: { ...existing, trace: { ...existing.trace, rating, review_note: note } },
      };
    });
    setFlatTraces((prev) =>
      prev.map((t) => (t.trace_id === traceId ? { ...t, rating, review_note: note } : t)),
    );
    setFlatDetail((prev) =>
      prev && prev.trace.trace_id === traceId
        ? { ...prev, trace: { ...prev.trace, rating, review_note: note } }
        : prev,
    );
  }, []);

  function jumpToTurn(traceId: string) {
    setFocusedTraceId(traceId);
    const el = document.getElementById(`obs-trace-${traceId}`);
    el?.scrollIntoView({ behavior: "smooth", block: "start" });
  }

  async function runCleanup() {
    if (cleanupChoice === "all" && !cleanupConfirmAll) {
      setCleanupConfirmAll(true);
      return;
    }
    setCleanupBusy(true);
    setCleanupMsg("");
    setCleanupErr("");
    try {
      let older_than_days = 30;
      let scene = "";
      if (cleanupChoice === "7d") older_than_days = 7;
      else if (cleanupChoice === "tab") {
        older_than_days = 0;
        scene = tab;
      } else if (cleanupChoice === "all") {
        older_than_days = 0;
        scene = "";
      }
      const res = await fetch("/api/traces", {
        method: "DELETE",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ older_than_days, scene }),
      });
      if (!res.ok) {
        throw new Error(await readErrorMessage(res, "清理历史追踪失败"));
      }
      const data = (await res.json()) as { deleted?: number };
      setCleanupMsg(`已手动清理 ${data.deleted || 0} 条记录`);
      setCleanupOpen(false);
      setCleanupConfirmAll(false);
      setSelectedFlatId("");
      setFlatDetail(null);
      setRefreshTick((n) => n + 1);
    } catch (err: unknown) {
      setCleanupErr(err instanceof Error ? err.message : "清理历史追踪失败");
    } finally {
      setCleanupBusy(false);
    }
  }

  const loading = statsLoading || listLoading;
  const totalSessionTurns = selectedSession?.turn_count ?? sessionTurns.length;
  const selectedFlatTrace = useMemo(
    () => flatTraces.find((t) => t.trace_id === selectedFlatId) || null,
    [flatTraces, selectedFlatId],
  );

  return (
    <section className="radar-panel obs-root" aria-label="AI 调用观测台">
      <header className="radar-header">
        <div className="radar-header-title">
          <h1>
            <Activity size={18} />
            系统观测台
          </h1>
          <p className="radar-subtitle">
            {section === "ai"
              ? `当前大师「${masterName}」· 对话 Agent、大师重评、三日票池复核与后台辅助的 Prompt、Skill、Tool、Token 与耗时沉淀在本地 DuckDB。`
              : section === "outcomes"
                ? `当前大师「${masterName}」· 决策信号 T+1/T+3/T+5 盘后自动对账、胜率归因与校准闭环。`
                : "统一数据与时间底座各数据源的实时健康状态、熔断冷却与接口延迟监控。"}
          </p>
        </div>
        {section === "ai" && (
        <div className="radar-actions">
          <div className="obs-seg" role="group" aria-label="统计周期">
            {[
              { v: 1, label: "今日" },
              { v: 7, label: "近 7 天" },
              { v: 30, label: "近 30 天" },
              { v: 0, label: "全部" },
            ].map((opt) => (
              <button
                key={opt.v}
                type="button"
                className={days === opt.v ? "active" : ""}
                onClick={() => setDays(opt.v)}
              >
                {opt.label}
              </button>
            ))}
          </div>
          <button
            type="button"
            className="radar-btn secondary"
            disabled={loading}
            onClick={() => setRefreshTick((n) => n + 1)}
          >
            <RefreshCw size={14} className={loading ? "spin" : ""} />
            刷新
          </button>
          <div className="obs-clean-wrap" ref={cleanWrapRef}>
            <button
              type="button"
              className="radar-btn ghost obs-btn-danger"
              onClick={() => {
                setCleanupOpen((v) => !v);
                setCleanupConfirmAll(false);
                setCleanupErr("");
              }}
            >
              <Trash2 size={14} />
              手动清理
            </button>
            {cleanupOpen && (
              <div className="obs-clean-pop" role="dialog" aria-label="手动清理历史追踪">
                <div className="obs-clean-title">手动清理历史追踪（不自动过期）</div>
                <label className="obs-clean-opt">
                  <input
                    type="radio"
                    checked={cleanupChoice === "30d"}
                    onChange={() => { setCleanupChoice("30d"); setCleanupConfirmAll(false); }}
                  />
                  清理 30 天前记录
                </label>
                <label className="obs-clean-opt">
                  <input
                    type="radio"
                    checked={cleanupChoice === "7d"}
                    onChange={() => { setCleanupChoice("7d"); setCleanupConfirmAll(false); }}
                  />
                  清理 7 天前记录
                </label>
                <label className="obs-clean-opt">
                  <input
                    type="radio"
                    checked={cleanupChoice === "tab"}
                    onChange={() => { setCleanupChoice("tab"); setCleanupConfirmAll(false); }}
                  />
                  清空当前 Tab 全部记录
                </label>
                <label className="obs-clean-opt">
                  <input
                    type="radio"
                    checked={cleanupChoice === "all"}
                    onChange={() => { setCleanupChoice("all"); setCleanupConfirmAll(false); }}
                  />
                  清空 DuckDB 全部追踪记录
                </label>
                {cleanupConfirmAll && (
                  <div className="obs-clean-warn">该操作不可撤销，再次点击确认清空全部追踪。</div>
                )}
                {cleanupErr && <div className="obs-clean-warn">{cleanupErr}</div>}
                <div className="obs-clean-foot">
                  <button
                    type="button"
                    className="radar-btn ghost"
                    onClick={() => { setCleanupOpen(false); setCleanupConfirmAll(false); }}
                  >
                    取消
                  </button>
                  <button
                    type="button"
                    className="radar-btn obs-btn-danger-solid"
                    disabled={cleanupBusy}
                    onClick={() => void runCleanup()}
                  >
                    {cleanupBusy ? "清理中…" : cleanupConfirmAll ? "确认清空全部" : "确认清理"}
                  </button>
                </div>
              </div>
            )}
          </div>
        </div>
        )}
      </header>

      {/* 顶层一级视图切换：AI 观测 / 后验绩效 / 数据源健康 */}
      <div className="radar-track-tabs obs-tabs" role="tablist" style={{ marginBottom: "12px" }}>
        <button
          type="button"
          role="tab"
          aria-selected={section === "ai"}
          className={section === "ai" ? "active" : ""}
          onClick={() => setSection("ai")}
        >
          AI 观测 <small>{stats?.total_traces ?? 0}</small>
        </button>
        <button
          type="button"
          role="tab"
          aria-selected={section === "outcomes"}
          className={section === "outcomes" ? "active" : ""}
          onClick={() => setSection("outcomes")}
        >
          后验绩效 <small>T+1/3/5</small>
        </button>
        <button
          type="button"
          role="tab"
          aria-selected={section === "health"}
          className={section === "health" ? "active" : ""}
          onClick={() => setSection("health")}
        >
          数据源健康
        </button>
      </div>

      {section === "outcomes" ? (
        <OutcomesPanel masterId={masterId} />
      ) : section === "health" ? (
        <MarketHealthPanel />
      ) : (
      <>

      {cleanupMsg && (
        <div className="radar-notice info pool-notice-dismiss" role="status">
          <span>{cleanupMsg}</span>
          <button type="button" aria-label="关闭提示" onClick={() => setCleanupMsg("")}><X size={13} /></button>
        </div>
      )}
      {listError && (
        <div className="radar-notice error" role="alert">
          <span>{listError}</span>
          <button type="button" className="radar-btn secondary" onClick={() => setRefreshTick((n) => n + 1)}>重试</button>
        </div>
      )}

      {/* KPI 指标条 */}
      <div className="obs-kpis">
        <div className="obs-kpi">
          <span className="obs-kpi-label">总调用 / 成功率</span>
          <div className="obs-kpi-val">
            <span className="obs-kpi-main">{stats?.total_traces ?? 0} 次</span>
            <span className="obs-kpi-sep">/</span>
            <span className={`obs-kpi-sub ${(stats?.error_count ?? 0) > 0 ? "warn" : "ok"}`}>
              {stats ? `${stats.success_rate.toFixed(1)}%` : "--"}
            </span>
          </div>
          <small>
            异常/降级 {stats?.error_count ?? 0} 次 · 今日 {stats?.today_traces ?? 0} 次
          </small>
        </div>
        <div className="obs-kpi">
          <span className="obs-kpi-label">Token 消耗 / 估算费用</span>
          <div className="obs-kpi-val">
            <span className="obs-kpi-main">{fmtTokens(stats?.total_tokens ?? 0)}</span>
            <span className="obs-kpi-sep">/</span>
            <span className="obs-kpi-sub ok">{fmtRMB(stats?.total_cost_rmb ?? 0)}</span>
          </div>
          <small>
            输入 {fmtTokens((stats?.cache_hit_tokens ?? 0) + (stats?.cache_miss_tokens ?? 0))} · 输出{" "}
            {fmtTokens(stats?.output_tokens ?? 0)}
          </small>
        </div>
        <div className="obs-kpi">
          <span className="obs-kpi-label">前缀缓存命中率</span>
          <div className="obs-kpi-val">
            <span className="obs-kpi-main">
              {stats ? `${stats.cache_hit_rate.toFixed(1)}%` : "--"}
            </span>
          </div>
          <small>
            命中 {fmtTokens(stats?.cache_hit_tokens ?? 0)} · 未命中{" "}
            {fmtTokens(stats?.cache_miss_tokens ?? 0)}
          </small>
        </div>
        <div className="obs-kpi">
          <span className="obs-kpi-label">平均首字 / 总耗时</span>
          <div className="obs-kpi-val">
            <span className="obs-kpi-main">{fmtMs(stats?.avg_ttft_ms ?? 0)}</span>
            <span className="obs-kpi-sep">/</span>
            <span className="obs-kpi-sub">{fmtMs(stats?.avg_total_ms ?? 0)}</span>
          </div>
          <small>TTFT 仅统计流式对话请求</small>
        </div>
        <div className="obs-kpi">
          <span className="obs-kpi-label">工具调用总计</span>
          <div className="obs-kpi-val">
            <span className="obs-kpi-main">{stats?.total_tool_calls ?? 0} 次</span>
          </div>
          <small>
            会话 {stats?.chat_session_cnt ?? 0} · 重评 {stats?.radar_ai_count ?? 0} · 票池 {stats?.pool_ai_count ?? 0}
          </small>
        </div>
      </div>

      {/* Tab 切换与筛选栏 */}
      <div className="obs-toolbar">
        <div className="radar-track-tabs obs-tabs" role="tablist">
          <button
            type="button"
            role="tab"
            aria-selected={tab === "chat"}
            className={tab === "chat" ? "active" : ""}
            onClick={() => setTab("chat")}
          >
            对话 Agent <small>{stats?.chat_session_cnt ?? 0} 会话 · {stats?.chat_count ?? 0} 轮</small>
          </button>
          <button
            type="button"
            role="tab"
            aria-selected={tab === "radar_ai"}
            className={tab === "radar_ai" ? "active" : ""}
            onClick={() => setTab("radar_ai")}
          >
            大师重评 <small>{stats?.radar_ai_count ?? 0}</small>
          </button>
          <button
            type="button"
            role="tab"
            aria-selected={tab === "pool_ai"}
            className={tab === "pool_ai" ? "active" : ""}
            onClick={() => setTab("pool_ai")}
          >
            票池复核 <small>{stats?.pool_ai_count ?? 0}</small>
          </button>
          <button
            type="button"
            role="tab"
            aria-selected={tab === "aux"}
            className={tab === "aux" ? "active" : ""}
            onClick={() => setTab("aux")}
          >
            后台辅助 <small>{stats?.aux_count ?? 0}</small>
          </button>
        </div>

        <div className="obs-filters">
          <button
            type="button"
            className={`obs-chip ${statusFilter === "issue" ? "active" : ""}`}
            aria-pressed={statusFilter === "issue"}
            onClick={() => setStatusFilter((v) => (v === "issue" ? "" : "issue"))}
          >
            <AlertTriangle size={12} /> 仅异常/降级
          </button>
          <button
            type="button"
            className={`obs-chip ${ratingFilter === "down" ? "active" : ""}`}
            aria-pressed={ratingFilter === "down"}
            onClick={() => setRatingFilter((v) => (v === "down" ? "" : "down"))}
          >
            <ThumbsDown size={12} /> 仅差评
          </button>
          <label className="obs-search">
            <Search size={13} />
            <input
              aria-label="搜索追踪记录"
              placeholder="搜标题 / 股票 / 提问…"
              value={keyword}
              onChange={(e) => setKeyword(e.target.value)}
            />
            {keyword && (
              <button type="button" className="pool-search-clear" aria-label="清空搜索" onClick={() => setKeyword("")}>
                <X size={12} />
              </button>
            )}
          </label>
        </div>
      </div>

      {/* 主体：两栏 Trace 检视器 */}
      <div className="obs-body">
        {tab === "chat" ? (
          <div className="obs-col obs-sessions">
            <div className="obs-col-head">
              <span>对话会话（{sessions.length}）</span>
              <span className="obs-col-hint">最新 → 最老</span>
            </div>
            {listLoading && sessions.length === 0 ? (
              <div className="obs-empty">正在加载会话列表…</div>
            ) : sessions.length === 0 ? (
              <div className="obs-empty">暂无对话追踪记录，发一条消息给大师即可自动记录。</div>
            ) : (
              <div className="obs-list">
                {sessions.map((s) => {
                  const expanded = selectedChatId === s.chat_id;
                  return (
                    <div key={s.chat_id} className={`obs-session-group ${expanded ? "expanded" : ""}`}>
                      <div className={`obs-session-head ${expanded ? "active" : ""}`}>
                        <button
                          type="button"
                          className="obs-session-trigger"
                          aria-expanded={expanded}
                          onClick={() => setSelectedChatId((prev) => (prev === s.chat_id ? "" : s.chat_id))}
                        >
                          <div className="obs-item-top">
                            {expanded ? (
                              <ChevronDown size={13} className="obs-chev" />
                            ) : (
                              <ChevronRight size={13} className="obs-chev" />
                            )}
                            <strong title={s.chat_title}>{s.chat_title || "未命名会话"}</strong>
                            <span className="obs-turn-pill">{s.turn_count} 轮</span>
                          </div>
                          <div className="obs-item-meta">
                            {s.stock_code && (
                              <span className="obs-stock-tag">
                                {s.stock_name || s.stock_code}
                              </span>
                            )}
                            <span>{fmtTokens(s.total_tokens)}</span>
                            <span>{fmtRMB(s.total_cost_rmb)}</span>
                            <span>缓存 {s.cache_hit_rate.toFixed(0)}%</span>
                            {s.error_count > 0 && (
                              <span className="obs-badge err">异常 {s.error_count}</span>
                            )}
                            {s.down_count > 0 && (
                              <span className="obs-badge warn">👎 {s.down_count}</span>
                            )}
                          </div>
                        </button>
                        {!s.chat_id.startsWith("adhoc-") && (
                          <button
                            type="button"
                            className="obs-open-chat-ic"
                            title="打开原对话"
                            onClick={() => onOpenChat(s.chat_id)}
                          >
                            <ExternalLink size={13} />
                          </button>
                        )}
                      </div>

                      {expanded && (
                        <div className="obs-turn-tree">
                          {turnsLoading ? (
                            <div className="obs-turn-empty">加载轮次中…</div>
                          ) : turnsError ? (
                            <div className="obs-turn-empty obs-turn-err">{turnsError}</div>
                          ) : sessionTurns.length === 0 ? (
                            <div className="obs-turn-empty">当前筛选条件下无匹配轮次</div>
                          ) : (
                            <>
                              {sessionTurns.map((t, idx) => {
                                const sb = statusBadge(t.status);
                                const turnNo = Math.max(1, totalSessionTurns - idx);
                                const activeTurn = focusedTraceId === t.trace_id;
                                return (
                                  <button
                                    type="button"
                                    key={t.trace_id}
                                    className={`obs-turn-row ${activeTurn ? "active" : ""}`}
                                    onClick={() => jumpToTurn(t.trace_id)}
                                  >
                                    <div className="obs-turn-line1">
                                      <span className="obs-turn-num">#{turnNo}</span>
                                      <span className="obs-turn-q" title={t.input_preview}>
                                        {t.input_preview || "（无输入摘要）"}
                                      </span>
                                      <span className={`obs-dot ${sb.cls}`} title={sb.text} />
                                    </div>
                                    <div className="obs-turn-line2">
                                      <span>{fmtMs(t.total_ms)}</span>
                                      <span>{fmtTokens(t.total_tokens)}</span>
                                      {t.tool_call_cnt > 0 && <span>{t.tool_call_cnt}工具</span>}
                                      {t.rating > 0 && <span>👍</span>}
                                      {t.rating < 0 && <span>👎</span>}
                                      <span className="obs-turn-time">{t.started_at.slice(11, 16)}</span>
                                    </div>
                                  </button>
                                );
                              })}
                              {hasMoreTurns && (
                                <button
                                  type="button"
                                  className="obs-turn-more"
                                  disabled={turnsLoadingMore}
                                  onClick={loadMoreTurns}
                                >
                                  {turnsLoadingMore ? "加载更早轮次…" : "加载更早轮次"}
                                </button>
                              )}
                            </>
                          )}
                        </div>
                      )}
                    </div>
                  );
                })}
              </div>
            )}
          </div>
        ) : (
          <div className="obs-col obs-flat">
            <div className="obs-col-head">
              {tab === "radar_ai"
                ? `大师重评记录（${flatTraces.length}）`
                : tab === "pool_ai"
                  ? `票池形态复核记录（${flatTraces.length}）`
                  : `后台辅助记录（${flatTraces.length}）`}
            </div>
            {listLoading && flatTraces.length === 0 ? (
              <div className="obs-empty">正在加载追踪记录…</div>
            ) : flatTraces.length === 0 ? (
              <div className="obs-empty">
                {tab === "radar_ai"
                  ? "暂无大师重评记录，去实战看板点击「大师重评」后即可在此查看。"
                  : tab === "pool_ai"
                    ? "暂无三日票池复核记录，去三日票池点击「AI 形态复核」后即可在此查看。"
                    : "暂无长会话压缩或原文摘录记录。"}
              </div>
            ) : (
              <div className="obs-list">
                {flatTraces.map((t) => {
                  const sb = statusBadge(t.status);
                  return (
                    <button
                      type="button"
                      key={t.trace_id}
                      className={`obs-trace-item ${selectedFlatId === t.trace_id ? "active" : ""}`}
                      onClick={() => setSelectedFlatId(t.trace_id)}
                    >
                      <div className="obs-item-top">
                        <strong>{t.chat_title || (t.scene === "compact" ? "长会话摘要压缩" : t.scene === "pool_ai" ? "三日票池形态复核" : "原文摘录")}</strong>
                        <span className={`obs-badge ${sb.cls}`}>{sb.text}</span>
                      </div>
                      <div className="obs-item-preview">{t.input_preview || t.output_preview}</div>
                      <div className="obs-item-meta">
                        <span>{fmtTokens(t.total_tokens)} tok</span>
                        <span>{fmtRMB(t.est_cost_rmb)}</span>
                        <span>缓存 {t.cache_hit_rate.toFixed(0)}%</span>
                        <span>{fmtMs(t.total_ms)}</span>
                      </div>
                      <div className="obs-item-time">{t.started_at}</div>
                    </button>
                  );
                })}
              </div>
            )}
          </div>
        )}

        {/* 右侧：会话全量对话流（最新 → 最老，滚动分页）或单条 Trace 详情 */}
        <div className="obs-detail-pane">
          {tab === "chat" ? (
            !selectedChatId ? (
              <div className="obs-detail-card">
                <div className="obs-empty">请在左侧选择一个对话会话，查看该会话按最新到最老排列的全部对话链路。</div>
              </div>
            ) : turnsLoading ? (
              <div className="obs-detail-card">
                <div className="obs-empty">正在加载会话对话详情…</div>
              </div>
            ) : turnsError && sessionTurns.length === 0 ? (
              <div className="obs-detail-card">
                <div className="obs-empty">
                  <p className="obs-turn-err">{turnsError}</p>
                  <button type="button" className="radar-btn secondary" onClick={() => setRefreshTick((n) => n + 1)}>
                    重新加载
                  </button>
                </div>
              </div>
            ) : sessionTurns.length === 0 ? (
              <div className="obs-detail-card">
                <div className="obs-empty">当前筛选条件下该会话无匹配对话记录。</div>
              </div>
            ) : (
              <div className="obs-detail-stream">
                {selectedSession && (
                  <div className="obs-stream-banner">
                    <div className="obs-stream-title">
                      <strong>{selectedSession.chat_title || "未命名会话"}</strong>
                      {selectedSession.stock_code && (
                        <span className="obs-stock-tag">{selectedSession.stock_name || selectedSession.stock_code}</span>
                      )}
                      <small>
                        共 {selectedSession.turn_count} 轮（已加载 {sessionTurns.length} 轮，最新 → 最老）
                      </small>
                    </div>
                    {!selectedSession.chat_id.startsWith("adhoc-") && (
                      <button
                        type="button"
                        className="radar-btn ghost"
                        onClick={() => onOpenChat(selectedSession.chat_id)}
                      >
                        <ExternalLink size={13} /> 打开原对话
                      </button>
                    )}
                  </div>
                )}

                {sessionTurns.map((turn, idx) => {
                  const turnNo = Math.max(1, totalSessionTurns - idx);
                  return (
                    <TraceDetailCard
                      key={turn.trace_id}
                      trace={turn}
                      detail={turnDetails[turn.trace_id]}
                      loading={!turnDetails[turn.trace_id] && !turnDetailErrors[turn.trace_id]}
                      error={turnDetailErrors[turn.trace_id]}
                      turnLabel={`#${turnNo}`}
                      highlighted={focusedTraceId === turn.trace_id}
                      onFeedbackSaved={handleFeedbackSaved}
                    />
                  );
                })}

                <div ref={loadMoreRef} className="obs-stream-foot">
                  {turnsLoadingMore ? (
                    <span className="obs-muted">正在加载更早对话…</span>
                  ) : hasMoreTurns ? (
                    <button type="button" className="radar-btn secondary" onClick={loadMoreTurns}>
                      加载更早对话
                    </button>
                  ) : (
                    <span className="obs-muted">已展示该会话全部 {sessionTurns.length} 轮对话</span>
                  )}
                </div>
              </div>
            )
          ) : flatDetailLoading && !flatDetail ? (
            <div className="obs-detail-card">
              <div className="obs-empty">正在加载全链路步骤明细…</div>
            </div>
          ) : flatDetailError && !flatDetail ? (
            <div className="obs-detail-card">
              <div className="obs-empty">
                <p className="obs-turn-err">{flatDetailError}</p>
                <button type="button" className="radar-btn secondary" onClick={() => setRefreshTick((n) => n + 1)}>
                  重新加载
                </button>
              </div>
            </div>
          ) : !selectedFlatTrace ? (
            <div className="obs-detail-card">
              <div className="obs-empty">请在左侧选择一条调用记录，展开查看提示词、工具调用、思考链与响应详情。</div>
            </div>
          ) : (
            <TraceDetailCard
              trace={selectedFlatTrace}
              detail={flatDetail ?? undefined}
              loading={flatDetailLoading}
              error={flatDetailError}
              onFeedbackSaved={handleFeedbackSaved}
            />
          )}
        </div>
      </div>
      </>
      )}
    </section>
  );
}
