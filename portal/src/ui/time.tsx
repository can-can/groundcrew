import { useEffect, useState } from "react";
import { brokerTime } from "../api/queries.ts";

/** sinceText has two parts. A small sign shows only the first one. */
function sinceText(from: string): [string, string?] {
  const s = Math.max(0, Math.floor((brokerTime() - +new Date(from)) / 1000));
  if (s >= 48 * 3600) return [`${Math.floor(s / 86400)} days`];
  if (s >= 3600) return [`${Math.floor(s / 3600)} h`, ` ${Math.floor((s % 3600) / 60)} min`];
  return [`${Math.floor(s / 60)}:${String(s % 60).padStart(2, "0")}`];
}
/** Since is a clock that counts from a time of the broker. */
export function Since({ from }: { from: string }) {
  const [, draw] = useState(0);
  useEffect(() => {
    const timer = window.setInterval(() => draw((n) => n + 1), 1000);
    return () => window.clearInterval(timer);
  }, []);
  const [text, more] = sinceText(from);
  return (
    <time dateTime={from}>
      {text}
      {more && <span className="min">{more}</span>}
    </time>
  );
}

/** Live is one line that changes while the agent works: the new text pushes the old one up. */
export function Live({ text }: { text: string }) {
  const [is, set] = useState({ now: text, old: "" });
  if (is.now !== text) set({ now: text, old: is.now });
  return (
    <span className="live">
      <span key={is.now} className={is.old ? "comes" : ""} onAnimationEnd={() => set((x) => ({ ...x, old: "" }))}>
        {is.now}
      </span>
      {is.old && (
        <span key={`old:${is.old}`} className="goes" aria-hidden="true">
          {is.old}
        </span>
      )}
    </span>
  );
}
