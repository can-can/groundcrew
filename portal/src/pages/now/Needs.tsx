import { useEffect, useState } from "react";
import { PostButton } from "../../ui/actions.tsx";
import { Section } from "../../ui/basics.tsx";
import { Icon } from "../../ui/Icon.tsx";
import type { Need } from "./needs.ts";

interface Shown {
  need: Need;
  gone: boolean;
}
/** useStay keeps a need that is done for one second, so the person sees that it is done. */
function useStay(needs: Need[]): Shown[] {
  const [shown, setShown] = useState<Shown[]>(() => needs.map((need) => ({ need, gone: false })));
  const next: Shown[] = needs.map((need) => ({ need, gone: false }));
  for (const [i, x] of shown.entries())
    if (!needs.some((n) => n.id === x.need.id)) next.splice(i, 0, { need: x.need, gone: true });
  if (JSON.stringify(next) !== JSON.stringify(shown)) setShown(next);
  const leaves = next
    .filter((x) => x.gone)
    .map((x) => x.need.id)
    .join();
  useEffect(() => {
    if (!leaves) return;
    const timer = window.setTimeout(() => setShown((all) => all.filter((x) => !x.gone)), 1000);
    return () => window.clearTimeout(timer);
  }, [leaves]);
  return next;
}

export function Needs({ needs }: { needs: Need[] }) {
  const shown = useStay(needs);
  return (
    <Section title="Needs you" sub={needs.length || ""} className="needs">
      <div>
        {shown.map(({ need, gone }) => (
          <NeedRow key={need.id} need={need} gone={gone} />
        ))}
        {!shown.length && (
          <div className="line">
            <span className="mark ok">
              <Icon name="ok" />
            </span>
            <span className="grow">Nothing needs you now.</span>
          </div>
        )}
      </div>
    </Section>
  );
}

const NeedRow = ({ need: n, gone }: { need: Need; gone: boolean }) => (
  <div className={`need${gone ? " gone" : ""}`} data-need={n.id} inert={gone}>
    <div>
      <div className="line">
        <span className={`mark ${gone ? "ok" : n.kind}`}>
          <Icon name={gone ? "ok" : "warn"} />
        </span>
        <div className="grow">
          <div className="name">{n.title}</div>
          {n.text && <div className="sub">{n.text}</div>}
        </div>
        {n.to && (
          <a className="btn" href={n.to[0]}>
            {n.to[1]}
          </a>
        )}
        {n.fault && (
          <PostButton path={`api/faults/${encodeURIComponent(n.fault)}/hide`} done="Hidden.">
            Hide
          </PostButton>
        )}
      </div>
    </div>
  </div>
);
