import type { ReactNode } from "react";
import type { Card, CardAction, CardField, CardLine, CardTable, Platform } from "../api/types.ts";
import { asking, actions as running, useError } from "../lib/actions.ts";
import { clock, count, webAddress } from "../lib/format.ts";
import { stepDo } from "../lib/step-action.ts";
import { useStore } from "../lib/store.ts";
import { ActButton, AskBox, ErrorLine } from "../ui/actions.tsx";
import { Fault, OutLink } from "../ui/basics.tsx";
import { FieldBox } from "../ui/fields.tsx";
import { type Look, stepLook } from "../ui/StepRow.tsx";
import { showThenFocus } from "../ui/show.ts";
import {
  cardFocus,
  cardForm,
  cardForms,
  cardID,
  changeCard,
  closeCard,
  hasForm,
  inForm,
  needsForm,
  sendCard,
  typeInCard,
} from "./forms.ts";

// The cards of a task platform (GET api/platforms). Their texts come from the adapter:
// they go on the page only as text, and only an http or https address becomes a link.

export const awayText = (p: Platform) =>
  `The adapter of ${p.title} does not answer${p.away_since ? ` since ${clock(p.away_since)}` : ""}. The tasks continue.`;

/** cardLook is the look of the state of a card. The card can have its own word for it. */
export const cardLook = (card: Card, open: boolean): Look => {
  const look = stepLook(card.state, open);
  return card.tag ? { ...look, word: card.tag } : look;
};

/** CardLines shows the lines and the links. Steps that come one after the other are one list. */
function CardLines({ lines }: { lines: CardLine[] }) {
  const out: ReactNode[] = [];
  let steps: string[] = [];
  const flush = (key: number) => {
    if (!steps.length) return;
    out.push(
      <ol className="steps" key={`steps-${key}`}>
        {steps.map((t) => (
          <li key={t}>{t}</li>
        ))}
      </ol>,
    );
    steps = [];
  };
  lines.forEach((ln, i) => {
    if (!ln.url && ln.kind === "step") {
      steps.push(ln.text);
      return;
    }
    flush(i);
    const key = `${i}-${ln.text}`;
    const to = webAddress(ln.url);
    if (to)
      out.push(
        <div className="bar" key={key}>
          <OutLink className="btn" href={to.href}>
            {ln.text || to.host}
          </OutLink>
          <span className="sub">{to.host}</span>
        </div>,
      );
    else
      out.push(
        <p className={ln.url ? "sub" : ["error", "sub"].includes(ln.kind || "") ? ln.kind : undefined} key={key}>
          {ln.text || ln.url}
        </p>,
      );
  });
  flush(lines.length);
  return out;
}

function Cell({ text }: { text: string }) {
  const [name, ...more] = text.split("\n");
  if (!more.length) return <td>{name}</td>;
  return (
    <td>
      <div className="name">{name}</div>
      {more.map((t) => (
        <div className="sub" key={t}>
          {t}
        </div>
      ))}
    </td>
  );
}

function Table({ table }: { table: CardTable }) {
  const title = table.title;
  const heads = table.heads || []; // an adapter can send null for an empty list
  const rows = table.rows || [];
  const columns = Math.max(heads.length, 1, ...rows.map((r) => r.cells?.length || 0));
  return (
    <>
      {title && <h3>{title}</h3>}
      <div className="plan">
        <table className="skills" aria-label={title || "Table"}>
          {heads.length > 0 && (
            <thead>
              <tr>
                {heads.map((h) => (
                  <th scope="col" key={h}>
                    {h}
                  </th>
                ))}
              </tr>
            </thead>
          )}
          <tbody>
            {rows.flatMap((r, i) => {
              // biome-ignore-start lint/suspicious/noArrayIndexKey: a row and a cell have no other name
              const row = (
                <tr key={i} className={r.bad ? "bad" : undefined}>
                  {r.cells?.map((c, n) => (
                    <Cell key={n} text={String(c ?? "")} />
                  ))}
                </tr>
              );
              if (!r.note) return [row];
              const note = (
                <tr key={`note-${i}`} className={`note${r.bad ? " bad" : ""}`}>
                  <td colSpan={columns}>
                    <p className={r.bad ? "error" : "sub"}>{r.note}</p>
                  </td>
                </tr>
              );
              // biome-ignore-end lint/suspicious/noArrayIndexKey: a row and a cell have no other name
              return [row, note];
            })}
          </tbody>
        </table>
      </div>
    </>
  );
}

/** endsNow: the action ends runs that are active. */
const endsNow = (p: Platform, a: CardAction) => !!a.ends_runs && p.runs > 0;
function askText(p: Platform, a: CardAction): string {
  const runs = !a.ends_runs
    ? ""
    : p.runs === 1
      ? `1 run of ${p.title} is active. This change ends it.`
      : p.runs > 0
        ? `${p.runs} runs of ${p.title} are active. This change ends them.`
        : !a.confirm && `No run of ${p.title} is active now.`;
  return [runs, a.confirm].filter(Boolean).join(" ");
}
const yesText = (p: Platform, a: CardAction) =>
  endsNow(p, a) ? `End ${count(p.runs, "run", "runs")} and ${a.text.toLowerCase()}` : a.text;

interface CardProps {
  platform: Platform;
  card: Card;
}

const send = (p: Platform, card: Card, a: CardAction, force: boolean) => {
  const id = cardID(p, card, a.id);
  void stepDo(
    id,
    () => sendCard(p, card, a, force),
    "",
    () => cardFocus(p, card, id),
  );
};

