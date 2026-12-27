import { useEffect, useRef, useState } from "react";
import { BookOpen, ChevronDown } from "lucide-react";
type Source = {
  ID: string;
  Title: string;
  Text: string;
  Marker: string;
  Line: number;
};
export type Answer = {
  Topic: string;
  Title: string;
  Message: string;
  Points: string[][] | null;
  Sources: Source[] | null;
};
export function record(value: unknown): value is Record<string, unknown> {
  return typeof value === "object" && value !== null;
}
export function strings(value: unknown): value is string[] {
  return (
    Array.isArray(value) && value.every((item) => typeof item === "string")
  );
}
export function validAnswer(a: unknown): a is Answer {
  return (
    record(a) &&
    strings([a.Topic, a.Title, a.Message]) &&
    (a.Points === null ||
      (Array.isArray(a.Points) &&
        a.Points.every((p) => strings(p) && p.length === 4))) &&
    (a.Sources === null ||
      (Array.isArray(a.Sources) &&
        a.Sources.every(
          (s) =>
            record(s) &&
            strings([s.ID, s.Title, s.Text, s.Marker]) &&
            typeof s.Line === "number",
        )))
  );
}

export function Response({ answer }: { answer: Answer }) {
  const [selected, select] = useState("");
  const [sourcesOpen, setSourcesOpen] = useState(false);
  const opened = useRef<HTMLQuoteElement>(null);
  useEffect(() => {
    opened.current?.scrollIntoView({ block: "nearest" });
  }, [selected]);
  const sources = answer.Sources ?? [];
  return (
    <article>
      <h2>{answer.Title}</h2>
      {answer.Message.split(/\n\s*\n/).filter(Boolean).map((paragraph, i) => (
        <p key={i}>{paragraph}</p>
      ))}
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
      {sources.length > 0 && (
        <div className="sources">
          <button
            type="button"
            aria-expanded={sourcesOpen}
            onClick={() => setSourcesOpen(!sourcesOpen)}
          >
            <strong><BookOpen size={16} /> 课程出处 · {sources.length}</strong>
            <ChevronDown size={16} />
          </button>
          {sourcesOpen && sources.map((s, i) => (
            <div key={s.ID}>
              <button
                aria-expanded={selected === s.ID}
                onClick={() => select(selected === s.ID ? "" : s.ID)}
              >
                <span>
                  {i + 1}　{s.Title}　<small>原段 {s.ID.split(":")[1]}</small>
                </span>
                <ChevronDown size={16} />
              </button>
              {selected === s.ID && (
                <blockquote ref={opened}>
                  <small>
                    {s.ID} · 第 {s.Line} 行<br />
                    {s.Marker}
                  </small>
                  {s.Text}
                </blockquote>
              )}
            </div>
          ))}
        </div>
      )}
    </article>
  );
}
