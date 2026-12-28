import type { Now } from "./parts.ts";

/** NowBar is one element that stays in the page. So a screen reader says each change one time. */
export const NowBar = ({ now }: { now: Now }) => (
  <div role="status" className={`nowbar ${now.kind}`}>
    <span className={`tag ${now.kind}`}>{now.word}</span>
    <div className="nowtext">
      <p>{now.text}</p>
      {now.sub && <p className="sub">{now.sub}</p>}
    </div>
    {now.ready && (
      <a id="onb-start" className="btn" href="#now/new">
        How to give a task
      </a>
    )}
  </div>
);
