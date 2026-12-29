import { useEffect, useRef, useState } from "react";
import { createRoot } from "react-dom/client";
import {
  ArrowUp,
  ArrowUpRight,
  BookOpen,
  Brain,
  Check,
  Compass,
  Database,
  Leaf,
  LibraryBig,
  Menu,
  MessageCircle,
  PanelLeft,
  Pencil,
  Plus,
  Search,
  Square,
  Trash2,
  X,
} from "lucide-react";
import "./style.css";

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
} from "./response";

type Turn = { question: string; answer: Answer };
type Chat = {
  id: string;
  title?: string;
  created_at?: number;
  updated_at?: number;
  summary?: string;
  summary_until_turn?: number;
  turns: Turn[];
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
const ACTIVE_CHAT_KEY = "gpjj:activeChat";

const questions = [
  "心哥，帮我看看 300059 今天为什么这样走？按你的思路怎么拆解？",
  "心哥，我是新手，你的整套炒股思想体系应该按什么顺序学？",
  "竞价三一到底怎么用？是不是非要三项都排第一？",
  "今天大盘缩量微跌，主线题材高潮后开始分化，前排顶一字、后排冲高回落，这盘面怎么看？",
];

/** 用多层等高线绘制远山，保持字号和插图在窄屏清晰。 */
function Landscape() {
  return (
    <svg className="landscape" viewBox="0 0 720 154" aria-hidden="true">
      <circle cx="467" cy="67" r="34" fill="#ce6345" />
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
            stroke="#566e60"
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

function chatLabel(c: Chat): string {
  return c.title?.trim() || c.turns[0]?.question || "新对话";
}

function App() {
  const [catalog, setCatalog] = useState<string[]>([]);
  const [categories, setCategories] = useState<CatalogCategory[]>([]);
  const [framework, setFramework] = useState<FrameworkLayer[]>([]);
  const [count, setCount] = useState(0);
  const [chats, setChats] = useState<Chat[]>([]);
  const [active, setActive] = useState("");
  const [input, setInput] = useState("");
  const [filter, setFilter] = useState("");
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);
  const [statusLabel, setStatusLabel] = useState("");
  const [menu, setMenu] = useState(false);
  const [collapsed, collapse] = useState(false);
  const [library, setLibrary] = useState(false);
  const [showMemory, setShowMemory] = useState(false);
  const [memories, setMemories] = useState<MemoryItem[]>([]);
  const [memCategory, setMemCategory] = useState("style");
  const [memDraft, setMemDraft] = useState("");
  const [mode, setMode] = useState<"chat" | "search">("chat");
  const [operating, setOperating] = useState(false);
  const [confirmDelete, setConfirmDelete] = useState(false);
  const [renaming, setRenaming] = useState(false);
  const [titleDraft, setTitleDraft] = useState("");
  const request = useRef<AbortController | null>(null);
  const scrollRef = useRef<HTMLDivElement>(null);
  const autoScrollRef = useRef(true);
  const lastScrollTopRef = useRef(0);
  const textareaRef = useRef<HTMLTextAreaElement>(null);
  const chat = chats.find((c) => c.id === active);

  useEffect(() => {
    const controller = new AbortController();
    async function load() {
      try {
        const res = await fetch("/api/catalog", {
          signal: AbortSignal.any([
            controller.signal,
            AbortSignal.timeout(8000),
          ]),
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
        setCatalog(data.topics);
        setCount(data.count);
        if (validCategories(data.categories)) setCategories(data.categories);
        if (validFramework(data.framework)) setFramework(data.framework);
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
        // 刷新页面后自动回到上次打开的持久化会话。
        try {
          const lastID = localStorage.getItem(ACTIVE_CHAT_KEY);
          if (lastID && data.some((c) => c.id === lastID)) {
            setActive((curr) => curr || lastID);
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

  async function removeActiveChat() {
    if (!chat || operating) return;
    if (!confirmDelete) {
      setConfirmDelete(true);
      return;
    }
    setOperating(true);
    setError("");
    try {
      const res = await fetch(`/api/history/${chat.id}`, {
        method: "DELETE",
        signal: AbortSignal.timeout(8000),
      });
      if (!res.ok) throw Error();
      setChats((old) => old.filter((c) => c.id !== chat.id));
      switchChat("");
    } catch {
      setError("删除会话失败，请检查本地服务。");
    } finally {
      setOperating(false);
    }
  }

  async function submitRename() {
    if (!chat || operating) return;
    const nextTitle = titleDraft.trim();
    if (!nextTitle) {
      setRenaming(false);
      return;
    }
    setOperating(true);
    setError("");
    try {
      const res = await fetch(`/api/history/${chat.id}`, {
        method: "PATCH",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ title: nextTitle }),
        signal: AbortSignal.timeout(8000),
      });
      if (!res.ok) throw Error();
      setChats((old) =>
        old.map((c) => (c.id === chat.id ? { ...c, title: nextTitle } : c)),
      );
      setRenaming(false);
    } catch {
      setError("重命名失败，标题长度需在 1 到 60 字之间。");
    } finally {
      setOperating(false);
    }
  }

  function switchChat(id: string, browse = false, memoryView = false) {
    setConfirmDelete(false);
    setRenaming(false);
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

  async function ask(text: string, answerMode: "chat" | "search" = mode) {
    const question = text.trim();
    if (!question || request.current || operating) return;
    const controller = new AbortController();
    request.current = controller;
    setBusy(true);
    setError("");
    setMenu(false);
    setLibrary(false);
    setConfirmDelete(false);
    setRenaming(false);
    autoScrollRef.current = true;

    const chatId = chat?.id ?? crypto.randomUUID();
    const currentTitle = chat?.title;
    const history = buildHistory(chat);
    const previous = chat?.turns.at(-1)?.answer.Topic ?? "";

    // 仅查课程原文沿用同步接口，同时传入 chat_id 自动持久化到数据库。
    if (answerMode === "search") {
      setInput(question);
      setStatusLabel("正在查找…");
      try {
        const res = await fetch("/api/ask", {
          method: "POST",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify({
            chat_id: chatId,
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
          title: currentTitle || question.slice(0, 32),
          turns: [...(chat?.turns ?? []), { question, answer }],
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

    // 默认“和心哥对话”走 SSE 流式接口，由后端在每轮完成后自动持久化到 SQLite。
    const initialTurns = chat?.turns ?? [];
    let latestAnswer: Answer = {
      Topic: "",
      Title: "来去由心",
      Message: "",
      Points: null,
      Sources: null,
    };
    const updateStreamingTurn = (
      updater: (ans: Answer) => Answer,
      nextTitle?: string,
    ) => {
      latestAnswer = updater(latestAnswer);
      const snapshot = latestAnswer;
      setChats((old) => {
        const existing = old.find((c) => c.id === chatId);
        const baseTurns = existing ? existing.turns.slice(0, -1) : initialTurns;
        const updatedChat: Chat = {
          id: chatId,
          title: nextTitle || existing?.title || currentTitle,
          turns: [...baseTurns, { question, answer: snapshot }],
        };
        return [updatedChat, ...old.filter((c) => c.id !== chatId)];
      });
    };

    setChats((old) => {
      const updatedChat: Chat = {
        id: chatId,
        title: currentTitle,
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
          question,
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
                : "来去由心";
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
            const persistedTitle =
              typeof payload.title === "string" && payload.title.trim()
                ? payload.title
                : undefined;
            updateStreamingTurn(() => finalAnswer, persistedTitle);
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
            <BookOpen size={21} />
          </span>
          来去由心
          <button
            className="mobile"
            aria-label="收起"
            onClick={() => setMenu(false)}
          >
            <X />
          </button>
        </div>
        <button className="new" onClick={() => switchChat("")}>
          <Plus size={19} />
          新建对话
        </button>
        <button className="nav" onClick={() => switchChat("", true)}>
          <LibraryBig size={18} />
          思想体系 <small>{catalog.length}</small>
        </button>
        <label className="search">
          <Search size={16} />
          <input
            placeholder="搜索历史会话"
            value={filter}
            onChange={(e) => setFilter(e.target.value)}
          />
        </label>
        <h3>已保存会话</h3>
        <div className="history">
          {!chats.length && <small>每次对话都会自动入库，可随时继续</small>}
          {chats
            .filter(
              (c) =>
                chatLabel(c).includes(filter) ||
                c.turns.some((t) =>
                  [
                    t.question,
                    t.answer.Title,
                    t.answer.Message,
                    ...(t.answer.Points ?? []).map((p) => p[1]),
                  ].some((text) => text.includes(filter)),
                ),
            )
            .map((c) => (
              <button
                key={c.id}
                className={active === c.id ? "active" : ""}
                onClick={() => switchChat(c.id)}
              >
                <MessageCircle size={15} />
                <span>{chatLabel(c)}</span>
                <small>{c.turns.length}</small>
              </button>
            ))}
        </div>
        <div className="local">
          <i />
          本地知识库 <small>{count} 条知识</small>
        </div>
      </aside>
      <main>
        <header>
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
          <span className="crumb-root">来去由心研习室</span>
          <span>/</span>
          <span className="crumb-title">
            {showMemory
              ? "长期记忆"
              : library
                ? "思想体系"
                : chat
                  ? chatLabel(chat)
                  : "对话交流"}
          </span>
          <div className="header-actions">
            <button
              className={`directory ${showMemory ? "active" : ""}`}
              onClick={() => switchChat(active, false, !showMemory)}
            >
              <Brain size={16} />
              记忆{memories.length > 0 ? ` · ${memories.length}` : ""}
            </button>
            <button
              className="directory"
              onClick={() => switchChat(active, !library, false)}
            >
              <Compass size={17} />
              {library ? "返回对话" : "看体系目录"}
            </button>
          </div>
        </header>
        <div className="scroll" ref={scrollRef} onScroll={handleScroll}>
          <div className="page">
            {showMemory ? (
              <section className="library memory-panel">
                <h1>跨会话长期记忆</h1>
                <p>
                  这些记忆会在每次对话中自动注入，让来去由心记住你的交易风格、盯盘条件和关注方向；你可以随时手动新增或删除。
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
                <h1>来去由心炒股思想体系</h1>
                <p>自上而下打通大局观与战法，点击任意专题直接开聊。</p>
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
                                `心哥，帮我系统讲讲「${item.name}」这套思路，核心前提和容易踩的坑是什么？`,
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
                  return (
                    <div key={chat.id + i}>
                      <div className="question">{turn.question}</div>
                      <Response
                        answer={turn.answer}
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
                <h1>老铁，今天想聊点什么？</h1>
                <p>
                  学体系、拆战法，或者把今天的大盘、板块和个股情况发给我一起推演。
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
        <footer>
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
              aria-label="和来去由心对话"
              placeholder="输入股票代码/名称分析涨跌原因，或问战法思想、粘贴盘面一起聊…"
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
                <option value="chat">和心哥对话</option>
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
          <small>
            所有会话自动持久化至本机 SQLite 数据库，刷新或重启后可随时续聊；推演仅供参考，不构成收益保证。
          </small>
        </footer>
      </main>
    </div>
  );
}

const root = document.getElementById("root");
if (root) createRoot(root).render(<App />);
