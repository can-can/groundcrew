import type { BrokerState, ConnectorDetail, Login, Onboarding, Step } from "../api/types.ts";
import { connected, firstPrograms } from "../lib/programs.ts";
import { href } from "../lib/route.ts";
import { isClosed, stepOf } from "../lib/steps.ts";

// The order of the onboarding. One screen has one step, and each screen has an address:
// #onboarding/signin/claude. The state of a step comes from the broker, so the screens
// here hold nothing: a reload, a second window and the Back button find the right one.

/** The screens, in their order. A change to a place before the old one moves back. */
export const places = [
  "welcome",
  "program",
  "signin",
  "github",
  "task",
  "run",
  "done",
  "more",
  "tools",
  "tool",
  "part",
  "mac",
] as const;
export type Place = (typeof places)[number];

export interface Stop {
  place: Place;
  /** The program, the service or the part of the screen. */
  id: string;
  /** "try": the last screen of a service. */
  more: string;
}
export const stop = (place: Place, id = "", more = ""): Stop => ({ place, id, more });
/** A service has its address below the list: #onboarding/tools/linear. */
export const addressOf = ({ place, id, more }: Stop) =>
  href(...["onboarding", place === "tool" ? "tools" : place, id, more].filter(Boolean));

type Steps = Pick<Onboarding, "steps" | "flow">;
type Logins = Pick<BrokerState, "logins">;
const closed = (d: Steps, id: string) => {
  const st = stepOf(d, id);
  return !!st && isClosed(st);
};
/**
 * coreReady: the first task passed, so the person can connect more things. The steps before
 * it do not count here: after a start, the broker checks the token of GitHub again.
 */
export const coreReady = (d: Steps) => closed(d, "first_run");

/** nextStop is the first step of the person that is open. */
export function nextStop(d: Steps, s: Logins): Stop {
  if (!closed(d, "sign_in")) {
    const open = firstPrograms.find((p) => s.logins.some((l) => l.program === p && l.signing_in));
    return open ? stop("signin", open) : stop("program");
  }
  if (!closed(d, "github")) return stop("github");
  const run = stepOf(d, "first_run")?.state;
  if (run === "done") return stop(d.flow ? "done" : "more");
  return stop(run === "running" || run === "failed" ? "run" : "task");
}

/**
 * stopOf gives the screen of an address (the parts after "onboarding"). An address whose
 * step cannot be there yet gives the first open step. A step that is done stays at its own
 * address: the person can come back to it.
 */
export function stopOf([name = "", id = "", more = ""]: string[], d: Steps, s: Logins): Stop {
  const next = nextStop(d, s);
  const run = stepOf(d, "first_run")?.state || "todo";
  const optional = (to: Stop) => (coreReady(d) ? to : next);
  switch (name) {
    case "welcome":
    case "program":
    case "github":
      return stop(name);
    case "signin":
      return firstPrograms.includes(id) ? stop("signin", id) : stop("program");
    case "task":
      return closed(d, "sign_in") ? stop(run === "running" ? "run" : "task") : next;
    case "run":
      return run === "todo" ? next : stop("run");
    case "done":
      return run === "done" ? stop("done") : next;
    case "more":
    case "mac":
      return optional(stop(name));
    case "tools":
      return optional(id ? stop("tool", id, more === "try" ? more : "") : stop("tools"));
    case "part":
      return optional(id ? stop("part", id) : stop("more"));
  }
  return next.place === "program" ? stop("welcome") : next;
}

/** backFrom is the screen of the button Back. null: the screen has no such button. */
export function backFrom({ place, more, id }: Stop, d: Steps): Stop | null {
  if (place === "tool" && more) return stop("tool", id);
  if (place === "run" && stepOf(d, "first_run")?.state === "failed") return stop("task");
  const to: Partial<Record<Place, Place>> = {
    program: "welcome",
    signin: "program",
    github: "program",
    task: "github",
    tools: "more",
    tool: "tools",
    part: "more",
    mac: "more",
  };
  const back = to[place];
  return back ? stop(back) : null;
}

