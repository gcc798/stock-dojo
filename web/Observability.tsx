import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import {
  Activity,
  AlertTriangle,
  Check,
  ChevronDown,
  ChevronRight,
  Clock,
  Copy,
  ExternalLink,
  RefreshCw,
  Search,
  Sparkles,
  ThumbsDown,
  ThumbsUp,
  Trash2,
  Wrench,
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

type ObsTab = "chat" | "radar_ai" | "aux";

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

/** AI 观测台：基于 DuckDB 呈现对话 Agent（按会话→多轮）、大师重评与后台辅助的全链路指标与黑盒检视器。 */
export function ObservabilityPanel({
  masterId,
  masterName,
  onOpenChat,
  onStatsUpdated,
}: ObservabilityProps) {
  const [tab, setTab] = useState<ObsTab>("chat");
  const [days, setDays] = useState<number>(7);
  const [statusFilter, setStatusFilter] = useState<"" | "issue">("");
  const [ratingFilter, setRatingFilter] = useState<"" | "down">("");
  const [keyword, setKeyword] = useState("");
  const [loading, setLoading] = useState(false);

  const [stats, setStats] = useState<TraceStats | null>(null);
  const [sessions, setSessions] = useState<ChatSessionSummary[]>([]);
  const [selectedChatId, setSelectedChatId] = useState<string>("");
  const [sessionTurns, setSessionTurns] = useState<LLMTrace[]>([]);
  const [flatTraces, setFlatTraces] = useState<LLMTrace[]>([]);
  const [selectedTraceId, setSelectedTraceId] = useState<string>("");
  const [detail, setDetail] = useState<TraceDetail | null>(null);
  const [detailLoading, setDetailLoading] = useState(false);
  const [selectedObsId, setSelectedObsId] = useState<string>("");

  // 人工复盘状态
  const [fbRating, setFbRating] = useState<number>(0);
  const [fbNote, setFbNote] = useState<string>("");
  const [fbSaved, setFbSaved] = useState(false);

  // 复制提示 & 手动清理面板
  const [copiedKey, setCopiedKey] = useState("");
  const [cleanupOpen, setCleanupOpen] = useState(false);
  const [cleanupChoice, setCleanupChoice] = useState<"30d" | "7d" | "tab" | "all">("30d");
  const [cleanupBusy, setCleanupBusy] = useState(false);
  const [cleanupMsg, setCleanupMsg] = useState("");

  // 用 ref 持有回调，避免父组件重渲染产生新函数引用导致 useEffect 无限循环拉取接口。
  const onStatsUpdatedRef = useRef(onStatsUpdated);
  onStatsUpdatedRef.current = onStatsUpdated;

  const loadAll = useCallback(async () => {
    setLoading(true);
    try {
      const qs = new URLSearchParams();
      if (days > 0) qs.set("days", String(days));
      if (masterId) qs.set("master", masterId);
      if (statusFilter) qs.set("status", statusFilter);
      if (ratingFilter) qs.set("rating", ratingFilter);
      if (keyword.trim()) qs.set("q", keyword.trim());

      const statsQs = new URLSearchParams();
      if (days > 0) statsQs.set("days", String(days));
      if (masterId) statsQs.set("master", masterId);

      const listUrl =
        tab === "chat"
          ? `/api/traces/sessions?${qs.toString()}`
          : `/api/traces?scene=${tab}&${qs.toString()}`;

      const [statsRes, listRes] = await Promise.all([
        fetch(`/api/traces/stats?${statsQs.toString()}`),
        fetch(listUrl),
      ]);
      if (statsRes.ok) {
        const st: TraceStats = await statsRes.json();
        setStats(st);
        onStatsUpdatedRef.current?.(st.today_traces || 0, st.today_errors || 0);
      }
      if (listRes.ok) {
        if (tab === "chat") {
          const items: ChatSessionSummary[] = await listRes.json();
          setSessions(items || []);
          setSelectedChatId((prev) => {
            if (prev && items.some((s) => s.chat_id === prev)) return prev;
            return items[0]?.chat_id || "";
          });
        } else {
          const items: LLMTrace[] = await listRes.json();
          setFlatTraces(items || []);
          setSelectedTraceId((prev) => {
            if (prev && items.some((t) => t.trace_id === prev)) return prev;
            return items[0]?.trace_id || "";
          });
        }
      }
    } finally {
      setLoading(false);
    }
  }, [days, keyword, masterId, ratingFilter, statusFilter, tab]);

  useEffect(() => {
    void loadAll();
  }, [loadAll]);

  // 对话 Agent Tab：选中某个会话时拉取该会话下的连续多轮对话
  useEffect(() => {
    if (tab !== "chat") return;
    if (!selectedChatId) {
      setSessionTurns([]);
      setSelectedTraceId("");
      return;
    }
    let cancelled = false;
    (async () => {
      const qs = new URLSearchParams({
        scene: "chat",
        chat_id: selectedChatId,
        limit: "200",
      });
      if (statusFilter) qs.set("status", statusFilter);
      if (ratingFilter) qs.set("rating", ratingFilter);
      const res = await fetch(`/api/traces?${qs.toString()}`);
      if (!res.ok || cancelled) return;
      const turns: LLMTrace[] = await res.json();
      if (cancelled) return;
      setSessionTurns(turns || []);
      setSelectedTraceId((prev) => {
        if (prev && turns.some((t) => t.trace_id === prev)) return prev;
        return turns.length > 0 ? turns[turns.length - 1].trace_id : "";
      });
    })();
    return () => {
      cancelled = true;
    };
  }, [tab, selectedChatId, statusFilter, ratingFilter]);

  // 选中单条 Trace 时拉取完整步骤 Observations
  useEffect(() => {
    if (!selectedTraceId) {
      setDetail(null);
      setSelectedObsId("");
      return;
    }
    let cancelled = false;
    setDetailLoading(true);
    (async () => {
      try {
        const res = await fetch(`/api/traces/${encodeURIComponent(selectedTraceId)}`);
        if (!res.ok || cancelled) return;
        const d: TraceDetail = await res.json();
        if (cancelled) return;
        setDetail(d);
        setFbRating(d.trace.rating || 0);
        setFbNote(d.trace.review_note || "");
        setFbSaved(false);
        // 默认优先高亮最后一个 LLM 推理节点，方便直接查看 Prompt 与响应。
        const lastLLM = [...(d.observations || [])].reverse().find((o) => o.kind === "llm");
        setSelectedObsId(lastLLM?.obs_id || d.observations?.[0]?.obs_id || "");
      } finally {
        if (!cancelled) setDetailLoading(false);
      }
    })();
    return () => {
      cancelled = true;
    };
  }, [selectedTraceId]);

  const activeObs = useMemo(() => {
    if (!detail?.observations?.length) return null;
    return detail.observations.find((o) => o.obs_id === selectedObsId) || detail.observations[0];
  }, [detail, selectedObsId]);

  async function saveFeedback(nextRating: number, nextNote: string) {
    if (!detail) return;
    setFbRating(nextRating);
    setFbNote(nextNote);
    const res = await fetch(`/api/traces/${encodeURIComponent(detail.trace.trace_id)}/feedback`, {
      method: "PUT",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ rating: nextRating, note: nextNote }),
    });
    if (res.ok) {
      setFbSaved(true);
      setTimeout(() => setFbSaved(false), 1800);
      // 同步本地列表中的评分角标
      setSessionTurns((prev) =>
        prev.map((t) =>
          t.trace_id === detail.trace.trace_id
            ? { ...t, rating: nextRating, review_note: nextNote }
            : t,
        ),
      );
      setFlatTraces((prev) =>
        prev.map((t) =>
          t.trace_id === detail.trace.trace_id
            ? { ...t, rating: nextRating, review_note: nextNote }
            : t,
        ),
      );
    }
  }

  async function runCleanup() {
    setCleanupBusy(true);
    setCleanupMsg("");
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
      if (res.ok) {
        const data = await res.json();
        setCleanupMsg(`已手动清理 ${data.deleted || 0} 条记录`);
        setCleanupOpen(false);
        setSelectedTraceId("");
        setDetail(null);
        await loadAll();
      }
    } finally {
      setCleanupBusy(false);
    }
  }

  function copyBlock(key: string, text: string) {
    if (!text) return;
    void navigator.clipboard?.writeText(text);
    setCopiedKey(key);
    setTimeout(() => setCopiedKey(""), 1500);
  }

  const totalBarMS = Math.max(detail?.trace.total_ms || 1, 1);

  return (
    <section className="obs-root">
      <div className="obs-head">
        <div>
          <h1>
            <Activity size={20} />
            AI 调用观测台
          </h1>
          <p>
            当前大师「{masterName}」· 所有对话、大师重评与后台压缩的 Prompt、Skill、Tool、Token 与耗时均沉淀在本地 DuckDB，支持按会话回放与手动清理。
          </p>
        </div>
        <div className="obs-head-actions">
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
            className="obs-btn"
            disabled={loading}
            onClick={() => void loadAll()}
          >
            <RefreshCw size={14} className={loading ? "spin" : ""} />
            刷新
          </button>
          <div className="obs-clean-wrap">
            <button
              type="button"
              className="obs-btn danger"
              onClick={() => {
                setCleanupOpen((v) => !v);
                setCleanupMsg("");
              }}
            >
              <Trash2 size={14} />
              手动清理
            </button>
            {cleanupOpen && (
              <div className="obs-clean-pop">
                <div className="obs-clean-title">手动清理历史追踪（不自动过期）</div>
                <label className="obs-clean-opt">
                  <input
                    type="radio"
                    checked={cleanupChoice === "30d"}
                    onChange={() => setCleanupChoice("30d")}
                  />
                  清理 30 天前记录
                </label>
                <label className="obs-clean-opt">
                  <input
                    type="radio"
                    checked={cleanupChoice === "7d"}
                    onChange={() => setCleanupChoice("7d")}
                  />
                  清理 7 天前记录
                </label>
                <label className="obs-clean-opt">
                  <input
                    type="radio"
                    checked={cleanupChoice === "tab"}
                    onChange={() => setCleanupChoice("tab")}
                  />
                  清空当前 Tab 全部记录
                </label>
                <label className="obs-clean-opt">
                  <input
                    type="radio"
                    checked={cleanupChoice === "all"}
                    onChange={() => setCleanupChoice("all")}
                  />
                  清空 DuckDB 全部追踪记录
                </label>
                <div className="obs-clean-foot">
                  <button
                    type="button"
                    className="obs-btn"
                    onClick={() => setCleanupOpen(false)}
                  >
                    取消
                  </button>
                  <button
                    type="button"
                    className="obs-btn danger-solid"
                    disabled={cleanupBusy}
                    onClick={() => void runCleanup()}
                  >
                    {cleanupBusy ? "清理中…" : "确认清理"}
                  </button>
                </div>
              </div>
            )}
          </div>
        </div>
      </div>

      {cleanupMsg && <div className="obs-toast">{cleanupMsg}</div>}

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
            会话 {stats?.chat_session_cnt ?? 0} 个 · 重评 {stats?.radar_ai_count ?? 0} 次
          </small>
        </div>
      </div>

      {/* Tab 切换与筛选栏 */}
      <div className="obs-toolbar">
        <div className="obs-tabs" role="tablist">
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
            onClick={() => setStatusFilter((v) => (v === "issue" ? "" : "issue"))}
          >
            <AlertTriangle size={12} /> 仅异常/降级
          </button>
          <button
            type="button"
            className={`obs-chip ${ratingFilter === "down" ? "active" : ""}`}
            onClick={() => setRatingFilter((v) => (v === "down" ? "" : "down"))}
          >
            <ThumbsDown size={12} /> 仅差评
          </button>
          <label className="obs-search">
            <Search size={13} />
            <input
              placeholder="搜标题 / 股票 / 提问…"
              value={keyword}
              onChange={(e) => setKeyword(e.target.value)}
            />
          </label>
        </div>
      </div>

      {/* 主体：统一两栏布局（左侧会话树/记录列表 + 右侧全链路检视器） */}
      <div className="obs-body">
        {tab === "chat" ? (
          <aside className="obs-col obs-sessions">
            <div className="obs-col-head">
              <span>对话会话（{sessions.length}）</span>
              <span className="obs-col-hint">点击会话展开各轮</span>
            </div>
            {sessions.length === 0 ? (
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
                          onClick={() => setSelectedChatId(s.chat_id)}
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
                          {sessionTurns.length === 0 ? (
                            <div className="obs-turn-empty">加载轮次中…</div>
                          ) : (
                            sessionTurns.map((t, idx) => {
                              const sb = statusBadge(t.status);
                              const activeTurn = selectedTraceId === t.trace_id;
                              return (
                                <button
                                  type="button"
                                  key={t.trace_id}
                                  className={`obs-turn-row ${activeTurn ? "active" : ""}`}
                                  onClick={() => setSelectedTraceId(t.trace_id)}
                                >
                                  <div className="obs-turn-line1">
                                    <span className="obs-turn-num">#{idx + 1}</span>
                                    <span className="obs-turn-q" title={t.input_preview}>
                                      {t.input_preview || "（无输入摘要）"}
                                    </span>
                                    <span className={`obs-dot ${sb.cls}`} title={sb.text} />
                                  </div>
                                  <div className="obs-turn-line2">
                                    <span>{fmtMs(t.total_ms)}</span>
                                    <span>TTFT {fmtMs(t.ttft_ms)}</span>
                                    <span>{fmtTokens(t.total_tokens)}</span>
                                    {t.tool_call_cnt > 0 && <span>{t.tool_call_cnt} 工具</span>}
                                    {t.rating > 0 && <span>👍</span>}
                                    {t.rating < 0 && <span>👎</span>}
                                    <span className="obs-turn-time">{t.started_at.slice(11, 16)}</span>
                                  </div>
                                </button>
                              );
                            })
                          )}
                        </div>
                      )}
                    </div>
                  );
                })}
              </div>
            )}
          </aside>
        ) : (
          /* 大师重评 / 后台辅助：单列列表 */
          <aside className="obs-col obs-flat">
            <div className="obs-col-head">
              {tab === "radar_ai" ? `大师重评记录（${flatTraces.length}）` : `后台辅助记录（${flatTraces.length}）`}
            </div>
            {flatTraces.length === 0 ? (
              <div className="obs-empty">
                {tab === "radar_ai"
                  ? "暂无大师重评记录，去实战看板点击「大师重评」后即可在此查看。"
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
                      className={`obs-trace-item ${selectedTraceId === t.trace_id ? "active" : ""}`}
                      onClick={() => setSelectedTraceId(t.trace_id)}
                    >
                      <div className="obs-item-top">
                        <strong>{t.chat_title || (t.scene === "compact" ? "长会话摘要压缩" : "原文摘录")}</strong>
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
          </aside>
        )}

        {/* 右侧：Trace 详情与 Waterfall 时间轴 */}
        <div className="obs-detail">
          {detailLoading ? (
            <div className="obs-empty">正在加载全链路步骤明细…</div>
          ) : !detail ? (
            <div className="obs-empty">请在左侧选择一条调用记录，展开查看提示词、工具调用、思考链与响应详情。</div>
          ) : (
            <>
              <div className="obs-detail-head">
                <div className="obs-detail-title-row">
                  <span className={`obs-badge ${statusBadge(detail.trace.status).cls}`}>
                    {statusBadge(detail.trace.status).text}
                  </span>
                  <h2>{detail.trace.chat_title || detail.trace.input_preview || detail.trace.trace_id}</h2>
                </div>
                <div className="obs-detail-meta">
                  <span>模型：{detail.trace.provider}/{detail.trace.model || "-"}</span>
                  {detail.trace.thinking && <span className="obs-pill-accent">思考模式</span>}
                  <span><Clock size={12} /> 总计 {fmtMs(detail.trace.total_ms)}</span>
                  {detail.trace.ttft_ms > 0 && <span>TTFT {fmtMs(detail.trace.ttft_ms)}</span>}
                  <span>
                    Token {fmtTokens(detail.trace.total_tokens)}（命中 {fmtTokens(detail.trace.cache_hit_tokens)} / 未命中{" "}
                    {fmtTokens(detail.trace.cache_miss_tokens)} / 输出 {fmtTokens(detail.trace.output_tokens)}）
                  </span>
                  <span>缓存命中 {detail.trace.cache_hit_rate.toFixed(1)}%</span>
                  <span>估算 {fmtRMB(detail.trace.est_cost_rmb)}</span>
                  {detail.trace.req_id && <span className="obs-mono">req_id={detail.trace.req_id}</span>}
                </div>
                {detail.trace.error_msg && (
                  <div className="obs-error-banner">异常/降级原因：{detail.trace.error_msg}</div>
                )}
                <div className="obs-skill-tool-row">
                  <span className="obs-st-label"><Sparkles size={12} /> 技能：</span>
                  {(detail.trace.skills || []).length > 0 ? (
                    detail.trace.skills.map((s) => (
                      <span key={s} className="obs-skill-pill">{s}</span>
                    ))
                  ) : (
                    <span className="obs-muted">无</span>
                  )}
                  <span className="obs-st-label"><Wrench size={12} /> 工具：</span>
                  {(detail.trace.tools || []).length > 0 ? (
                    detail.trace.tools.map((tl) => (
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
                    className={`obs-rate-btn ${fbRating === 1 ? "up" : ""}`}
                    onClick={() => void saveFeedback(fbRating === 1 ? 0 : 1, fbNote)}
                  >
                    <ThumbsUp size={13} /> 满意
                  </button>
                  <button
                    type="button"
                    className={`obs-rate-btn ${fbRating === -1 ? "down" : ""}`}
                    onClick={() => void saveFeedback(fbRating === -1 ? 0 : -1, fbNote)}
                  >
                    <ThumbsDown size={13} /> 待优化
                  </button>
                  <input
                    className="obs-note-input"
                    placeholder="写一句调优复盘备忘（如：漏调了分时工具 / Prompt 太长）…"
                    value={fbNote}
                    onChange={(e) => setFbNote(e.target.value)}
                    onKeyDown={(e) => {
                      if (e.key === "Enter") void saveFeedback(fbRating, fbNote);
                    }}
                  />
                  <button
                    type="button"
                    className="obs-btn"
                    onClick={() => void saveFeedback(fbRating, fbNote)}
                  >
                    {fbSaved ? (
                      <>
                        <Check size={13} /> 已保存
                      </>
                    ) : (
                      "保存复盘"
                    )}
                  </button>
                </div>
              </div>

              {/* 执行时间轴 Waterfall */}
              <div className="obs-waterfall">
                <div className="obs-section-title">
                  执行链路时间轴（{detail.observations.length} 步）· 点击任意节点查看完整输入输出
                </div>
                <div className="obs-wf-list">
                  {detail.observations.map((ob) => {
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

              {/* 节点黑盒检视器 */}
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

                  {activeObs.input_text && (
                    <div className="obs-code-block">
                      <div className="obs-code-head">
                        <span>
                          {activeObs.kind === "tool"
                            ? "工具入参 (Arguments)"
                            : activeObs.kind === "context"
                              ? "系统提示词 (System Prompt)"
                              : "输入提示词 / Messages"}
                        </span>
                        <button
                          type="button"
                          className="obs-copy-btn"
                          onClick={() => copyBlock("in", activeObs.input_text)}
                        >
                          {copiedKey === "in" ? <Check size={12} /> : <Copy size={12} />}
                          {copiedKey === "in" ? "已复制" : "复制"}
                        </button>
                      </div>
                      <pre>{prettyText(activeObs.input_text)}</pre>
                    </div>
                  )}

                  {activeObs.reasoning_text && (
                    <div className="obs-code-block reasoning">
                      <div className="obs-code-head">
                        <span>思考链 (Reasoning Content)</span>
                        <button
                          type="button"
                          className="obs-copy-btn"
                          onClick={() => copyBlock("reason", activeObs.reasoning_text)}
                        >
                          {copiedKey === "reason" ? <Check size={12} /> : <Copy size={12} />}
                          {copiedKey === "reason" ? "已复制" : "复制"}
                        </button>
                      </div>
                      <pre>{activeObs.reasoning_text}</pre>
                    </div>
                  )}

                  {activeObs.output_text && (
                    <div className="obs-code-block">
                      <div className="obs-code-head">
                        <span>
                          {activeObs.kind === "tool"
                            ? "工具返回结果 (Observation)"
                            : activeObs.kind === "context"
                              ? "技能与实盘持仓上下文摘要"
                              : "模型响应 (Output)"}
                        </span>
                        <button
                          type="button"
                          className="obs-copy-btn"
                          onClick={() => copyBlock("out", activeObs.output_text)}
                        >
                          {copiedKey === "out" ? <Check size={12} /> : <Copy size={12} />}
                          {copiedKey === "out" ? "已复制" : "复制"}
                        </button>
                      </div>
                      <pre>{prettyText(activeObs.output_text)}</pre>
                    </div>
                  )}
                </div>
              )}
            </>
          )}
        </div>
      </div>
    </section>
  );
}
