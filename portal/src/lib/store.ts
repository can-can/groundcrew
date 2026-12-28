import { useSyncExternalStore } from "react";

export interface Store<T> {
  get: () => T;
  set: (next: T | ((old: T) => T)) => void;
  subscribe: (heard: () => void) => () => void;
}

/** createStore makes a value that lives outside the components. */
export function createStore<T>(first: T): Store<T> {
  let value = first;
  const heard = new Set<() => void>();
  return {
    get: () => value,
    set: (next) => {
      const now = next instanceof Function ? next(value) : next;
      if (Object.is(now, value)) return;
      value = now;
      for (const f of heard) f();
    },
    subscribe: (f) => {
      heard.add(f);
      return () => heard.delete(f);
    },
  };
}

/** useStore gives the value and draws the component again when it changes. */
export const useStore = <T>(store: Store<T>): T => useSyncExternalStore(store.subscribe, store.get);
