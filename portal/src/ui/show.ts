import { flushSync } from "react-dom";
import { byID } from "./actions.tsx";

/** showThenFocus makes a change and gives the focus to an element that is there after it. */
export function showThenFocus(change: () => void, ...ids: string[]) {
  flushSync(change);
  for (const id of ids) {
    const e = byID(id);
    if (e) return e.focus();
  }
}
