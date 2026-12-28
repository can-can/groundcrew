import type { Onboarding, Step } from "../api/types.ts";
import { isBusy } from "./actions.ts";

// The steps of the page Setup and of the onboarding (GET api/onboarding).

type Steps = Pick<Onboarding, "steps">;

export const stepOf = (d: Steps, id: string) => d.steps.find((st) => st.id === id);
export const isClosed = (st: Step) => st.state === "done" || st.state === "skipped";
/** A question about an optional part ("ask") can wait: it is not an open step. */
export const isOpen = (st: Step) => !isClosed(st) && st.state !== "ask";
export const partSteps = (d: Steps, part: string) => d.steps.filter((st) => st.part === part);
export const partIDs = (d: Steps) => [...new Set(d.steps.map((st) => st.part))];
export const optionalPartIDs = (d: Steps) => partIDs(d).filter((id) => id !== "core" && id !== "skills");
export const questions = (d: Steps) => d.steps.filter((st) => st.state === "ask").length;
export const openStep = (d: Steps) => d.steps.find(isOpen);
export const coreOpen = (d: Steps) => partSteps(d, "core").some(isOpen);

/**
 * forPerson tells if the step waits for the person. In the optional parts, that is also
 * a command, and in the part of the Mac a check that failed ("Try again").
 */
export const forPerson = (st: Step) =>
  st.who === "person" ||
  (st.who === "terminal" ? st.part !== "core" && st.state === "todo" : st.part === "macos" && st.state === "failed");
/** isTurn tells if the first open step of a part waits for the person. */
export const isTurn = (st: Step | undefined): st is Step => !!st && forPerson(st) && st.state !== "running";
export const personTurn = (d: Steps) => partIDs(d).some((part) => isTurn(partSteps(d, part).find(isOpen)));
export const personSteps = (d: Steps) => d.steps.filter((st) => forPerson(st) && isOpen(st)).length;

/** isCheck: Groundcrew checks a core step. The first run is not a check. */
export const isCheck = (st: Step) => st.state === "running" && st.id !== "first_run";

const keepTime = 120000;
let keptSince = 0; // when keepCore began to show the core part from before (0: it does not)
/**
 * keepCore gives the new steps d. After a start of the broker, Groundcrew checks some
 * core steps again, and the broker gives no questions in that time. If the core part was
 * complete on this page, the page keeps those steps and the questions as they were, for
 * 2 minutes at most. A bad result, or an action of the person, shows at once.
 */
export function keepCore<T extends Onboarding>(old: T | undefined, d: T): T & { checks?: boolean } {
  const open = d.steps.filter((st) => st.part === "core" && isOpen(st));
  if (!old || coreOpen(old) || isBusy() || !open.length || !open.every(isCheck)) {
    keptSince = 0;
    return d;
  }
  keptSince = keptSince || Date.now();
  if (Date.now() - keptSince > keepTime) return d;
  const asks = old.steps.filter((st) => st.state === "ask" && !d.steps.some((x) => x.id === st.id));
  return {
    ...d,
    checks: true,
    steps: [...d.steps.map((st) => (open.includes(st) && stepOf(old, st.id)) || st), ...asks],
  };
}