export type Mark = "ok" | "now" | "";
/** legsOf gives the marks of the three parts of the way. null: this screen is not on the way. */
export function legsOf({ place }: Stop, d: Steps): Mark[] | null {
  const here: Partial<Record<Place, number>> = { program: 0, signin: 0, github: 1, task: 2, run: 2 };
  const now = here[place];
  if (now === undefined) return null;
  return ["sign_in", "github", "first_run"].map((id, i) => (closed(d, id) ? "ok" : i === now ? "now" : ""));
}

// ---- The checks of this computer ----

const checks = ["engine", "settings", "images", "services", "sandbox_check"];
export const checkNames = ["Docker", "Settings", "Images", "Services", "Sandbox"];
/** lampsOf gives one lamp for each check. An old image works, so its lamp is on. */
export const lampsOf = (d: Steps) => checks.map((id) => ["done", "old"].includes(stepOf(d, id)?.state || ""));
export const badLamp = (d: Steps) => checks.findIndex((id) => stepOf(d, id)?.state === "failed");
/**
 * faultOf is the check that stops the person at a screen, or none. The token of GitHub
 * needs no sandbox. A sign-in that runs already shows its own result.
 */
export function faultOf({ place, id }: Stop, d: Steps, s: Logins): Step | undefined {
  const login = s.logins.find((l) => l.program === id);
  const stops =
    ["welcome", "program", "task"].includes(place) || (place === "signin" && !login?.signing_in && !isGood(login));
  return stops ? stepOf(d, checks[badLamp(d)] || "") : undefined;
}

// ---- The phases in one screen ----

export const isGood = (l: Login | undefined) => l?.state === "ok" || l?.state === "ending";

export type SignInPhase = "done" | "kept" | "wait" | "open" | "code" | "device" | "check" | "fault" | "start";
/**
 * signInPhase gives what the person sees of a sign-in. starts: the request to start it has
 * no answer yet. notStarted: the broker refused it. opened: the person opened the page of
 * the service. sent: the code is at the broker. kept: a new sign-in did not work, and the
 * one from before is good.
 */
export function signInPhase(
  l: Login,
  now: { starts: boolean; notStarted?: boolean; opened: boolean; sent: boolean },
): SignInPhase {
  if (l.signing_in) {
    if (!l.sign_in_link) return "wait";
    if (!l.sign_in_paste) return "device";
    return now.sent ? "check" : now.opened ? "code" : "open";
  }
  if (now.starts) return "wait";
  const error = l.sign_in_error || now.notStarted;
  if (isGood(l)) return error ? "kept" : "done";
  return error ? "fault" : "start";
}

/** runPhase counts the marks of the first task that are complete, from 0 to 3. */
export function runPhase(d: Pick<Onboarding, "first_run">, s: Pick<BrokerState, "sandboxes">): number {
  const run = d.first_run;
  if (!run) return 0;
  if (run.state !== "running") return 3;
  const runs = s.sandboxes.filter((x) => x.label.task === run.task).flatMap((x) => x.runs);
  return run.output?.length || runs.some((r) => r.state !== "starting") ? 1 : 0;
}

/** firstProgram is the program for the first task: the one of the last run, or the first with a sign-in. */
export function firstProgram(d: Pick<Onboarding, "first_run">, s: Logins): string {
  const ready = connected(s);
  const last = d.first_run?.program || "";
  return ready.includes(last) ? last : ready[0] || last;
}

/** actionCounts gives how many actions each level adds: read, write, delete. */
export function actionCounts(d: Pick<ConnectorDetail, "action_list">): [number, number, number] {
  const of = (type: string) => (d.action_list || []).filter((a) => a.operationType === type).length;
  return [of("read"), of("write"), of("destructive")];
}
