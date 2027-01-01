import { useEffect, useState } from "react";
import { inFolder } from "../../lib/command.ts";
import { PostButton } from "../../ui/actions.tsx";
import { Section } from "../../ui/basics.tsx";
import { Icon } from "../../ui/Icon.tsx";
import { CommandBox } from "../../ui/output.tsx";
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

export function Needs({ needs, onPassphrase }: { needs: Need[]; onPassphrase?: () => void }) {
  const shown = useStay(needs);
  return (
    <Section title="Needs you" sub={needs.length || ""} className="needs">
      <div>
        {shown.map(({ need, gone }) => (
          <NeedRow key={need.id} need={need} gone={gone} onPassphrase={onPassphrase} />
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

function NeedRow({ need: n, gone, onPassphrase }: { need: Need; gone: boolean; onPassphrase?: () => void }) {
  const [open, setOpen] = useState(false);
  return (
    <div className={`need${gone ? " gone" : ""}`} data-need={n.id} inert={gone}>
      <div>
        {n.moveKeyCommand && open ? (
          <div className="block stack" style={{ gap: "12px" }}>
            <div>
              <div className="name">{n.title}</div>
              <div className="sub">
                Run this in the terminal of the computer that runs Groundcrew{inFolder(n.moveKeyCommand)}. The tasks
                continue.
              </div>
            </div>
            <CommandBox id="copy-move-key" command={n.moveKeyCommand} />
            <div className="bar" style={{ padding: 0 }}>
              {n.choosePassphrase && onPassphrase && (
                <button type="button" className="lite" id="move-key-passphrase" onClick={onPassphrase}>
                  Use a passphrase
                </button>
              )}
              <button type="button" className="lite" onClick={() => setOpen(false)}>
                Close
              </button>
            </div>
          </div>
        ) : (
          <div className="line">
            <span className={`mark ${gone ? "ok" : n.kind}`}>
              <Icon name={gone ? "ok" : n.moveKeyCommand ? "lock" : "warn"} />
            </span>
            <div className="grow">
              <div className="name">{n.title}</div>
              {n.text && <div className="sub">{n.text}</div>}
            </div>
            {n.moveKeyCommand && (
              <button type="button" className="btn" id="open-move-key" onClick={() => setOpen(true)}>
                Open
              </button>
            )}
            {n.to && (
              <a className="btn" href={n.to[0]}>
                {n.to[1]}
              </a>
            )}
            {n.post && (
              <PostButton path={n.post[0]} done={n.post[2]}>
                {n.post[1]}
              </PostButton>
            )}
            {n.hide && (
              <PostButton path={n.hide} done="Hidden.">
                Hide
              </PostButton>
            )}
          </div>
        )}
      </div>
    </div>
  );
}
