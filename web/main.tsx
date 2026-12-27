import { useEffect, useRef, useState } from "react";
import { createRoot } from "react-dom/client";
import {
  ArrowUp,
  ArrowUpRight,
  BookOpen,
  Compass,
  LibraryBig,
  Menu,
  MessageCircle,
  Plus,
  Search,
  X,
  PanelLeft,
  Leaf,
} from "lucide-react";
import "./style.css";

import { Compare } from "./Compare";
import {
  Response,
  record,
  strings,
  validAnswer,
  type Answer,
} from "./response";
import { ClipboardCheck, Bookmark, Trash2, Square } from "lucide-react";
type Turn = { question: string; answer: Answer };
type Chat = { id: string; turns: Turn[] };
const questions = [
  "竞价三一要三项都排第一吗？",
  "如何判断题材的持续性？",
  "日内低吸分为哪六种形态？",
  "趋势股平台未破就会修复吗？",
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

function App() {
  const [catalog, setCatalog] = useState<string[]>([]);
  const [count, setCount] = useState(0);
  const [chats, setChats] = useState<Chat[]>([]);
  const [active, setActive] = useState("");
  const [input, setInput] = useState("");
  const [filter, setFilter] = useState("");
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);
  const [menu, setMenu] = useState(false);
  const [collapsed, collapse] = useState(false);
  const [library, setLibrary] = useState(false);
  const [compare, setCompare] = useState(false);
  const [mode, setMode] = useState("study");
  const [saved, setSaved] = useState<string[]>([]);
  const [saving, setSaving] = useState(false);
  const [confirmDelete, setConfirmDelete] = useState(false);
  const request = useRef<AbortController | null>(null);
  const bottom = useRef<HTMLDivElement>(null);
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
        )
          throw Error();
        setCatalog(data.topics);
        setCount(data.count);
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
              Array.isArray(c.turns) &&
              c.turns.length > 0 &&
              c.turns.every(
                (t) =>
                  record(t) &&
                  typeof t.question === "string" &&
                  validAnswer(t.answer),
              ),
          )
        )
          throw Error();
        setChats((old) => [
          ...old,
          ...data.filter((c) => !old.some((o) => o.id === c.id)),
        ]);
        setSaved(data.map((c) => c.id));
      } catch {
        if (!controller.signal.aborted) setError("无法读取本地历史。");
      }
    }
    void restore();
    void load();
    return () => {
      controller.abort();
      request.current?.abort();
    };
  }, []);
  useEffect(() => {
    bottom.current?.scrollIntoView();
  }, [chat, busy, library]);
  async function manage(remove: boolean) {
    if (!chat || saving) return;
    if (remove && !confirmDelete) {
      setConfirmDelete(true);
      return;
    }
    setSaving(true);
    setError("");
    try {
      const res = await fetch(
        remove ? `/api/history/${chat.id}` : "/api/history",
        {
          method: remove ? "DELETE" : "PUT",
          headers: { "Content-Type": "application/json" },
          body: remove ? undefined : JSON.stringify(chat),
          signal: AbortSignal.timeout(8000),
        },
      );
      if (!res.ok) throw Error();
      if (remove) {
        setChats((old) => old.filter((c) => c.id !== chat.id));
        setSaved((ids) => ids.filter((id) => id !== chat.id));
        switchChat("");
      } else {
        setSaved((ids) => [...ids.filter((id) => id !== chat.id), chat.id]);
        setConfirmDelete(false);
      }
    } catch {
      setError("操作失败，请检查本地服务和对话长度。");
    } finally {
      setSaving(false);
    }
  }
  function switchChat(id: string, browse = false, snapshot = false) {
    setCompare(snapshot);
    setConfirmDelete(false);
    request.current?.abort();
    request.current = null;
    setBusy(false);
    setMenu(false);
    setError("");
    setInput("");
    setActive(id);
    setLibrary(browse);
  }
  async function ask(text: string, answerMode = mode) {
    const question = text.trim();
    if (!question || request.current || saving) return;
    const controller = new AbortController();
    request.current = controller;
    setBusy(true);
    setError("");
    setMenu(false);
    setInput(question);
    try {
      const res = await fetch("/api/ask", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({
          question,
          mode: answerMode,
          previous: chat?.turns.at(-1)?.answer.Topic,
        }),
        signal: AbortSignal.any([
          controller.signal,
          AbortSignal.timeout(115000),
        ]),
      });
      const answer: unknown = await res.json();
      if (!res.ok || !validAnswer(answer)) throw Error();
      if (controller.signal.aborted) return;
      const next = {
        id: chat?.id ?? crypto.randomUUID(),
        turns: [...(chat?.turns ?? []), { question, answer }],
      };
      setChats((old) => [next, ...old.filter((c) => c.id !== next.id)]);
      setSaved((ids) => ids.filter((id) => id !== next.id));
      setConfirmDelete(false);
      setActive(next.id);
      setInput("");
      setLibrary(false);
    } catch {
      if (!controller.signal.aborted) setError("未能读取课程，请稍后重试。");
    } finally {
      if (request.current === controller) {
        request.current = null;
        setBusy(false);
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
          知识目录 <small>{catalog.length}</small>
        </button>
        <button
          className="nav compare-link"
          onClick={() => switchChat("", false, true)}
        >
          <ClipboardCheck size={18} />
          条件对照
        </button>
        <label className="search">
          <Search size={16} />
          <input
            placeholder="搜索对话与回答"
            value={filter}
            onChange={(e) => setFilter(e.target.value)}
          />
        </label>
        <h3>最近对话</h3>
        <div className="history">
          {!chats.length && <small>提问后，对话会出现在这里</small>}
          {chats
            .filter((c) =>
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
                {saved.includes(c.id) ? (
                  <Bookmark size={15} />
                ) : (
                  <MessageCircle size={15} />
                )}
                <span>{c.turns[0].question}</span>
              </button>
            ))}
        </div>
        <div className="local">
          <i />
          本地知识库 <small>{count} 段原文</small>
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
          课程研习室<span>/</span>
          {compare ? "条件对照" : library ? "知识目录" : "课程问答"}
          <button
            className="directory"
            onClick={() => switchChat("", !library && !compare)}
          >
            <Compass size={17} />
            {library || compare ? "返回问答" : "浏览目录"}
          </button>
        </header>
        <div className="scroll">
          <div className="page">
            {compare ? (
              <Compare />
            ) : library ? (
              <section>
                <h1>知识目录</h1>
                <p>选择主题，查看课程要点与原文。</p>
                {catalog.map((name, i) => (
                  <button
                    className="topic"
                    key={name}
                    onClick={() => {
                      setMode("study");
                      void ask(name, "study");
                    }}
                  >
                    <em>0{i + 1}</em>
                    {name}
                    <ArrowUpRight size={17} />
                  </button>
                ))}
              </section>
            ) : chat ? (
              <div className="dialog">
                {chat.turns.map((turn, i) => (
                  <div key={chat.id + i}>
                    <div className="question">{turn.question}</div>
                    <Response answer={turn.answer} />
                  </div>
                ))}
                <div ref={bottom} />
              </div>
            ) : (
              <section className="welcome">
                <Landscape />
                <h1>今天想学点什么？</h1>
                <p>从来去由心的课程中找答案，随时回看原文。</p>
                <div className="suggestions">
                  {questions.map((q, i) => (
                    <button key={q} onClick={() => ask(q)}>
                      <em>0{i + 1}</em>
                      {q}
                      <ArrowUpRight size={17} />
                    </button>
                  ))}
                </div>
              </section>
            )}
          </div>
        </div>
        {!compare && (
          <footer>
            {chat && (
              <div className="manage">
                <button
                  disabled={saving || busy || saved.includes(chat.id)}
                  onClick={() => manage(false)}
                >
                  <Bookmark size={14} />
                  {saved.includes(chat.id) ? "已保存到本机" : "保存对话"}
                </button>
                <button disabled={saving || busy} onClick={() => manage(true)}>
                  <Trash2 size={14} />
                  {confirmDelete ? "确认删除此对话" : "删除"}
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
                maxLength={500}
                rows={2}
                aria-label="课程问题"
                placeholder="输入课程问题，或搜索原文…"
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
                  onChange={(e) => setMode(e.target.value)}
                >
                  <option value="study">课程问答</option>
                  <option value="search">混合检索</option>
                  <option value="extract">AI 摘录</option>
                </select>
                {busy && <span role="status">正在准备回答…</span>}
                {busy ? (
                  <button
                    type="button"
                    aria-label="停止"
                    onClick={() => {
                      request.current?.abort();
                      request.current = null;
                      setBusy(false);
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
            <small>教学卡待复核，仅供学习。仅手动保存的对话会留在本机。</small>
          </footer>
        )}
      </main>
    </div>
  );
}
const root = document.getElementById("root");
if (root) createRoot(root).render(<App />);
