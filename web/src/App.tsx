import { useEffect, useRef, useState } from "react";
import {
  Activity,
  ArrowLeft,
  ArrowUp,
  ArrowUpRight,
  Brain,
  Check,
  ChevronDown,
  Compass,
  Copy,
  Database,
  Leaf,
  Layers,
  LibraryBig,
  Menu,
  MessageCircle,
  Monitor,
  Moon,
  PanelLeft,
  Pencil,
  Plus,
  Radar,
  Search,
  Square,
  Sun,
  Trash2,
  Users,
  X,
} from "lucide-react";

import { ErrorBoundary } from "./components/ErrorBoundary";
import { useTheme, type ThemeMode } from "./hooks/useTheme";
import {
  RadarPanel,
  type LinkedStockSession,
  type RadarDiscussPayload,
} from "./features/radar/RadarPanel";
import { ObservabilityPanel } from "./features/observability/ObservabilityPanel";
import { ThreeDayPoolPanel, loadPoolCount, type PoolBoardScope } from "./features/pools/ThreeDayPoolPanel";

import {
  Response,
  record,
  strings,
  validAnswer,
  validMarketSnapshot,
  validSource,
  type Answer,
  type MarketSnapshot,
  type Source,
} from "./features/chat/ResponseView";

type Turn = { question: string; answer: Answer };
type MasterInfo = {
  id: string;
  name: string;
  tagline: string;
  default: boolean;
  count: number;
};
type Chat = {
  id: string;
  master_id?: string;
  title?: string;
  stock_code?: string;
  stock_name?: string;
  source_scene?: string;
  created_at?: number;
  updated_at?: number;
  summary?: string;
  summary_until_turn?: number;
  turns: Turn[];
};
type PendingRadarContext = {
  chatId: string;
  code: string;
  name: string;
  handoverNote: string;
  capturedAt: string;
  sceneLabel?: string;
};
type MemoryItem = {
  id: string;
  category: string;
  content: string;
  updated_at?: number;
};
type CatalogItem = { id: string; name: string; summary: string };
type CatalogCategory = { category: string; items: CatalogItem[] };
type FrameworkLayer = { layer: string; summary: string };

const MAX_QUESTION_CHARS = 4000;
const ACTIVE_CHAT_KEY = "stock-dojo:activeChat";
const ACTIVE_MASTER_KEY = "stock-dojo:activeMaster";
const POOL_BOARD_SCOPE_KEY = "stock-dojo:poolBoardScope";
const DEFAULT_MASTER_ID = "laiquyouxin";

const questions = [
  "帮我看看 300059 今天为什么这样走？按你的思路怎么拆解？",
  "我是新手，你的整套炒股思想体系应该按什么顺序学？",
  "竞价三一到底怎么用？是不是非要三项都排第一？",
  "今天大盘缩量微跌，主线题材高潮后开始分化，前排顶一字、后排冲高回落，这盘面怎么看？",
];

/** 用多层等高线绘制远山，保持字号和插图在窄屏清晰。 */
function Landscape() {
  return (
    <svg className="landscape" viewBox="0 0 720 154" aria-hidden="true">
      <circle cx="467" cy="67" r="34" fill="var(--accent-sun)" />
      {Array.from({ length: 52 }, (_, i) => {
        const path = Array.from({ length: 241 }, (_, j) => {
          const x = j * 3;
          const y =
            116 +
            i * 1.1 -
            Math.sin((Math.PI * x) / 720) *
              (32 +
                25 * Math.sin(x / 58 + i / 32) +
                12 * Math.sin(x / 23 + i / 13) +
                3 * Math.cos(x / 7 + i / 8) +
                2 * Math.sin(x / 3 + i / 7));
          return `${j ? "L" : "M"}${x} ${y.toFixed(1)}`;
        }).join("");
        return (
          <path
            key={i}
            d={path}
            stroke="var(--landscape-stroke)"
            opacity={0.28 + i / 115}
            fill="none"
            strokeWidth="0.65"
          />
        );
      })}
    </svg>
  );
}

/** 解析单个 SSE 块中的事件名与数据内容。 */
function parseSSEBlock(block: string): { event: string; data: string } | null {
  let event = "message";
  const dataLines: string[] = [];
  for (const raw of block.split("\n")) {
    const line = raw.replace(/\r$/, "");
    if (!line || line.startsWith(":")) continue;
    if (line.startsWith("event:")) {
      event = line.slice(6).trim();
    } else if (line.startsWith("data:")) {
      dataLines.push(line.slice(5).trim());
    }
  }
  if (!dataLines.length) return null;
  return { event, data: dataLines.join("\n") };
}

function validCategories(v: unknown): v is CatalogCategory[] {
  return (
    Array.isArray(v) &&
    v.every(
      (g) =>
        record(g) &&
        typeof g.category === "string" &&
        Array.isArray(g.items) &&
        g.items.every(
          (it) =>
            record(it) &&
            typeof it.id === "string" &&
            typeof it.name === "string" &&
            typeof it.summary === "string",
        ),
    )
  );
}

function validFramework(v: unknown): v is FrameworkLayer[] {
  return (
    Array.isArray(v) &&
    v.every(
      (item) =>
        record(item) &&
        typeof item.layer === "string" &&
        typeof item.summary === "string",
    )
  );
}

function validMasters(v: unknown): v is MasterInfo[] {
  return (
    Array.isArray(v) &&
    v.every(
      (item) =>
        record(item) &&
        typeof item.id === "string" &&
        typeof item.name === "string" &&
        typeof item.tagline === "string" &&
        typeof item.default === "boolean" &&
        typeof item.count === "number",
    )
  );
}

function chatMasterID(c: Chat): string {
  return c.master_id?.trim() || DEFAULT_MASTER_ID;
}

function chatLabel(c: Chat): string {
  return c.title?.trim() || c.turns[0]?.question || "新对话";
}

/** 构造跨大师转问时携带的纯客观盘面背景，绝不传递前一位大师的主观判断。 */
function buildObjectiveHandover(market: MarketSnapshot | null | undefined): string {
  if (!market) return "";
  const parts = [
    `标的：${market.stock.name}（${market.stock.code}.${market.stock.market.toUpperCase()}），时段：${market.session_state}（${market.captured_at}）`,
    `行情：现价 ${market.quote.price.toFixed(2)}（${market.quote.pct_chg >= 0 ? "+" : ""}${market.quote.pct_chg.toFixed(2)}%），今开 ${market.quote.open_pct >= 0 ? "+" : ""}${market.quote.open_pct.toFixed(2)}%，成交额 ${market.quote.amount_yi.toFixed(2)} 亿，换手 ${market.quote.turnover.toFixed(2)}%`,
  ];
  if (market.intraday?.summary) {
    parts.push(`分时：${market.intraday.summary}`);
  }
  if (market.sectors && market.sectors.length > 0) {
    parts.push(
      `所属板块：${market.sectors.map((s) => `${s.name}(${s.pct_chg >= 0 ? "+" : ""}${s.pct_chg.toFixed(2)}%)`).join("、")}`,
    );
  }
  return parts.join("\n");
}

