import { useEffect, useRef, useState } from "react";
import { ArrowRight, ShieldCheck } from "lucide-react";
import { Response, validAnswer, record, type Answer } from "./ResponseView";

type Strategy = {
  id: string;
  name: string;
  rules: { Label: string; Optional: boolean }[];
};
function validStrategy(s: unknown): s is Strategy {
  return (
    record(s) &&
    typeof s.id === "string" &&
    typeof s.name === "string" &&
    Array.isArray(s.rules) &&
    s.rules.every(
      (r) =>
        record(r) &&
        typeof r.Label === "string" &&
        typeof r.Optional === "boolean",
    )
  );
}

/** 独立快照不进入聊天历史，修改任一事实时立即撤销旧结论。 */
export function Compare() {
  const [strategies, setStrategies] = useState<Strategy[]>([]);
  const [topic, setTopic] = useState("");
  const [answer, setAnswer] = useState<Answer | null>(null);
  const [error, setError] = useState("");
  const [pending, setPending] = useState(false);
  const controller = useRef<AbortController | null>(null);
  const result = useRef<HTMLDivElement>(null);
  const strategy = strategies.find((s) => s.id === topic);
  useEffect(() => {
    const loading = new AbortController();
    async function load() {
      try {
        const res = await fetch("/api/strategies", {
          signal: AbortSignal.any([loading.signal, AbortSignal.timeout(8000)]),
        });
        const list: unknown = await res.json();
        if (
          !res.ok ||
          !Array.isArray(list) ||
          !list.every(validStrategy) ||
          !list.length
        )
          throw Error();
        setStrategies(list);
        setTopic(list[0].id);
      } catch {
        if (!loading.signal.aborted) setError("课程清单加载失败，请重新打开。");
      }
    }
    void load();
    return () => {
      loading.abort();
      controller.current?.abort();
    };
  }, []);
  useEffect(() => {
    if (answer) result.current?.scrollIntoView({ block: "start" });
  }, [answer]);
  async function submit(form: HTMLFormElement) {
    if (!strategy || pending) return;
    const values = new FormData(form);
    const facts = Object.fromEntries(
      strategy.rules.map((r, i) => [r.Label, values.get(`fact-${i}`)]),
    );
    const request = new AbortController();
    controller.current = request;
    setPending(true);
    setError("");
    try {
      const res = await fetch("/api/compare", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({
          topic,
          facts,
          symbol: values.get("symbol"),
          at: values.get("at"),
          period: values.get("period"),
          holding: values.get("holding"),
        }),
        signal: AbortSignal.any([request.signal, AbortSignal.timeout(8000)]),
      });
      const data: unknown = await res.json();
      if (!res.ok || !validAnswer(data)) throw Error();
      if (!request.signal.aborted) setAnswer(data);
    } catch {
      if (!request.signal.aborted)
        setError("请核对标的和上海时点，不能使用未来时间。");
    } finally {
      if (!request.signal.aborted) setPending(false);
    }
  }
  return (
    <section className="compare">
      <h1>条件对照</h1>
      <p>选一张教学卡，逐项核对你观察到的事实。可使用虚构案例。</p>
      <form
        onChange={() => {
          setAnswer(null);
          setError("");
        }}
        onSubmit={(e) => {
          e.preventDefault();
          void submit(e.currentTarget);
        }}
      >
        <fieldset disabled={pending}>
          <label>
            课程主题
            <select value={topic} onChange={(e) => setTopic(e.target.value)}>
              {strategies.map((s) => (
                <option value={s.id} key={s.id}>
                  {s.name}
                </option>
              ))}
            </select>
          </label>
          <div className="fields">
            <label>
              标的名称或代码
              <input
                required
                maxLength={50}
                name="symbol"
                placeholder="例如，案例 A"
              />
            </label>
            <label>
              分析时点 · 上海时间
              <input required type="datetime-local" name="at" />
            </label>
            <label>
              持仓状态
              <select name="holding" required defaultValue="">
                <option value="" disabled>
                  请选择
                </option>
                <option>未持仓</option>
                <option>已持仓</option>
              </select>
            </label>
            <label>
              操作周期
              <select name="period" required defaultValue="">
                <option value="" disabled>
                  请选择
                </option>
                <option>日内</option>
                <option>短线</option>
                <option>波段</option>
              </select>
            </label>
          </div>
          <h3>逐项核对</h3>
          {strategy?.rules.map((rule, i) => (
            <label className="fact" key={topic + i}>
              <span>
                {rule.Label}
                {rule.Optional && <small> 辅助项</small>}
              </span>
              <select name={`fact-${i}`}>
                {["未知", "满足", "不满足", "冲突"].map((value) => (
                  <option key={value}>{value}</option>
                ))}
              </select>
            </label>
          ))}
          <div className="action">
            <ShieldCheck size={16} />
            快照仅用于本次对照，不保存
            <button disabled={!strategy || pending}>
              查看结果
              <ArrowRight size={16} />
            </button>
          </div>
        </fieldset>
      </form>
      {error && <p role="alert">{error}</p>}
      <div ref={result}>{answer && <Response answer={answer} />}</div>
    </section>
  );
}
