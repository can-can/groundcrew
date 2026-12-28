import { onboardingNow } from "../api/queries.ts";
import { act, errorOf } from "./actions.ts";
import { isOpen, partSteps } from "./steps.ts";

const byID = (id: string) => document.getElementById(id);
/** The ID of the two buttons of an optional part. */
export const choiceID = (choice: "yes" | "no", part: string) => `onb-${choice}-${part}`;
const isChoice = (id: string) => /^onb-(?:yes|no)-[a-z0-9_-]+$/.test(id);

/**
 * focusAfter gives the next place of a lost focus on the page Setup. After an error, the
 * control of the action. After the start of a run, its output. If not, the first control
 * of the open step in the same part. A row with no control gets the focus itself. After
 * the choice for an optional part, the part gets it: its new buttons do a different thing
 * than the old ones.
 */
function focusAfter(id: string, part: string): HTMLElement | null {
  if (errorOf(id)) return id === "onb-save" ? byID("onb-gh") || byID("step-github") : byID(id) || byID(`step-${part}`);
  if (id === "onb-run") return byID("onb-log") || byID("step-first_run");
  if (isChoice(id)) return byID(`step-${part}`);
  const d = onboardingNow();
  const st = d && partSteps(d, part).find(isOpen);
  const core = !st ? "github" : st.who === "terminal" ? "installed" : st.id;
  const row = part === "core" ? byID(`step-${core}`) : (st && byID(`step-${st.id}`)) || byID(`step-${part}`);
  return row?.querySelector<HTMLElement>(".in input, .in button") || row;
}

/**
 * stepDo does the action of a step. A lost focus (the button was off, or it is not there
 * now) gets a new place: the one of own, or that of focusAfter. The optional part of the
 * button is read before the page changes.
 */
export function stepDo(id: string, f: () => unknown, done = "", own?: () => HTMLElement | null) {
  const part = byID(id)?.closest<HTMLElement>("[data-part]")?.dataset.part || "core";
  return act(id, async () => f(), { done, focus: () => own?.() || focusAfter(id, part) });
}
