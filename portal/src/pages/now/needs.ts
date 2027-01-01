import type { BrokerState, CodeNeed, KeyRow, Onboarding } from "../../api/types.ts";
import { count, moment, programLabel, sentence } from "../../lib/format.ts";
import { backupFault, checkFault } from "../../lib/health.ts";
import { href } from "../../lib/route.ts";
import { personSteps, personTurn } from "../../lib/steps.ts";
import { askDone, askPath } from "../machines/machines.ts";

/** Need is one thing that only the person can do or know. */
export interface Need {
  id: string;
  kind: "bad" | "wait";
  title: string;
  text: string;
  /** The page that repairs it, and the text of its button. */
  to?: [href: string, button: string];
  /** The address that hides it: a fault of a run, or a push that no account can do. */
  hide?: string;
  /** Command shown when expanding the "Move the key off the disk" need. */
  moveKeyCommand?: string;
  /** The request that does it, its button, and the text after it. */
  post?: [path: string, button: string, done: string];
  /** A passphrase is a different way to do it. */
  choosePassphrase?: boolean;
}

type State = Pick<
  BrokerState,
  "now" | "version" | "faults" | "code_needs" | "macs" | "queue" | "upgrades" | "update" | "backup" | "doctor" | "lock"
>;

/** A key or a sign-in that ends. The broker gives the sentences: the first one is the title. */
function keyNeed(k: KeyRow): Need {
  const [title, ...text] = (k.warn || "").split(/(?<=\.) /);
  const button = k.page === "access" ? "Sign in again" : k.page.startsWith("access/") ? "Open" : "Give a new key";
  return {
    id: `key:${k.id}`,
    kind: k.state === "ending" ? "wait" : "bad",
    title: title.replace(/\.$/, ""),
    text: text.join(" "),
    to: [href(...k.page.split("/")), button],
  };
}

/** A push that no account can do. The task cannot end without the person. */
function codeNeed(n: CodeNeed): Need {
  const who = n.agent || "An agent";
  return {
    id: `code:${n.id}`,
    kind: "bad",
    title: n.account ? `${who} cannot use the account for ${n.repo}` : `No account can push to ${n.repo}`,
    text: n.account
      ? `${who} tried to push. The account can push there, but this agent cannot use it.`
      : `${who} tried to push. Connect an account that can push there, and select who can use it. The next push uses it.`,
    to: n.account
      ? [href("access", n.account), "Select the agents"]
      : [href("access", "connect", n.owner), `Connect ${n.owner}`],
    hide: `api/code-accounts/needs/${encodeURIComponent(n.id)}/hide`,
  };
}

/** A machine that started again with no token. Its jobs wait until the person permits it. */
const askNeeds = (s: State): Need[] =>
  s.macs
    .filter((m) => m.asks?.length)
    .map((m) => ({
      id: `ask:${m.name}`,
      kind: "wait",
      title: `${m.name} waits for your permission`,
      text: "It started again, and its token was only in its memory.",
      // Two that ask is not normal: the page Machines explains it.
      ...(m.asks?.length === 1
        ? { post: [askPath(m.name, m.asks[0]), "Allow", askDone] as [string, string, string] }
        : { to: [href("machines"), "Open Machines"] as [string, string] }),
    }));

/** Jobs that wait for a computer that is not connected. A computer that is off, with no job, is no problem. */
function machineNeeds(s: State): Need[] {
  return ["", "linux"].flatMap((os) => {
    const waits = s.queue.filter((j) => (j.os || "") === os).length;
    const all = s.macs.filter((m) => (m.os || "") === os);
    if (!waits || all.some((m) => m.online || m.asks?.length)) return [];
    const kind = os ? "Linux machine" : "Mac";
    return [
      {
        id: `machine:${os || "macos"}`,
        kind: "bad" as const,
        title: `${count(waits, "job waits", "jobs wait")} for a ${kind}`,
        text: all.length
          ? `${all.map((m) => m.name).join(" and ")} ${all.length === 1 ? "is" : "are"} not connected. Is the computer on?`
          : `There is no ${kind}.`,
        to: [href("machines"), "Open Machines"] as [string, string],
      },
    ];
  });
}

