import { useCallback, useSyncExternalStore } from "react";
import { statusOf, textOf } from "../api/client.ts";
import { load, signOutPage } from "../api/query.ts";
import { say } from "./message.ts";
import { createStore } from "./store.ts";

// An action has the ID of its button. An action that runs does not start a second
// time, also when the person goes to another page and comes back. Its error stays below
// the button until the action starts again or the person goes to another page.
interface Actions {
  busy: Record<string, true>;
  errors: Record<string, string>;
}
export const actions = createStore<Actions>({ busy: {}, errors: {} });

const without = <T>(of: Record<string, T>, id: string) => {
  const { [id]: _, ...rest } = of;
  return rest;
};

export const isBusy = (id?: string) => (id ? id in actions.get().busy : Object.keys(actions.get().busy).length > 0);
export const errorOf = (id: string) => actions.get().errors[id];
export const clearErrors = (starts = "") =>
  actions.set((a) => ({
    ...a,
    errors: Object.fromEntries(Object.entries(a.errors).filter(([k]) => !k.startsWith(starts))),
  }));
export const clearError = (id: string) =>
  actions.set((a) => (id in a.errors ? { ...a, errors: without(a.errors, id) } : a));

/** painted ends after the page shows the changes that were made before the call. */
export const painted = () => new Promise<void>((done) => window.setTimeout(() => window.setTimeout(done)));

interface How<T> {
  /** The message after a good action. */
  done?: string | ((result: T) => string | undefined);
  /** What the page reads after a good action. The default is load. */
  after?: (result: T) => unknown;
  /** What the page reads after a bad action. */
  failed?: () => unknown;
  /** Gives the element that gets the focus when the action took it away (a button that waits is off). */
  focus?: () => HTMLElement | null | undefined;
}

/** fault shows why the action id was not good. */
export function fault(id: string, e: unknown) {
  if (statusOf(e) === 401) return signOutPage();
  const text = textOf(e);
  actions.set((a) => ({ ...a, errors: { ...a.errors, [id]: text } }));
  say(`Not done: ${text}`);
}

/** act does the action of the button id. It gives false when the action was not good. */
export async function act<T>(id: string, f: () => Promise<T> | T, how: How<T> = {}): Promise<boolean> {
  if (isBusy(id)) return false;
  actions.set((a) => ({ busy: { ...a.busy, [id]: true }, errors: without(a.errors, id) }));
  let good = false;
  try {
    const result = await f();
    const text = typeof how.done === "function" ? how.done(result) : how.done;
    if (text) say(text);
    await (how.after ? how.after(result) : load());
    good = true;
  } catch (e) {
    fault(id, e);
    if (statusOf(e) !== 401) await how.failed?.();
  } finally {
    actions.set((a) => ({ ...a, busy: without(a.busy, id) }));
  }
  if (how.focus) {
    await painted();
    if (document.activeElement === document.body) how.focus()?.focus({ preventScroll: true });
  }
  return good;
}

export const useBusy = (id: string) => useSyncExternalStore(actions.subscribe, () => id in actions.get().busy);
export const useError = (id: string) =>
  useSyncExternalStore(
    actions.subscribe,
    useCallback(() => actions.get().errors[id], [id]),
  );

/** useAnyError tells if one of the actions has an error. */
export const useAnyError = (ids: string[]) =>
  useSyncExternalStore(actions.subscribe, () => ids.some((id) => id in actions.get().errors));

// The one question ("Do you want to stop this task?") that is open, by the ID of its button.
export const asking = createStore<string | null>(null);