function ActionButton({ platform: p, card, action: a, off }: CardProps & { action: CardAction; off: boolean }) {
  const id = cardID(p, card, a.id);
  return (
    <ActButton
      id={id}
      className={a.look || ""}
      disabled={off}
      onClick={() => (a.confirm || endsNow(p, a) ? asking.set(id) : send(p, card, a, false))}
    >
      {a.text}
    </ActButton>
  );
}

function CardFieldBox({ platform: p, card, field: f, off }: CardProps & { field: CardField; off: boolean }) {
  const { values, bad, lost } = cardForm(useStore(cardForms), p, card);
  const id = cardID(p, card, f.id);
  const error = !off && bad?.field === f.id ? bad.text : "";
  const value = values[f.id] ?? f.value ?? "";
  // The person is in the form now: a new read does not close it.
  const enter = () => changeCard(p, card, { open: true });
  if (f.check)
    return (
      <div>
        <label className="pick" htmlFor={id}>
          <input
            id={id}
            type="checkbox"
            checked={value === "true"}
            disabled={off}
            onFocus={enter}
            onChange={(ev) => typeInCard(p, card, f.id, String(ev.target.checked))}
          />
          <span>{f.label}</span>
        </label>
        {error && <Fault id={`${id}-error`}>{error}</Fault>}
        {f.help && (
          <p className="sub" id={`${id}-help`}>
            {f.help}
          </p>
        )}
      </div>
    );
  return (
    <FieldBox
      id={id}
      label={f.label}
      help={f.help}
      error={error}
      type={f.secret ? "password" : "text"}
      placeholder={f.secret && lost.includes(f.id) ? "Type the secret again" : f.placeholder || ""}
      disabled={off}
      onFocus={enter}
      value={value}
      onText={(t) => typeInCard(p, card, f.id, t)}
    />
  );
}

/** ActionError is the error of an action. An error of a field is below the field. */
function ActionError({ platform: p, card, action: a }: CardProps & { action: CardAction }) {
  const { bad } = cardForm(useStore(cardForms), p, card);
  return bad && a.form ? null : <ErrorLine id={cardID(p, card, a.id)} />;
}

/** LostSecrets tells that the page does not have the secrets of the action that failed. */
function LostSecrets({ platform: p, card, action: a }: CardProps & { action: CardAction }) {
  const { lost, kept } = cardForm(useStore(cardForms), p, card);
  if (!useError(cardID(p, card, a.id)) || !lost.length) return null;
  return (
    <p>
      {kept ? "Nothing is saved. " : "The page cannot tell if the change is saved. "}
      Type {lost.length === 1 ? "the secret" : "the secrets"} again: this page does not keep a secret after sending.
    </p>
  );
}

/** cardHasBody tells if CardBody has something to show. */
export const cardHasBody = (card: Card) =>
  !!(card.lines?.length || card.tables?.length || card.fields?.length || card.actions?.length);

/** CardBody is what is below the name of a card: its texts, its form and its buttons. */
export function CardBody({ platform: p, card, smallChange }: CardProps & { smallChange?: boolean }) {
  useStore(cardForms);
  const { busy } = useStore(running);
  const question = useStore(asking);
  const fields = card.fields || [];
  const actions = card.actions || [];
  const ask = actions.find((a) => cardID(p, card, a.id) === question);
  const off = actions.some((a) => cardID(p, card, a.id) in busy);
  const needed = needsForm(card);
  const open = hasForm(card) && (needed || inForm(p, card));
  const change = cardID(p, card, "change");
  const button = (a: CardAction) => <ActionButton key={a.id} platform={p} card={card} action={a} off={off} />;
  const buttons = [
    ...(open ? actions.filter((a) => a.form).map(button) : []),
    open && !needed && !off && (
      <button
        type="button"
        key="cancel"
        id={cardID(p, card, "cancel")}
        onClick={() => showThenFocus(() => closeCard(p, card), change, `step-${p.name}_${card.id}`, `step-${p.name}`)}
      >
        Cancel
      </button>
    ),
    !open && hasForm(card) && (
      <button
        type="button"
        key="change"
        id={change}
        className={smallChange ? "small" : undefined}
        onClick={() => showThenFocus(() => changeCard(p, card, { open: true }), cardID(p, card, fields[0].id))}
      >
        Change
      </button>
    ),
    ...actions.filter((a) => !a.form).map(button),
  ].filter(Boolean);
  return (
    <>
      <CardLines lines={card.lines || []} />
      {card.tables?.map((t, i) => (
        // biome-ignore lint/suspicious/noArrayIndexKey: a table can have no title
        <Table key={i} table={t} />
      ))}
      {open && (
        <div className="fields">
          {fields.map((f) => (
            <CardFieldBox key={f.id} platform={p} card={card} field={f} off={off} />
          ))}
        </div>
      )}
      {actions.map((a) => (
        <ActionError key={a.id} platform={p} card={card} action={a} />
      ))}
      {!off && actions.filter((a) => a.form).map((a) => <LostSecrets key={a.id} platform={p} card={card} action={a} />)}
      {ask ? (
        <AskBox
          text={askText(p, ask)}
          label={askText(p, ask)}
          yes={yesText(p, ask)}
          sureID={cardID(p, card, "sure")}
          keepID={cardID(p, card, "keep")}
          onYes={() => {
            asking.set(null);
            send(p, card, ask, endsNow(p, ask));
          }}
          onKeep={() => showThenFocus(() => asking.set(null), cardID(p, card, ask.id))}
        />
      ) : (
        buttons.length > 0 && <div className="bar">{buttons}</div>
      )}
      {open && fields.some((f) => f.secret) && (
        <p className="sub">
          {off
            ? `Groundcrew checks the values with ${p.title}.`
            : "The broker keeps the secrets. This page does not show them again."}
        </p>
      )}
    </>
  );
}