/** needsOf gives all that needs the person, the problems first. */
export function needsOf(s: State, keys: KeyRow[], d: Onboarding | undefined): Need[] {
  const out: Need[] = [];
  const health = href("settings", "health");
  for (const [p, v] of Object.entries(s.upgrades?.offers ?? {})) {
    if (v.fixed)
      out.push({
        id: `security:${p}`,
        kind: "wait",
        title: `Security update for ${p === "groundcrew" ? "Groundcrew" : programLabel(p)}`,
        text: v.note || `Version ${v.version}`,
        to: [health, "View update"],
      });
  }
  for (const [p, v] of Object.entries(s.upgrades?.programs ?? {})) {
    if (v.returned)
      out.push({
        id: `returned:${p}`,
        kind: "bad",
        title: `${programLabel(p)} returned to ${v.version}`,
        text: "The new program failed on a task. Run the task again.",
        to: [health, "See why"],
      });
  }
  if (s.upgrades?.gc_refused)
    out.push({
      id: "gc-refused",
      kind: "bad",
      title: "Groundcrew refused an update",
      text: `Version ${s.upgrades.gc_refused} has no valid signature.`,
      to: [health, "See why"],
    });
  if (s.upgrades?.gc_needs_decision && s.upgrades.offers?.groundcrew)
    out.push({
      id: "gc-decide",
      kind: "wait",
      title: `Groundcrew ${s.upgrades.offers.groundcrew.version} needs your decision`,
      text: "It does not install by itself.",
      to: [health, "View update"],
    });
  if (s.update?.result === "returned" || s.upgrades?.gc_returned)
    out.push({
      id: "update",
      kind: "bad",
      title: "The update did not succeed",
      text: s.version ? `Version ${s.version} runs again.` : "The old version runs again.",
      to: [health, "See why"],
    });
  for (const f of s.faults)
    out.push({
      id: `fault:${f.id}`,
      kind: "bad",
      title: `${f.label.issue || (f.label.task ? `Task ${f.label.task}` : "A run")}: ${f.label.agent || "the agent"} did not start`,
      text: `${moment(f.at, s.now)}. ${sentence(f.text)} Start the run again.`,
      hide: `api/faults/${encodeURIComponent(f.id)}/hide`,
    });
  out.push(...(s.code_needs || []).map(codeNeed));
  out.push(...keys.filter((k) => k.warn).map(keyNeed), ...machineNeeds(s), ...askNeeds(s));
  const backup = backupFault(s);
  if (backup)
    out.push({
      id: "backup",
      kind: "bad",
      title: "The backup has a problem",
      text: backup,
      to: [health, "Open Health"],
    });
  const check = checkFault(s);
  if (check)
    out.push({
      id: "check",
      kind: "bad",
      title: "The health check found something",
      text: check,
      to: [health, "Open Health"],
    });
  const lock = s.lock;
  const setup = lock?.setup_command || "groundcrew unlock --setup";
  if (lock?.mode === "ephemeral")
    out.push({
      id: "save-key",
      kind: "wait",
      title: "Save the key of the secret store",
      text: "It is only in memory. After a restart of the computer, you must sign in to everything again.",
      moveKeyCommand: setup,
      choosePassphrase: true,
    });
  else if (lock?.on_disk && lock.mode !== "disk")
    out.push({
      id: "old-keys",
      kind: "wait",
      title: "Delete the old key files",
      text: "The new key is safe. One command changes the key of the tools and deletes the old files.",
      moveKeyCommand: setup,
    });
  else if (lock?.on_disk)
    out.push({
      id: "move-key",
      kind: "wait",
      title: "Move the key off the disk",
      text: "One command on this computer. Until then, the key stays in a file on the disk.",
      moveKeyCommand: setup,
      choosePassphrase: true,
    });
  if (d && personTurn(d)) {
    const n = personSteps(d);
    out.push({
      id: "setup",
      kind: "wait",
      title: `Setup: ${n === 1 ? "1 step waits" : `${n} steps wait`} for you`,
      text: "",
      to: [href("settings", "setup"), "Open Setup"],
    });
  }
  return out.sort((a, b) => Number(b.kind === "bad") - Number(a.kind === "bad"));
}
