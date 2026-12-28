import { textOf } from "../api/client.ts";
import { useBroker, useOnboarding, usePlatforms } from "../api/queries.ts";
import type { Card, Onboarding, Platform } from "../api/types.ts";
import { count } from "../lib/format.ts";
import { href } from "../lib/route.ts";
import { optionalPartIDs, stepOf } from "../lib/steps.ts";
import { ErrorLine } from "../ui/actions.tsx";
import { Fault, Section, ShortRow, Tag } from "../ui/basics.tsx";
import { AddBody, AddButton, adapterLook, addID, canAdd, Removal, Working } from "./Adapter.tsx";
import { awayText, CardBody, cardLook } from "./CardBody.tsx";
import { cardsOf, needsForm } from "./forms.ts";

const canChange = (c: Card) => !!(c.fields?.length || c.actions?.length);

/** agentsText tells how many agents a platform has, and in how many workspaces. */
function agentsText({ agents: list = [] }: Platform) {
  const scopes = new Set(list.map((a) => a.scope).filter(Boolean)).size;
  const agents = count(list.length, "agent", "agents");
  return scopes ? `${agents} in ${count(scopes, "workspace", "workspaces")}` : agents;
}

/** adding: the setup helper adds the adapter of p, or that failed. Its row in the list tells it. */
const adding = (p: Platform) => p.adapter?.action === "add";
const removing = (p: Platform) => p.adapter?.action === "remove" && p.adapter.state === "running";

/**
 * PlatformSections has the list of the platforms, and one section for each platform that is
 * away or that has something to change. Setup shows a complete platform in only one row.
 */
export function PlatformSections() {
  const { data, error } = usePlatforms();
  const { data: d } = useOnboarding();
  const s = useBroker();
  // The platforms whose adapter is not there: they are optional parts with no page of a platform.
  const others = d && data ? optionalPartIDs(d).filter((id) => id !== "macos" && !data.some((p) => p.name === id)) : [];
  return (
    <>
      <Section title="Task platforms" sub="They give tasks to the agents" className="short">
        {error && (
          <div className="block">
            <Fault>The broker cannot read the platforms: {textOf(error)}</Fault>
          </div>
        )}
        {data?.map((p) =>
          d && adding(p) ? (
            <AdapterRow key={p.name} id={p.name} title={p.title} d={d} />
          ) : (
            <PlatformRow key={p.name} platform={p} />
          ),
        )}
        {d && others.map((id) => <AdapterRow key={id} id={id} title={s.platforms?.[id] || id} d={d} />)}
        {data && !data.length && !others.length && (
          <p className="empty">
            There are none. Tasks come from this portal and from a terminal. You can add one when the core part in{" "}
            <a href={href("settings", "setup")}>Setup</a> is complete.
          </p>
        )}
      </Section>
      {data?.map((p) => (
        <PlatformSection key={p.name} platform={p} />
      ))}
    </>
  );
}

function PlatformRow({ platform: p }: { platform: Platform }) {
  const { adapter: work } = p;
  if (work && removing(p))
    return (
      <ShortRow
        name={p.title}
        sub={<Working step={{ detail: work.text, progress: { done: work.done || 0, total: work.total || 0 } }} />}
      >
        <Tag kind="run">Removing</Tag>
      </ShortRow>
    );
  // The adapter answers, and it has no settings yet, or they do not work.
  const open = cardsOf(p).find(needsForm);
  if (open) {
    const look = cardLook(open, true);
    return (
      <ShortRow name={p.title} sub={`See "${open.title}" below`}>
        <Tag kind={look.tag}>{look.word}</Tag>
      </ShortRow>
    );
  }
  return (
    <ShortRow name={p.title} sub={p.connected ? agentsText(p) : "Its adapter does not answer"}>
      <Tag kind={p.connected ? "run" : "bad"}>{p.connected ? "Connected" : "No answer"}</Tag>
    </ShortRow>
  );
}

/** AdapterRow is a platform whose adapter is not there yet. */
function AdapterRow({ id, title, d }: { id: string; title: string; d: Onboarding }) {
  const st = stepOf(d, id);
  const step = st?.state === "done" ? stepOf(d, `${id}_add`) : undefined;
  const look = step && adapterLook(step);
  return (
    <div id={`adapter-${id}`} tabIndex={-1}>
      <ShortRow name={`${title} adapter`} sub={st?.source !== "file" && st?.detail}>
        {look ? (
          <Tag kind={look.tag}>{look.word}</Tag>
        ) : canAdd(st) ? (
          <AddButton name={id} look="" />
        ) : (
          <a className="btn" href={href("settings", "setup")}>
            Add adapter
          </a>
        )}
      </ShortRow>
      {step && (
        <div className="block cardform work">
          <AddBody name={id} step={step} />
        </div>
      )}
      <ErrorLine id={addID(id)} />
    </div>
  );
}

function PlatformSection({ platform: p }: { platform: Platform }) {
  if (adding(p) || removing(p)) return null;
  if (!p.connected)
    return (
      <Section title={p.title} className="short problem">
        <div className="block">
          <Fault>{awayText(p)}</Fault>
        </div>
        <Removal platform={p} />
      </Section>
    );
  const cards = cardsOf(p).filter(canChange);
  if (!cards.length && !p.can_remove) return null;
  return (
    <Section title={p.title} className={cards.some((c) => c.state === "failed") ? "short problem" : "short"}>
      <div>
        {cards.map((card) => {
          const look = cardLook(card, card.state === "todo" || card.state === "failed");
          return (
            <div className="block cardform" id={`pf-sec-${p.name}-${card.id}`} tabIndex={-1} key={card.id}>
              <div className="row">
                <div>
                  <div className="name">{card.title}</div>
                </div>
                <Tag kind={look.tag}>{look.word}</Tag>
              </div>
              <CardBody platform={p} card={card} />
            </div>
          );
        })}
      </div>
      <Removal platform={p} />
    </Section>
  );
}