export function App() {
  const [masters, setMasters] = useState<MasterInfo[]>([]);
  const [activeMaster, setActiveMaster] = useState(() => {
    try {
      return localStorage.getItem(ACTIVE_MASTER_KEY) || DEFAULT_MASTER_ID;
    } catch {
      return DEFAULT_MASTER_ID;
    }
  });
  const [catalog, setCatalog] = useState<string[]>([]);
  const [categories, setCategories] = useState<CatalogCategory[]>([]);
  const [framework, setFramework] = useState<FrameworkLayer[]>([]);
  const [count, setCount] = useState(0);
  const [chats, setChats] = useState<Chat[]>([]);
  const [active, setActive] = useState("");
  const [input, setInput] = useState("");
  const [filterInput, setFilterInput] = useState("");
  const [filter, setFilter] = useState("");
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);
  const [statusLabel, setStatusLabel] = useState("");
  const [menu, setMenu] = useState(false);
  const [collapsed, collapse] = useState(false);
  const [library, setLibrary] = useState(false);
  const [showMemory, setShowMemory] = useState(false);
  const [showRadar, setShowRadar] = useState(false);
  const [showPools, setShowPools] = useState(false);
  const [poolCount, setPoolCount] = useState<number>();
  const [poolBoardScope, setPoolBoardScope] = useState<PoolBoardScope>(() => {
    try {
      return localStorage.getItem(POOL_BOARD_SCOPE_KEY) === "all" ? "all" : "main";
    } catch {
      return "main";
    }
  });

  function changePoolBoardScope(scope: PoolBoardScope) {
    setPoolCount(undefined);
    setPoolBoardScope(scope);
    try {
      localStorage.setItem(POOL_BOARD_SCOPE_KEY, scope);
    } catch {
      // 存储不可用时仍在当前页面保留切换状态。
    }
  }
  useEffect(() => {
    const controller = new AbortController();
    loadPoolCount(poolBoardScope, controller.signal).then((count) => {
      if (!controller.signal.aborted) setPoolCount(count);
    }).catch(() => {
      // 独立票池页负责呈现其接口错误，侧栏计数加载失败时保留占位。
    });
    return () => controller.abort();
  }, [poolBoardScope]);
  const [showObs, setShowObs] = useState(false);
  const { mode: themeMode, setMode: setThemeMode } = useTheme();

  // 轻量 URL Hash 路由同步：刷新自动保持当前视图模块（#/radar / #/pools / #/observability / #/memory / #/library / #/chat）。
  useEffect(() => {
    const syncFromHash = () => {
      const h = window.location.hash.replace(/^#\/?/, "").toLowerCase();
      if (h === "radar") {
        setShowRadar(true); setShowPools(false); setShowObs(false); setShowMemory(false); setLibrary(false);
      } else if (h === "pools") {
        setShowRadar(false); setShowPools(true); setShowObs(false); setShowMemory(false); setLibrary(false);
      } else if (h === "observability" || h === "obs") {
        setShowRadar(false); setShowPools(false); setShowObs(true); setShowMemory(false); setLibrary(false);
      } else if (h === "memory") {
        setShowRadar(false); setShowPools(false); setShowObs(false); setShowMemory(true); setLibrary(false);
      } else if (h === "library") {
        setShowRadar(false); setShowPools(false); setShowObs(false); setShowMemory(false); setLibrary(true);
      }
    };
    syncFromHash();
    window.addEventListener("hashchange", syncFromHash);
    return () => window.removeEventListener("hashchange", syncFromHash);
  }, []);

  useEffect(() => {
    const target = showRadar
      ? "#/radar"
      : showPools
        ? "#/pools"
        : showObs
          ? "#/observability"
          : showMemory
            ? "#/memory"
            : library
              ? "#/library"
              : "#/chat";
    if (window.location.hash !== target) {
      window.history.replaceState(null, "", target);
    }
  }, [showRadar, showPools, showObs, showMemory, library]);
  const [obsBadge, setObsBadge] = useState<{ today: number; errors: number }>({
    today: 0,
    errors: 0,
  });
  const [radarFocus, setRadarFocus] = useState<{
    code: string;
    name?: string;
    seq: number;
  } | null>(null);
  const [pendingRadarCtx, setPendingRadarCtx] =
    useState<PendingRadarContext | null>(null);
  const [masterMenuOpen, setMasterMenuOpen] = useState(false);
  const [memories, setMemories] = useState<MemoryItem[]>([]);
  const [memCategory, setMemCategory] = useState("style");
  const [memDraft, setMemDraft] = useState("");
  const [mode, setMode] = useState<"chat" | "search">("chat");
  const [operating, setOperating] = useState(false);
  const [confirmDelete, setConfirmDelete] = useState(false);
  const [renaming, setRenaming] = useState(false);
  const [titleDraft, setTitleDraft] = useState("");
  // 侧边栏会话列表行内重命名与二次确认删除状态（支持在不离开实战看板时直接管理任意会话）。
  const [sidebarEditId, setSidebarEditId] = useState("");
  const [sidebarTitleDraft, setSidebarTitleDraft] = useState("");
  const [sidebarDeleteId, setSidebarDeleteId] = useState("");
  // 用户消息右下角“复制 / 编辑重发”交互状态。
  const [copiedTurnKey, setCopiedTurnKey] = useState("");
  const [editingTurn, setEditingTurn] = useState<{
    chatId: string;
    index: number;
  } | null>(null);
  const [editDraft, setEditDraft] = useState("");
  const request = useRef<AbortController | null>(null);
  const scrollRef = useRef<HTMLDivElement>(null);
  const autoScrollRef = useRef(true);
  const lastScrollTopRef = useRef(0);
  const textareaRef = useRef<HTMLTextAreaElement>(null);
  const editTextareaRef = useRef<HTMLTextAreaElement>(null);
  const copyTimerRef = useRef<number | null>(null);
  const masterMenuRef = useRef<HTMLDivElement>(null);
  const filterComposingRef = useRef(false);
  const editComposingRef = useRef(false);
  const currentMaster =
    masters.find((m) => m.id === activeMaster) ??
    masters[0] ?? {
      id: activeMaster || DEFAULT_MASTER_ID,
      name: "来去由心",
      tagline: "短线情绪、龙头周期与自上而下大局观",
      default: true,
      count,
    };
  const otherMasters = masters
    .filter((m) => m.id !== currentMaster.id)
    .map((m) => ({ id: m.id, name: m.name }));
  const visibleChats = chats.filter((c) => chatMasterID(c) === currentMaster.id);
  const chat = chats.find((c) => c.id === active);

  // 为当前大师建立“股票代码 -> 最新关联实战会话”映射，供看板复用同股会话而不再每次新建。
  const linkedSessionsByStock: Record<string, LinkedStockSession> = {};
  for (const c of visibleChats) {
    const code =
      c.stock_code?.trim() ||
      [...c.turns].reverse().find((t) => t.answer.Market?.stock.code)?.answer
        .Market?.stock.code ||
      "";
    if (!code || linkedSessionsByStock[code]) continue;
    linkedSessionsByStock[code] = {
      chatId: c.id,
      turns: c.turns.length,
      title: chatLabel(c),
    };
  }

  // 解析当前打开会话关联的股票标的，供会话顶部一键跳回实战看板对应卡片。
  const activeChatStock = (() => {
    if (!chat) return null;
    if (chat.stock_code?.trim()) {
      return {
        code: chat.stock_code.trim(),
        name: chat.stock_name?.trim() || chat.stock_code.trim(),
      };
    }
    const latestMarket = [...chat.turns]
      .reverse()
      .find((t) => t.answer.Market?.stock.code)?.answer.Market;
    if (latestMarket?.stock.code) {
      return {
        code: latestMarket.stock.code,
        name: latestMarket.stock.name || latestMarket.stock.code,
      };
    }
    return null;
  })();

  async function fetchCatalogForMaster(masterId: string, signal?: AbortSignal) {
    const query = masterId ? `?master=${encodeURIComponent(masterId)}` : "";
    const res = await fetch(`/api/catalog${query}`, {
      signal: signal
        ? AbortSignal.any([signal, AbortSignal.timeout(8000)])
        : AbortSignal.timeout(8000),
    });
    const data: unknown = await res.json();
    if (
      !res.ok ||
      !record(data) ||
      !strings(data.topics) ||
      typeof data.count !== "number"
    ) {
      throw Error();
    }
    if (validMasters(data.masters)) setMasters(data.masters);
    if (typeof data.active_master === "string" && data.active_master) {
      setActiveMaster(data.active_master);
    }
    setCatalog(data.topics);
    setCount(data.count);
    setCategories(validCategories(data.categories) ? data.categories : []);
    setFramework(validFramework(data.framework) ? data.framework : []);
  }

  useEffect(() => {
    const controller = new AbortController();
    async function load() {
      try {
        await fetchCatalogForMaster(activeMaster, controller.signal);
      } catch {
        if (!controller.signal.aborted) setError("目录加载失败，请刷新页面。");
      }
    }
    async function restore() {
      try {
        const res = await fetch("/api/history", {
          signal: AbortSignal.any([
            controller.signal,
            AbortSignal.timeout(8000),
          ]),
        });
        const data: unknown = await res.json();
        if (
          !res.ok ||
          !Array.isArray(data) ||
          !data.every(
            (c): c is Chat =>
              record(c) &&
              typeof c.id === "string" &&
              (c.title === undefined || typeof c.title === "string") &&
              Array.isArray(c.turns) &&
              c.turns.length > 0 &&
              c.turns.every(
                (t) =>
                  record(t) &&
                  typeof t.question === "string" &&
                  validAnswer(t.answer),
              ),
          )
        ) {
          throw Error();
        }
        setChats((old) => [
          ...old,
          ...data.filter((c) => !old.some((o) => o.id === c.id)),
        ]);
        // 刷新页面后自动回到上次打开的持久化会话（并同步对应大师）。
        try {
          const lastID = localStorage.getItem(ACTIVE_CHAT_KEY);
          const matched = lastID ? data.find((c) => c.id === lastID) : undefined;
          if (matched) {
            setActive((curr) => curr || matched.id);
            const mid = chatMasterID(matched);
            setActiveMaster(mid);
            void fetchCatalogForMaster(mid, controller.signal).catch(() => {});
          }
        } catch {
          // 忽略无痕模式等存储不可用情况。
        }
      } catch {
        if (!controller.signal.aborted) setError("无法读取本地历史会话。");
      }
    }
    async function loadMemories() {
      try {
        const res = await fetch("/api/memories", {
          signal: AbortSignal.any([
            controller.signal,
            AbortSignal.timeout(8000),
          ]),
        });
        const data: unknown = await res.json();
        if (
          res.ok &&
          Array.isArray(data) &&
          data.every(
            (m): m is MemoryItem =>
              record(m) &&
              typeof m.id === "string" &&
              typeof m.category === "string" &&
              typeof m.content === "string",
          )
        ) {
          setMemories(data);
        }
      } catch {
        // 记忆面板加载失败不阻断主对话使用。
      }
    }
    void restore();
    void load();
    void loadMemories();
    return () => {
      controller.abort();
      request.current?.abort();
    };
  }, []);

  useEffect(() => {
    try {
      if (active) {
        localStorage.setItem(ACTIVE_CHAT_KEY, active);
      } else {
        localStorage.removeItem(ACTIVE_CHAT_KEY);
      }
    } catch {
      // 忽略本地存储写入失败。
    }
  }, [active]);

  useEffect(() => {
    try {
      if (activeMaster) {
        localStorage.setItem(ACTIVE_MASTER_KEY, activeMaster);
      }
    } catch {
      // 忽略本地存储写入失败。
    }
  }, [activeMaster]);

  useEffect(() => {
    if (!masterMenuOpen) return;
    function onPointerDown(e: MouseEvent) {
      if (
        masterMenuRef.current &&
        !masterMenuRef.current.contains(e.target as Node)
      ) {
        setMasterMenuOpen(false);
      }
    }
    function onKeyDown(e: KeyboardEvent) {
      if (e.key === "Escape") setMasterMenuOpen(false);
    }
    document.addEventListener("mousedown", onPointerDown);
    document.addEventListener("keydown", onKeyDown);
    return () => {
      document.removeEventListener("mousedown", onPointerDown);
      document.removeEventListener("keydown", onKeyDown);
    };
  }, [masterMenuOpen]);

  /** 切换当前大师：刷新该大师的思想体系与会话列表，同时全局保留跨大师共享的长期记忆。 */
  async function switchMaster(nextMasterId: string) {
    if (!nextMasterId || nextMasterId === currentMaster.id) return;
    request.current?.abort();
    request.current = null;
    setBusy(false);
    setStatusLabel("");
    setConfirmDelete(false);
    setRenaming(false);
    setShowMemory(false);
    setError("");
    setActiveMaster(nextMasterId);
    const latestForMaster = chats.find((c) => chatMasterID(c) === nextMasterId);
    setActive(latestForMaster?.id ?? "");
    try {
      await fetchCatalogForMaster(nextMasterId);
    } catch {
      setError("切换大师目录失败，请稍后重试。");
    }
  }

  // 仅当用户停留在底部时自动跟随滚动；流式输出期间只要向上滚动就立即释放锁定。
  useEffect(() => {
    const container = scrollRef.current;
    if (!container || !autoScrollRef.current) return;
    container.scrollTop = container.scrollHeight;
    lastScrollTopRef.current = container.scrollTop;
  }, [chat, busy, library]);

  function handleScroll() {
    const container = scrollRef.current;
    if (!container) return;
    const currentTop = container.scrollTop;
    const distanceFromBottom =
      container.scrollHeight - currentTop - container.clientHeight;
    if (currentTop < lastScrollTopRef.current - 2) {
      autoScrollRef.current = false;
    } else if (distanceFromBottom <= 36) {
      autoScrollRef.current = true;
    }
    lastScrollTopRef.current = currentTop;
  }

  // 输入长盘面描述时自动撑高输入框，避免遮挡阅读。
  useEffect(() => {
    const el = textareaRef.current;
    if (!el) return;
    el.style.height = "auto";
    el.style.height = `${Math.min(el.scrollHeight, 180)}px`;
  }, [input]);

  // 进入用户消息原地编辑态时自动聚焦并将光标置末。
  useEffect(() => {
    const el = editTextareaRef.current;
    if (!el || !editingTurn) return;
    el.focus();
    const end = el.value.length;
    el.setSelectionRange(end, end);
  }, [editingTurn]);

  // 编辑用户消息时按内容自适应高度。
  useEffect(() => {
    const el = editTextareaRef.current;
    if (!el || !editingTurn) return;
    el.style.height = "auto";
    el.style.height = `${Math.min(el.scrollHeight, 260)}px`;
  }, [editDraft, editingTurn]);

  useEffect(() => {
    return () => {
      if (copyTimerRef.current !== null) {
        window.clearTimeout(copyTimerRef.current);
      }
    };
  }, []);

  /** 将已中断但包含部分正文内容的会话持久化到数据库。 */
  async function persistPartialChat(target: Chat) {
    try {
      await fetch("/api/history", {
        method: "PUT",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify(target),
        signal: AbortSignal.timeout(8000),
      });
    } catch {
      // 静默忽略手动停止后的补存失败，避免干扰用户。
    }
  }

  async function deleteChatById(targetId: string) {
    if (!targetId || operating) return;
    setOperating(true);
    setError("");
    try {
      const res = await fetch(`/api/history/${encodeURIComponent(targetId)}`, {
        method: "DELETE",
        signal: AbortSignal.timeout(8000),
      });
      if (!res.ok) throw Error();
      setChats((old) => old.filter((c) => c.id !== targetId));
      setSidebarDeleteId("");
      if (pendingRadarCtx?.chatId === targetId) {
        setPendingRadarCtx(null);
      }
      if (active === targetId) {
        setConfirmDelete(false);
        setRenaming(false);
        if (showRadar || showPools || library || showMemory || showObs) {
          setActive("");
        } else {
          switchChat("");
        }
      }
    } catch {
      setError("删除会话失败，请检查本地服务。");
    } finally {
      setOperating(false);
    }
  }

  async function renameChatById(targetId: string, rawTitle: string): Promise<boolean> {
    if (!targetId || operating) return false;
    const nextTitle = rawTitle.trim();
    if (!nextTitle) {
      setRenaming(false);
      setSidebarEditId("");
      return false;
    }
    setOperating(true);
    setError("");
    try {
      const res = await fetch(`/api/history/${encodeURIComponent(targetId)}`, {
        method: "PATCH",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ title: nextTitle }),
        signal: AbortSignal.timeout(8000),
      });
      if (!res.ok) throw Error();
      setChats((old) =>
        old.map((c) => (c.id === targetId ? { ...c, title: nextTitle } : c)),
      );
      setRenaming(false);
      setSidebarEditId("");
      return true;
    } catch {
      setError("重命名失败，标题长度需在 1 到 60 字之间。");
      return false;
    } finally {
      setOperating(false);
    }
  }

  async function removeActiveChat() {
    if (!chat || operating) return;
    if (!confirmDelete) {
      setConfirmDelete(true);
      return;
    }
    await deleteChatById(chat.id);
  }

  async function submitRename() {
    if (!chat || operating) return;
    await renameChatById(chat.id, titleDraft);
  }

  function switchChat(
    id: string,
    browse = false,
    memoryView = false,
    radarView = false,
    obsView = false,
    poolView = false,
  ) {
    setConfirmDelete(false);
    setRenaming(false);
    setEditingTurn(null);
    setEditDraft("");
    autoScrollRef.current = true;
    request.current?.abort();
    request.current = null;
    setBusy(false);
    setStatusLabel("");
    setMenu(false);
    setError("");
    setInput("");
    setActive(id);
    setLibrary(browse);
    setShowMemory(memoryView);
    setShowRadar(radarView);
    setShowPools(poolView);
    setShowObs(obsView);
    if (pendingRadarCtx && pendingRadarCtx.chatId !== id) {
      setPendingRadarCtx(null);
    }
  }

  /** 从实战看板发起深聊：若当前大师名下已有该股会话则直接复用并挂入最新盘面；否则按“股票简称/代码-实战”规则新建。 */
  function openStockFromRadar(payload: RadarDiscussPayload) {
    const existing = linkedSessionsByStock[payload.code];
    if (existing) {
      switchChat(existing.chatId, false, false, false);
      if (payload.handoverNote) {
        setPendingRadarCtx({
          chatId: existing.chatId,
          code: payload.code,
          name: payload.name,
          handoverNote: payload.handoverNote,
          capturedAt: payload.capturedAt,
          sceneLabel: payload.sceneLabel,
        });
      }
      return;
    }
    setShowRadar(false);
    setShowPools(false);
    setShowObs(false);
    setLibrary(false);
    setShowMemory(false);
    setMode("chat");
    void ask(payload.defaultQuestion, "chat", {
      masterId: currentMaster.id,
      forceNewChat: true,
      handoverNote: payload.handoverNote,
      title: `${payload.name}/${payload.code}-实战`,
      stockCode: payload.code,
      stockName: payload.name,
      sourceScene: "radar",
    });
  }

  /** 从关联个股的会话一键跳回实战看板并定位高亮对应股票卡片。 */
  function jumpToRadarStock(code: string, name?: string) {
    switchChat(active, false, false, true);
    setRadarFocus({ code, name, seq: Date.now() });
  }

  /** 拉取最新跨会话长期记忆列表（例如对话中自动沉淀了新偏好后同步展示）。 */
  async function refreshMemories() {
    try {
      const res = await fetch("/api/memories", {
        signal: AbortSignal.timeout(8000),
      });
      const data: unknown = await res.json();
      if (
        res.ok &&
        Array.isArray(data) &&
        data.every(
          (m): m is MemoryItem =>
            record(m) &&
            typeof m.id === "string" &&
            typeof m.category === "string" &&
            typeof m.content === "string",
        )
      ) {
        setMemories(data);
      }
    } catch {
      // 忽略静默刷新错误。
    }
  }

  async function addMemory() {
    const content = memDraft.trim();
    if (!content || operating) return;
    setOperating(true);
    setError("");
    try {
      const res = await fetch("/api/memories", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ category: memCategory, content }),
        signal: AbortSignal.timeout(8000),
      });
      const data: unknown = await res.json();
      if (
        !res.ok ||
        !record(data) ||
        typeof data.id !== "string" ||
        typeof data.content !== "string" ||
        typeof data.category !== "string"
      ) {
        throw Error();
      }
      setMemDraft("");
      await refreshMemories();
    } catch {
      setError("保存长期记忆失败，内容需为 1 到 200 字。");
    } finally {
      setOperating(false);
    }
  }

  async function deleteMemory(id: string) {
    if (operating) return;
    setOperating(true);
    setError("");
    try {
      const res = await fetch(`/api/memories/${id}`, {
        method: "DELETE",
        signal: AbortSignal.timeout(8000),
      });
      if (!res.ok) throw Error();
      setMemories((old) => old.filter((m) => m.id !== id));
    } catch {
      setError("删除长期记忆失败。");
    } finally {
      setOperating(false);
    }
  }

  /** 将纯文本复制到系统剪贴板；优先使用 Clipboard API，非安全上下文下降级使用 execCommand。 */
  async function copyPlainText(text: string): Promise<boolean> {
    if (navigator.clipboard?.writeText) {
      try {
        await navigator.clipboard.writeText(text);
        return true;
      } catch {
        // 忽略权限或非 HTTPS 限制，回退到隐藏文本框复制。
      }
    }
    const el = document.createElement("textarea");
    el.value = text;
    el.setAttribute("readonly", "");
    el.style.position = "fixed";
    el.style.opacity = "0";
    document.body.appendChild(el);
    el.select();
    let ok = false;
    try {
      ok = document.execCommand("copy");
    } catch {
      ok = false;
    } finally {
      document.body.removeChild(el);
    }
    return ok;
  }

  async function handleCopyQuestion(turnKey: string, text: string) {
    const ok = await copyPlainText(text);
    if (!ok) {
      setError("复制失败，请手动选中复制。");
      return;
    }
    setCopiedTurnKey(turnKey);
    if (copyTimerRef.current !== null) {
      window.clearTimeout(copyTimerRef.current);
    }
    copyTimerRef.current = window.setTimeout(() => {
      setCopiedTurnKey((curr) => (curr === turnKey ? "" : curr));
      copyTimerRef.current = null;
    }, 1800);
  }

  /** 编辑某条历史用户消息并重新发送：先同步截断数据库中的旧轮次，再基于截断后的上下文重新发起对话。 */
  async function handleResendEditedTurn(targetChat: Chat, turnIndex: number) {
    const edited = editDraft.trim();
    if (!edited || busy || operating) return;
    setOperating(true);
    setError("");
    const keptTurns = targetChat.turns.slice(0, turnIndex);
    try {
      if (keptTurns.length === 0) {
        // 编辑首轮消息时先清除旧会话记录，避免后端按旧历史续聊或追加残留轮次。
        const res = await fetch(
          `/api/history/${encodeURIComponent(targetChat.id)}`,
          {
            method: "DELETE",
            signal: AbortSignal.timeout(8000),
          },
        );
        if (!res.ok && res.status !== 404) {
          throw new Error(`HTTP ${res.status}`);
        }
      } else {
        const truncated: Chat = {
          ...targetChat,
          turns: keptTurns,
          summary_until_turn:
            targetChat.summary_until_turn &&
            targetChat.summary_until_turn > keptTurns.length
              ? 0
              : targetChat.summary_until_turn,
        };
        const res = await fetch("/api/history", {
          method: "PUT",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify(truncated),
          signal: AbortSignal.timeout(8000),
        });
        if (!res.ok) {
          throw new Error(`HTTP ${res.status}`);
        }
      }
    } catch {
      setError("同步历史记录失败，请稍后重试。");
      setOperating(false);
      return;
    }

    setOperating(false);
    setEditingTurn(null);
    setEditDraft("");
    const baseChatOverride: Chat = {
      ...targetChat,
      title: keptTurns.length === 0 ? "" : targetChat.title,
      turns: keptTurns,
      summary_until_turn:
        targetChat.summary_until_turn &&
        targetChat.summary_until_turn > keptTurns.length
          ? 0
          : targetChat.summary_until_turn,
    };
    void ask(edited, mode, {
      masterId: chatMasterID(targetChat),
      stockCode: targetChat.stock_code,
      stockName: targetChat.stock_name,
      sourceScene: targetChat.source_scene,
      baseChatOverride,
    });
  }

  /** 将当前会话的完整历史转换成后端多轮上下文格式。 */
  function buildHistory(currentChat: Chat | undefined) {
    if (!currentChat) return [];
    const messages: { role: "user" | "assistant"; content: string }[] = [];
    for (const turn of currentChat.turns) {
      if (turn.question.trim()) {
        messages.push({ role: "user", content: turn.question });
      }
      if (turn.answer.Message.trim()) {
        messages.push({ role: "assistant", content: turn.answer.Message });
      }
    }
    return messages;
  }

  async function ask(
    text: string,
    answerMode: "chat" | "search" = mode,
    opts?: {
      masterId?: string;
      forceNewChat?: boolean;
      handoverNote?: string;
      title?: string;
      stockCode?: string;
      stockName?: string;
      sourceScene?: string;
      baseChatOverride?: Chat;
    },
  ) {
    const question = text.trim();
    if (!question || request.current || (operating && !opts?.baseChatOverride)) {
      return;
    }
    const controller = new AbortController();
    request.current = controller;
    setBusy(true);
    setError("");
    setMenu(false);
    setLibrary(false);
    setShowMemory(false);
    setShowRadar(false);
    setShowPools(false);
    setConfirmDelete(false);
    setRenaming(false);
    setEditingTurn(null);
    setEditDraft("");
    autoScrollRef.current = true;

    const targetMasterId = opts?.masterId || currentMaster.id;
    const targetMasterName =
      masters.find((m) => m.id === targetMasterId)?.name || currentMaster.name;
    const baseChat = opts?.baseChatOverride ?? (opts?.forceNewChat ? undefined : chat);
    const chatId = baseChat?.id ?? crypto.randomUUID();
    const currentTitle = baseChat?.title || opts?.title;
    const boundStockCode = opts?.stockCode || baseChat?.stock_code || "";
    const boundStockName = opts?.stockName || baseChat?.stock_name || "";
    const boundSourceScene = opts?.sourceScene || baseChat?.source_scene || "";
    const attachedHandover =
      opts?.handoverNote ||
      (pendingRadarCtx && pendingRadarCtx.chatId === chatId
        ? pendingRadarCtx.handoverNote
        : "");
    if (pendingRadarCtx && pendingRadarCtx.chatId === chatId) {
      setPendingRadarCtx(null);
    }
    const history = buildHistory(baseChat);
    const previous = baseChat?.turns.at(-1)?.answer.Topic ?? "";

    // 仅查知识原文沿用同步接口，按大师知识库严格隔离检索并自动持久化。
    if (answerMode === "search") {
      setInput(question);
      setStatusLabel("正在查找…");
      try {
        const res = await fetch("/api/ask", {
          method: "POST",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify({
            chat_id: chatId,
            master_id: targetMasterId,
            question,
            mode: "search",
            previous,
            history,
          }),
          signal: AbortSignal.any([
            controller.signal,
            AbortSignal.timeout(60000),
          ]),
        });
        const answer: unknown = await res.json();
        if (!res.ok || !validAnswer(answer)) throw Error();
        if (controller.signal.aborted) return;
        const next: Chat = {
          id: chatId,
          master_id: targetMasterId,
          title: currentTitle || question.slice(0, 32),
          turns: [...(baseChat?.turns ?? []), { question, answer }],
        };
        setChats((old) => [next, ...old.filter((c) => c.id !== next.id)]);
        setActive(next.id);
        setInput("");
      } catch {
        if (!controller.signal.aborted) setError("未能检索知识库，请稍后重试。");
      } finally {
        if (request.current === controller) {
          request.current = null;
          setBusy(false);
          setStatusLabel("");
        }
      }
      return;
    }

    // 默认走 SSE 流式接口，由后端在每轮完成后绑定对应大师并自动持久化到 SQLite。
    const initialTurns = baseChat?.turns ?? [];
    let latestAnswer: Answer = {
      Topic: "",
      Title: targetMasterName,
      Message: "",
      Points: null,
      Sources: null,
    };
    const updateStreamingTurn = (
      updater: (ans: Answer) => Answer,
      meta?: {
        title?: string;
        stockCode?: string;
        stockName?: string;
        sourceScene?: string;
      },
    ) => {
      latestAnswer = updater(latestAnswer);
      const snapshot = latestAnswer;
      setChats((old) => {
        const existing = old.find((c) => c.id === chatId);
        const baseTurns = existing ? existing.turns.slice(0, -1) : initialTurns;
        const updatedChat: Chat = {
          id: chatId,
          master_id: targetMasterId,
          title: meta?.title || existing?.title || currentTitle,
          stock_code: meta?.stockCode || existing?.stock_code || boundStockCode,
          stock_name: meta?.stockName || existing?.stock_name || boundStockName,
          source_scene:
            meta?.sourceScene || existing?.source_scene || boundSourceScene,
          turns: [...baseTurns, { question, answer: snapshot }],
        };
        return [updatedChat, ...old.filter((c) => c.id !== chatId)];
      });
    };

    setChats((old) => {
      const updatedChat: Chat = {
        id: chatId,
        master_id: targetMasterId,
        title: currentTitle,
        stock_code: boundStockCode,
        stock_name: boundStockName,
        source_scene: boundSourceScene,
        turns: [...initialTurns, { question, answer: latestAnswer }],
      };
      return [updatedChat, ...old.filter((c) => c.id !== chatId)];
    });
    setActive(chatId);
    setInput("");
    setStatusLabel("正在思考…");

    let completed = false;
    let receivedText = "";

    try {
      const res = await fetch("/api/chat/stream", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({
          chat_id: chatId,
          master_id: targetMasterId,
          title: opts?.title || "",
          stock_code: boundStockCode,
          stock_name: boundStockName,
          source_scene: boundSourceScene,
          question,
          handover_note: attachedHandover,
          mode: "chat",
          previous,
          history,
        }),
        signal: AbortSignal.any([
          controller.signal,
          AbortSignal.timeout(165000),
        ]),
      });
      if (!res.ok || !res.body) {
        throw new Error(`HTTP ${res.status}`);
      }
      const reader = res.body.getReader();
      const decoder = new TextDecoder();
      let buffer = "";

      while (true) {
        const { value, done } = await reader.read();
        if (done) break;
        buffer += decoder.decode(value, { stream: true });
        let boundary = buffer.indexOf("\n\n");
        while (boundary !== -1) {
          const rawBlock = buffer.slice(0, boundary);
          buffer = buffer.slice(boundary + 2);
          boundary = buffer.indexOf("\n\n");
          const parsed = parseSSEBlock(rawBlock);
          if (!parsed) continue;
          let payload: unknown;
          try {
            payload = JSON.parse(parsed.data);
          } catch {
            continue;
          }
          if (!record(payload)) continue;

          if (parsed.event === "status" && typeof payload.label === "string") {
            setStatusLabel(payload.label);
          } else if (parsed.event === "meta") {
            const sources: Source[] | null =
              Array.isArray(payload.sources) &&
              payload.sources.every(validSource)
                ? payload.sources
                : null;
            const market: MarketSnapshot | null = validMarketSnapshot(
              payload.market,
            )
              ? payload.market
              : null;
            const title = market
              ? `${market.stock.name}（${market.stock.code}）盘面拆解`
              : strings(payload.topics) && payload.topics.length > 0
                ? payload.topics[0]
                : targetMasterName;
            updateStreamingTurn((prev) => ({
              ...prev,
              Title: title,
              Sources: sources,
              Market: market,
            }));
          } else if (
            parsed.event === "delta" &&
            typeof payload.text === "string"
          ) {
            receivedText += payload.text;
            const chunk = payload.text;
            updateStreamingTurn((prev) => ({
              ...prev,
              Message: prev.Message + chunk,
            }));
          } else if (parsed.event === "done" && validAnswer(payload.answer)) {
            completed = true;
            const finalAnswer = payload.answer;
            updateStreamingTurn(() => finalAnswer, {
              title:
                typeof payload.title === "string" && payload.title.trim()
                  ? payload.title
                  : undefined,
              stockCode:
                typeof payload.stock_code === "string" && payload.stock_code.trim()
                  ? payload.stock_code
                  : undefined,
              stockName:
                typeof payload.stock_name === "string" && payload.stock_name.trim()
                  ? payload.stock_name
                  : undefined,
              sourceScene:
                typeof payload.source_scene === "string" &&
                payload.source_scene.trim()
                  ? payload.source_scene
                  : undefined,
            });
          } else if (
            parsed.event === "error" &&
            typeof payload.error === "string"
          ) {
            throw new Error(payload.error);
          }
        }
      }

      if (!completed && !controller.signal.aborted) {
        throw new Error("回复中途断开，请重试。");
      }
    } catch (err) {
      if (controller.signal.aborted) {
        if (!receivedText) {
          setChats((old) =>
            old
              .map((c) =>
                c.id === chatId ? { ...c, turns: initialTurns } : c,
              )
              .filter((c) => c.turns.length > 0),
          );
          if (initialTurns.length === 0) setActive("");
          setInput(question);
        } else {
          // 用户在已有部分正文输出后点停止时，将已生成内容也写入数据库方便复用。
          void persistPartialChat({
            id: chatId,
            master_id: targetMasterId,
            title: currentTitle,
            turns: [...initialTurns, { question, answer: latestAnswer }],
          });
        }
      } else {
        const msg =
          err instanceof Error && err.message && !err.message.startsWith("HTTP")
            ? err.message
            : "暂时无法连上服务，请稍后重试。";
        setError(msg);
        if (!receivedText) {
          setChats((old) =>
            old
              .map((c) =>
                c.id === chatId ? { ...c, turns: initialTurns } : c,
              )
              .filter((c) => c.turns.length > 0),
          );
          if (initialTurns.length === 0) setActive("");
          setInput(question);
        }
      }
    } finally {
      if (request.current === controller) {
        request.current = null;
        setBusy(false);
        setStatusLabel("");
        void refreshMemories();
      }
    }
  }

  return (
    <div
      className={`shell ${menu ? "open" : ""} ${collapsed ? "collapsed" : ""}`}
    >
      {menu && (
        <button
          aria-label="关闭导航"
          className="shade"
          onClick={() => setMenu(false)}
        />
      )}
      <aside>
        <div className="brand">
          <span>
            <Compass size={18} />
          </span>
          股道研习室
          <button
            className="mobile"
            aria-label="收起"
            onClick={() => setMenu(false)}
          >
            <X />
          </button>
        </div>
        <button className="new" onClick={() => switchChat("")}>
          <Plus size={16} />
          新建对话
        </button>
        <div className="nav-group">
          <button
            className={`nav ${showRadar ? "active" : ""}`}
            onClick={() => switchChat(active, false, false, !showRadar)}
          >
            <Radar size={15} />
            实战看板 <small>实时</small>
          </button>
          <button
            className={`nav ${showPools ? "active" : ""}`}
            onClick={() => switchChat(active, false, false, false, false, !showPools)}
          >
            <Layers size={15} />
            三日票池 <small>{poolCount ?? "—"}</small>
          </button>
          <button
            className={`nav ${library ? "active" : ""}`}
            onClick={() => switchChat(active, !library, false, false)}
          >
            <LibraryBig size={15} />
            思想体系 <small>{catalog.length}</small>
          </button>
          <button
            className={`nav ${showMemory ? "active" : ""}`}
            onClick={() => switchChat(active, false, !showMemory, false, false)}
          >
            <Brain size={15} />
            长期记忆 <small>{memories.length}</small>
          </button>
          <button
            className={`nav ${showObs ? "active" : ""}`}
            onClick={() => switchChat(active, false, false, false, !showObs)}
          >
            <Activity size={15} />
            系统观测{" "}
            <small className={obsBadge.errors > 0 ? "obs-nav-err" : ""}>
              {obsBadge.today > 0 ? `${obsBadge.today}` : "面板"}
            </small>
          </button>
        </div>
        <label className="search">
          <Search size={14} />
          <input
            placeholder={`搜索「${currentMaster.name}」会话`}
            value={filterInput}
            onCompositionStart={() => {
              filterComposingRef.current = true;
            }}
            onCompositionEnd={(e) => {
              filterComposingRef.current = false;
              setFilter(e.currentTarget.value);
            }}
            onChange={(e) => {
              const next = e.target.value;
              setFilterInput(next);
              // 中文输入法拼音组合期间暂不更新过滤词，保持已匹配会话列表稳定可见，待确认上屏后再过滤。
              if (!filterComposingRef.current) {
                setFilter(next);
              }
            }}
          />
        </label>
        <h3>{currentMaster.name} · 会话记录</h3>
        <div className="history">
          {!visibleChats.length && (
            <small>与「{currentMaster.name}」的每次对话都会自动入库</small>
          )}
          {(() => {
            const keyword = filter.trim().toLowerCase();
            const matchedChats = !keyword
              ? visibleChats
              : visibleChats.filter(
                  (c) =>
                    chatLabel(c).toLowerCase().includes(keyword) ||
                    c.turns.some((t) =>
                      [
                        t.question,
                        t.answer.Title,
                        t.answer.Message,
                        ...(t.answer.Points ?? []).map((p) => p[1]),
                      ].some((text) => text.toLowerCase().includes(keyword)),
                    ),
                );
            if (visibleChats.length > 0 && matchedChats.length === 0) {
              return <small>没有包含「{filter.trim()}」的会话</small>;
            }
            return matchedChats.map((c) => {
              const isActiveRow =
                active === c.id && !library && !showMemory && !showRadar && !showObs && !showPools;
              const isEditingRow = sidebarEditId === c.id;
              const isDeletingRow = sidebarDeleteId === c.id;

              if (isEditingRow) {
                return (
                  <div key={c.id} className="history-row editing">
                    <input
                      maxLength={60}
                      value={sidebarTitleDraft}
                      aria-label="编辑会话名称"
                      onChange={(e) => setSidebarTitleDraft(e.target.value)}
                      onKeyDown={(e) => {
                        if (e.key === "Enter") {
                          e.preventDefault();
                          void renameChatById(c.id, sidebarTitleDraft);
                        } else if (e.key === "Escape") {
                          setSidebarEditId("");
                        }
                      }}
                      autoFocus
                    />
                    <button
                      type="button"
                      className="history-act confirm"
                      aria-label="保存会话名称"
                      disabled={operating}
                      onClick={() => void renameChatById(c.id, sidebarTitleDraft)}
                    >
                      <Check size={13} />
                    </button>
                    <button
                      type="button"
                      className="history-act"
                      aria-label="取消重命名"
                      onClick={() => setSidebarEditId("")}
                    >
                      <X size={13} />
                    </button>
                  </div>
                );
              }

              return (
                <div
                  key={c.id}
                  className={`history-row ${isActiveRow ? "active" : ""} ${isDeletingRow ? "confirming" : ""}`}
                >
                  <button
                    type="button"
                    className="history-open"
                    onClick={() => {
                      setSidebarDeleteId("");
                      switchChat(c.id);
                    }}
                  >
                    <MessageCircle size={15} />
                    <span>{chatLabel(c)}</span>
                  </button>
                  {isDeletingRow ? (
                    <div className="history-ops visible">
                      <button
                        type="button"
                        className="history-act danger"
                        title="确认删除该会话"
                        aria-label="确认删除该会话"
                        disabled={operating}
                        onClick={() => void deleteChatById(c.id)}
                      >
                        <Check size={13} />
                      </button>
                      <button
                        type="button"
                        className="history-act"
                        title="取消删除"
                        aria-label="取消删除"
                        onClick={() => setSidebarDeleteId("")}
                      >
                        <X size={13} />
                      </button>
                    </div>
                  ) : (
                    <>
                      <small className="history-count">{c.turns.length}</small>
                      <div className="history-ops">
                        <button
                          type="button"
                          className="history-act"
                          title="编辑会话名称"
                          aria-label="编辑会话名称"
                          disabled={operating}
                          onClick={(e) => {
                            e.stopPropagation();
                            setSidebarDeleteId("");
                            setSidebarEditId(c.id);
                            setSidebarTitleDraft(chatLabel(c));
                          }}
                        >
                          <Pencil size={12} />
                        </button>
                        <button
                          type="button"
                          className="history-act danger-hover"
                          title="删除会话"
                          aria-label="删除会话"
                          disabled={operating}
                          onClick={(e) => {
                            e.stopPropagation();
                            setSidebarEditId("");
                            setSidebarDeleteId(c.id);
                          }}
                        >
                          <Trash2 size={12} />
                        </button>
                      </div>
                    </>
                  )}
                </div>
              );
            });
          })()}
        </div>
        <div className="local">
          <i />
          {currentMaster.name}知识库 <small>{count} 条</small>
        </div>
      </aside>
      <main>
        <header className={showPools ? "pool-app-header" : undefined}>
          <button
            className="desktop"
            aria-label="切换侧栏"
            onClick={() => collapse(!collapsed)}
          >
            <PanelLeft size={19} />
          </button>
          <button
            className="mobile"
            aria-label="展开导航"
            onClick={() => setMenu(true)}
          >
            <Menu />
          </button>
          <span className="crumb-root">股道研习室</span>
          <span className="crumb-divider">/</span>
          <span className="crumb-master">{currentMaster.name}</span>
          <span className="crumb-divider">/</span>
          <span className="crumb-title">
            {showRadar
              ? "实战看板"
              : showPools
                ? "三日票池"
                : showObs
                ? "系统观测"
                : showMemory
                  ? "长期记忆"
                  : library
                    ? "思想体系"
                    : chat
                      ? chatLabel(chat)
                      : "新对话"}
          </span>
          <div className="header-actions">
            {!showRadar && !showObs && !showPools && !library && !showMemory && activeChatStock && (
              <button
                className="stock-jump-pill"
                title="跳转到实战看板并定位高亮该股票卡片"
                onClick={() =>
                  jumpToRadarStock(activeChatStock.code, activeChatStock.name)
                }
              >
                <Radar size={13} />
                看板定位 · {activeChatStock.name}({activeChatStock.code})
              </button>
            )}
            {(library || showMemory || showRadar || showObs || showPools) && (
              <button
                className="directory"
                onClick={() => switchChat(active, false, false, false, false)}
              >
                <ArrowLeft size={14} />
                返回对话
              </button>
            )}
            <div className="theme-switcher" role="group" aria-label="界面主题">
              {(
                [
                  { id: "light", label: "白天模式", Icon: Sun },
                  { id: "system", label: "跟随系统", Icon: Monitor },
                  { id: "dark", label: "夜晚模式", Icon: Moon },
                ] as { id: ThemeMode; label: string; Icon: typeof Sun }[]
              ).map(({ id, label, Icon }) => (
                <button
                  key={id}
                  type="button"
                  className={`theme-btn ${themeMode === id ? "active" : ""}`}
                  aria-pressed={themeMode === id}
                  title={label}
                  aria-label={label}
                  onClick={() => setThemeMode(id)}
                >
                  <Icon size={13} />
                </button>
              ))}
            </div>
            <div className="master-dropdown" ref={masterMenuRef}>
              <button
                type="button"
                className={`master-trigger ${masterMenuOpen ? "open" : ""}`}
                aria-expanded={masterMenuOpen}
                aria-haspopup="listbox"
                disabled={busy}
                title={currentMaster.tagline}
                onClick={() => setMasterMenuOpen((o) => !o)}
              >
                <Users size={14} />
                <span className="master-trigger-name">
                  {currentMaster.name}
                </span>
                <ChevronDown size={13} className="master-chevron" />
              </button>
              {masterMenuOpen && (
                <div className="master-menu" role="listbox" aria-label="切换大师">
                  <div className="master-menu-head">选择分析大师</div>
                  {(masters.length > 0 ? masters : [currentMaster]).map((m) => {
                    const selected = m.id === currentMaster.id;
                    return (
                      <button
                        type="button"
                        role="option"
                        aria-selected={selected}
                        key={m.id}
                        className={`master-option ${selected ? "selected" : ""}`}
                        onClick={() => {
                          setMasterMenuOpen(false);
                          void switchMaster(m.id);
                        }}
                      >
                        <div className="master-option-top">
                          <strong>{m.name}</strong>
                          <small>{m.count} 条知识</small>
                          {selected && (
                            <Check size={14} className="master-check" />
                          )}
                        </div>
                        {m.tagline && (
                          <span className="master-option-tag">{m.tagline}</span>
                        )}
                      </button>
                    );
                  })}
                  <div className="master-menu-foot">
                    可在 masters/ 目录按模板扩展更多流派大师
                  </div>
                </div>
              )}
            </div>
          </div>
        </header>
        <div className="scroll" ref={scrollRef} onScroll={handleScroll}>
          <div className={`page ${showRadar || showPools ? "radar-wide" : ""} ${showObs ? "obs-wide" : ""}`}>
            {showRadar ? (
              <ErrorBoundary label="实战看板">
                <RadarPanel
                  masterId={currentMaster.id}
                  masterName={currentMaster.name}
                  linkedSessions={linkedSessionsByStock}
                  focusStock={radarFocus}
                  onDiscussStock={openStockFromRadar}
                />
              </ErrorBoundary>
            ) : showPools ? (
              <ErrorBoundary label="三日票池">
                <ThreeDayPoolPanel
                  masterId={currentMaster.id}
                  boardScope={poolBoardScope}
                  onBoardScopeChange={changePoolBoardScope}
                  onDiscussStock={openStockFromRadar}
                  onActiveCount={setPoolCount}
                />
              </ErrorBoundary>
            ) : showObs ? (
              <ErrorBoundary label="系统观测台">
                <ObservabilityPanel
                  masterId={currentMaster.id}
                  masterName={currentMaster.name}
                  onOpenChat={(chatId) => switchChat(chatId, false, false, false, false)}
                  onStatsUpdated={(today, errors) =>
                    setObsBadge((prev) =>
                      prev.today === today && prev.errors === errors
                        ? prev
                        : { today, errors },
                    )
                  }
                />
              </ErrorBoundary>
            ) : showMemory ? (
              <section className="library memory-panel">
                <h1>跨会话长期记忆</h1>
                <p>
                  这些记忆全局跨大师共享，会在每次对话中自动注入，让每位大师都了解你的交易风格、盯盘条件和关注方向；你可以随时手动新增或删除。
                </p>
                <div className="memory-form">
                  <select
                    aria-label="记忆分类"
                    value={memCategory}
                    onChange={(e) => setMemCategory(e.target.value)}
                  >
                    <option value="style">交易风格</option>
                    <option value="watchlist">关注标的</option>
                    <option value="discipline">风控纪律</option>
                    <option value="general">个人画像</option>
                  </select>
                  <input
                    maxLength={200}
                    value={memDraft}
                    placeholder="例如：上班族无法全天盯盘，偏短线低吸与波段，关注人工智能主线"
                    onChange={(e) => setMemDraft(e.target.value)}
                    onKeyDown={(e) => {
                      if (e.key === "Enter") {
                        e.preventDefault();
                        void addMemory();
                      }
                    }}
                  />
                  <button
                    disabled={operating || !memDraft.trim()}
                    onClick={() => void addMemory()}
                  >
                    <Plus size={15} />
                    保存
                  </button>
                </div>
                {memories.length === 0 ? (
                  <p className="memory-empty">
                    还没有长期记忆。你可以在上方手动添加，或在聊天里直接告诉心哥“记住我偏短线波段、平时只能尾盘看盘”。
                  </p>
                ) : (
                  <div className="memory-list">
                    {memories.map((item) => (
                      <div className="memory-item" key={item.id}>
                        <span className="memory-tag">
                          {item.category === "style"
                            ? "交易风格"
                            : item.category === "watchlist"
                              ? "关注标的"
                              : item.category === "discipline"
                                ? "风控纪律"
                                : "个人画像"}
                        </span>
                        <span className="memory-text">{item.content}</span>
                        <button
                          aria-label="删除记忆"
                          disabled={operating}
                          onClick={() => void deleteMemory(item.id)}
                        >
                          <Trash2 size={14} />
                        </button>
                      </div>
                    ))}
                  </div>
                )}
              </section>
            ) : library ? (
              <section className="library">
                <h1>{currentMaster.name} · 炒股思想体系</h1>
                <p>
                  {currentMaster.tagline ||
                    "自上而下打通大局观与战法，点击任意专题直接开聊。"}
                </p>
                {framework.length > 0 && (
                  <div className="framework-grid">
                    {framework.map((layer) => (
                      <div className="framework-card" key={layer.layer}>
                        <strong>{layer.layer}</strong>
                        <p>{layer.summary}</p>
                      </div>
                    ))}
                  </div>
                )}
                {categories.length > 0
                  ? categories.map((group) => (
                      <div className="category-block" key={group.category}>
                        <h3>{group.category}</h3>
                        {group.items.map((item) => (
                          <button
                            className="topic"
                            key={item.id}
                            onClick={() => {
                              setMode("chat");
                              void ask(
                                `帮我系统讲讲「${item.name}」这套思路，核心前提和容易踩的坑是什么？`,
                                "chat",
                              );
                            }}
                          >
                            <div className="topic-body">
                              <strong>{item.name}</strong>
                              <small>{item.summary}</small>
                            </div>
                            <ArrowUpRight size={17} />
                          </button>
                        ))}
                      </div>
                    ))
                  : catalog.map((name, i) => (
                      <button
                        className="topic"
                        key={name}
                        onClick={() => {
                          setMode("chat");
                          void ask(name, "chat");
                        }}
                      >
                        <em>{String(i + 1).padStart(2, "0")}</em>
                        {name}
                        <ArrowUpRight size={17} />
                      </button>
                    ))}
              </section>
            ) : chat ? (
              <div className="dialog">
                {chat.turns.map((turn, i) => {
                  const isStreamingTurn =
                    busy && mode === "chat" && i === chat.turns.length - 1;
                  const turnKey = `${chat.id}:${i}`;
                  const isEditingThis =
                    editingTurn?.chatId === chat.id && editingTurn.index === i;
                  const isCopied = copiedTurnKey === turnKey;
                  return (
                    <div key={turnKey}>
                      <div className="question-wrap">
                        {isEditingThis ? (
                          <div className="question-editor">
                            <textarea
                              ref={editTextareaRef}
                              rows={2}
                              value={editDraft}
                              aria-label="编辑消息内容"
                              onCompositionStart={() => {
                                editComposingRef.current = true;
                              }}
                              onCompositionEnd={() => {
                                editComposingRef.current = false;
                              }}
                              onChange={(e) => setEditDraft(e.target.value)}
                              onKeyDown={(e) => {
                                if (e.key === "Escape") {
                                  e.preventDefault();
                                  setEditingTurn(null);
                                  setEditDraft("");
                                  return;
                                }
                                if (
                                  e.key === "Enter" &&
                                  !e.shiftKey &&
                                  !editComposingRef.current &&
                                  !e.nativeEvent.isComposing
                                ) {
                                  e.preventDefault();
                                  void handleResendEditedTurn(chat, i);
                                }
                              }}
                            />
                            <div className="question-editor-actions">
                              <button
                                type="button"
                                className="question-editor-cancel"
                                onClick={() => {
                                  setEditingTurn(null);
                                  setEditDraft("");
                                }}
                              >
                                取消
                              </button>
                              <button
                                type="button"
                                className="question-editor-send"
                                disabled={!editDraft.trim() || busy || operating}
                                onClick={() => void handleResendEditedTurn(chat, i)}
                              >
                                重新发送
                              </button>
                            </div>
                          </div>
                        ) : (
                          <>
                            <div className="question">{turn.question}</div>
                            <div
                              className={`question-actions ${isCopied ? "visible" : ""}`}
                            >
                              <button
                                type="button"
                                className={`question-action-btn ${isCopied ? "copied" : ""}`}
                                title={isCopied ? "已复制" : "复制内容"}
                                aria-label={isCopied ? "已复制" : "复制内容"}
                                onClick={() =>
                                  void handleCopyQuestion(turnKey, turn.question)
                                }
                              >
                                {isCopied ? (
                                  <Check size={14} />
                                ) : (
                                  <Copy size={14} />
                                )}
                              </button>
                              <button
                                type="button"
                                className="question-action-btn"
                                title="编辑消息"
                                aria-label="编辑消息"
                                disabled={busy || operating}
                                onClick={() => {
                                  setEditingTurn({ chatId: chat.id, index: i });
                                  setEditDraft(turn.question);
                                }}
                              >
                                <Pencil size={14} />
                              </button>
                            </div>
                          </>
                        )}
                      </div>
                      <Response
                        answer={turn.answer}
                        masterName={currentMaster.name}
                        otherMasters={otherMasters}
                        onAskOtherMaster={(targetMasterId) => {
                          const handoverNote = buildObjectiveHandover(
                            turn.answer.Market,
                          );
                          setActiveMaster(targetMasterId);
                          void fetchCatalogForMaster(targetMasterId).catch(
                            () => {},
                          );
                          void ask(turn.question, "chat", {
                            masterId: targetMasterId,
                            forceNewChat: true,
                            handoverNote,
                          });
                        }}
                        streaming={isStreamingTurn}
                        statusLabel={isStreamingTurn ? statusLabel : ""}
                      />
                    </div>
                  );
                })}
              </div>
            ) : (
              <section className="welcome">
                <Landscape />
                <h1>{currentMaster.name} · 今天想聊点什么？</h1>
                <p>
                  {currentMaster.tagline
                    ? `${currentMaster.tagline} — 学体系、拆战法，或输入股票代码与盘面一起推演。`
                    : "学体系、拆战法，或者把今天的大盘、板块和个股情况发给我一起推演。"}
                </p>
                <div className="suggestions">
                  {questions.map((q, i) => (
                    <button key={q} onClick={() => void ask(q, "chat")}>
                      <em>0{i + 1}</em>
                      <span>{q}</span>
                      <ArrowUpRight size={17} />
                    </button>
                  ))}
                </div>
              </section>
            )}
          </div>
        </div>
        {!showRadar && !showObs && !showPools && (
          <footer>
            {pendingRadarCtx && chat?.id === pendingRadarCtx.chatId && (
              <div className="radar-pending-ctx">
                <Radar size={13} />
                <span>
                  已带入{pendingRadarCtx.sceneLabel ?? "看板最新盘面"}：{pendingRadarCtx.name}（
                  {pendingRadarCtx.code}）
                  {pendingRadarCtx.capturedAt
                    ? ` · ${pendingRadarCtx.capturedAt}`
                    : ""}
                  ，直接提问会自动附带
                </span>
                <button
                  type="button"
                  disabled={busy}
                  onClick={() =>
                    void ask(
                      `结合刚同步的这份最新盘面，帮我更新一下 ${pendingRadarCtx.name}（${pendingRadarCtx.code}）接下来的强弱观察点和应对策略。`,
                      "chat",
                      { handoverNote: pendingRadarCtx.handoverNote },
                    )
                  }
                >
                  一键追问最新走势
                </button>
                <button
                  type="button"
                  className="close-ctx"
                  aria-label="清除附带盘面"
                  onClick={() => setPendingRadarCtx(null)}
                >
                  <X size={13} />
                </button>
              </div>
            )}
          {chat && (
            <div className="manage">
              <span className="saved-badge">
                <Database size={13} />
                已自动存入本机库 · {chat.turns.length} 轮
                {chat.summary_until_turn && chat.summary_until_turn > 0
                  ? `（已压缩前 ${chat.summary_until_turn} 轮）`
                  : ""}
              </span>
              {renaming ? (
                <div className="rename-inline">
                  <input
                    maxLength={60}
                    value={titleDraft}
                    aria-label="编辑会话标题"
                    onChange={(e) => setTitleDraft(e.target.value)}
                    onKeyDown={(e) => {
                      if (e.key === "Enter") {
                        e.preventDefault();
                        void submitRename();
                      } else if (e.key === "Escape") {
                        setRenaming(false);
                      }
                    }}
                    autoFocus
                  />
                  <button
                    disabled={operating}
                    onClick={() => void submitRename()}
                  >
                    <Check size={14} />
                    保存
                  </button>
                  <button onClick={() => setRenaming(false)}>取消</button>
                </div>
              ) : (
                <button
                  disabled={operating || busy}
                  onClick={() => {
                    setTitleDraft(chatLabel(chat));
                    setRenaming(true);
                    setConfirmDelete(false);
                  }}
                >
                  <Pencil size={13} />
                  重命名
                </button>
              )}
              <button
                disabled={operating || busy}
                onClick={() => void removeActiveChat()}
              >
                <Trash2 size={14} />
                {confirmDelete ? "确认删除此会话" : "删除"}
              </button>
              {confirmDelete && (
                <button onClick={() => setConfirmDelete(false)}>取消</button>
              )}
            </div>
          )}
          {error && <p role="alert">{error}</p>}
          <form
            onSubmit={(e) => {
              e.preventDefault();
              void ask(input);
            }}
          >
            <textarea
              ref={textareaRef}
              maxLength={MAX_QUESTION_CHARS}
              rows={2}
              aria-label={`和${currentMaster.name}对话`}
              placeholder={`向「${currentMaster.name}」提问：输入股票代码/名称分析涨跌原因，或问战法思想、粘贴盘面一起聊…`}
              value={input}
              disabled={busy}
              onChange={(e) => setInput(e.target.value)}
              onKeyDown={(e) => {
                if (
                  e.key === "Enter" &&
                  !e.shiftKey &&
                  !e.nativeEvent.isComposing
                ) {
                  e.preventDefault();
                  void ask(input);
                }
              }}
            />
            <div>
              <Leaf size={15} />
              <select
                aria-label="回答方式"
                value={mode}
                disabled={busy}
                onChange={(e) =>
                  setMode(e.target.value === "search" ? "search" : "chat")
                }
              >
                <option value="chat">和{currentMaster.name}对话</option>
                <option value="search">仅查知识原文</option>
              </select>
              {input.length > 300 && (
                <span className="char-count">
                  {input.length} / {MAX_QUESTION_CHARS}
                </span>
              )}
              {busy && statusLabel && (
                <span role="status" className="footer-status">
                  {statusLabel}
                </span>
              )}
              {busy ? (
                <button
                  type="button"
                  aria-label="停止"
                  onClick={() => {
                    request.current?.abort();
                    request.current = null;
                    setBusy(false);
                    setStatusLabel("");
                  }}
                >
                  <Square size={16} />
                </button>
              ) : (
                <button aria-label="发送" disabled={busy || !input.trim()}>
                  <ArrowUp size={21} />
                </button>
              )}
            </div>
          </form>
        </footer>
        )}
      </main>
    </div>
  );
}
