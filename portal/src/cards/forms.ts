import { ApiError, enc, post, statusOf } from "../api/client.ts";
import { load } from "../api/query.ts";
import type { Card, CardAction, Platform } from "../api/types.ts";
import { asking, clearErrors, errorOf, isBusy } from "../lib/actions.ts";
import { say } from "../lib/message.ts";
import { createStore } from "../lib/store.ts";

// What the person does in the forms of the platform cards. It goes away at a change of
// the page: a typed secret does not stay in the page.

interface CardForm {
  /** The person opened the form, or was in one of its fields: a new read does not close it. */
  open: boolean;
  values: Record<string, string>;
  /** The field with the bad value, and its text. */
  bad?: { field: string; text: string };
  /** The secret fields that the page sent and forgot. */
  lost: string[];
  /** The broker told that it saved nothing. */
  kept: boolean;
}
const closed: CardForm = { open: false, values: {}, lost: [], kept: true };
export const cardForms = createStore<Record<string, CardForm>>({});
window.addEventListener("hashchange", () => cardForms.set({}));

const keyOf = (p: Platform, card: Card) => `${p.name}/${card.id}`;
export const cardID = (p: Platform, card: Card, id: string) => `pf-${p.name}-${card.id}-${id}`;
export const cardForm = (all: Record<string, CardForm>, p: Platform, card: Card) => all[keyOf(p, card)] || closed;
export const changeCard = (p: Platform, card: Card, change: Partial<CardForm>) =>
  cardForms.set((all) => ({ ...all, [keyOf(p, card)]: { ...cardForm(all, p, card), ...change } }));
export const typeInCard = (p: Platform, card: Card, field: string, text: string) =>
  cardForms.set((all) => {
    const old = cardForm(all, p, card);
    return { ...all, [keyOf(p, card)]: { ...old, open: true, values: { ...old.values, [field]: text } } };
  });

export function closeCard(p: Platform, card: Card) {
  cardForms.set(({ [keyOf(p, card)]: _, ...rest }) => rest);
  const id = cardID(p, card, "");
  if (asking.get()?.startsWith(id)) asking.set(null);
  clearErrors(id);
}
export const cardsOf = (p: Platform) => (p.connected && p.page?.cards) || [];
export const closePlatform = (p: Platform) => {
  for (const c of cardsOf(p)) closeCard(p, c);
};

export const hasForm = (card: Card) => !!card.fields?.length && !!card.actions?.some((a) => a.form);
/** needsForm: the step is open, so its form is there with no click. */
export const needsForm = (card: Card) => hasForm(card) && (card.state === "todo" || card.state === "failed");
/** inForm tells if the person works in the form of the card, or an action of the form waits. */
export const inForm = (p: Platform, card: Card) =>
  cardForm(cardForms.get(), p, card).open ||
  !!card.actions?.some((a) => {
    const id = cardID(p, card, a.id);
    return a.form && (asking.get() === id || isBusy(id));
  });

/** sendCard does an action of a card. A secret goes out of the page when the page sends it. */
export async function sendCard(p: Platform, card: Card, action: CardAction, force: boolean) {
  const { values } = cardForm(cardForms.get(), p, card);
  const body: Record<string, unknown> = { card: card.id, action: action.id, rev: card.rev || "" };
  if (force) body.force = true;
  let lost: string[] = [];
  if (action.form) {
    const fields = card.fields || [];
    const value = (id: string) => {
      const f = fields.find((x) => x.id === id);
      const v = values[id] ?? f?.value ?? "";
      return f?.check ? String(v === "true") : v.trim();
    };
    body.fields = Object.fromEntries(fields.map((f) => [f.id, value(f.id)]));
    lost = fields.filter((f) => f.secret && value(f.id)).map((f) => f.id);
    const secret = new Set(fields.filter((f) => f.secret).map((f) => f.id));
    changeCard(p, card, { values: Object.fromEntries(Object.entries(values).filter(([k]) => !secret.has(k))), lost });
  }
  changeCard(p, card, { bad: undefined, kept: true });
  asking.set(null);
  let answer: { text?: string } | null;
  try {
    answer = await post<{ text?: string } | null>(`api/platforms/${enc(p.name)}/act`, body);
  } catch (e) {
    const status = statusOf(e);
    changeCard(p, card, {
      kept: status >= 400 && status < 500,
      bad: e instanceof ApiError && e.field ? { field: e.field, text: e.message } : undefined,
    });
    if (status === 409) await load();
    throw e;
  }
  closeCard(p, card);
  if (answer?.text) say(answer.text);
}

/** cardFocus gives the place of the focus after an action of a card, or null for the usual one. */
export function cardFocus(p: Platform, card: Card, id: string): HTMLElement | null {
  const by = (end: string) => document.getElementById(cardID(p, card, end));
  const { bad, lost } = cardForm(cardForms.get(), p, card);
  if (bad && by(bad.field)) return by(bad.field);
  const own = document.getElementById(id);
  if (errorOf(id))
    return (
      (lost[0] && by(lost[0])) ||
      own ||
      document.getElementById(`step-${p.name}_${card.id}`) ||
      document.getElementById(`step-${p.name}`)
    );
  // The page Settings has one block for each card. The page Setup goes to the next step.
  const block = document.getElementById(`pf-sec-${p.name}-${card.id}`);
  return block && (by("change") || own || (card.fields?.[0] ? by(card.fields[0].id) : null) || block);
}
