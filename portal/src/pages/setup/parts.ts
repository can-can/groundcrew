import type { OnboardingData } from "../../api/queries.ts";
import type { BrokerState, Machine, Machines, Platform, Step } from "../../api/types.ts";
import { cardsOf } from "../../cards/forms.ts";
import { isOpen, isTurn, optionalPartIDs, partIDs, partSteps, stepOf } from "../../lib/steps.ts";
import { machineNamed, macText } from "../machines/machines.ts";

/** The data that the page Setup shows. */
export interface SetupData {
  d: OnboardingData;
  s: BrokerState;
  platforms: Platform[] | undefined;
  machines: Machines | false | undefined;
}

/** Now is the content of the top line. ready: it has the button to the page Start. */
export interface Now {
  kind: "run" | "wait" | "bad" | "idle";
  word: string;
  text: string;
  sub?: string;
  ready?: boolean;
}

/**
 * Part is an optional part of the page. A platform comes from api/platforms, and "add" is a
 * platform whose adapter is not there yet: its one step adds it. Only the Mac is built in.
 */
export type Part = {
  id: string;
  name: string;
  /** The button for "yes". */
  yes: string;
  text: string;
  /** What to do when the part has no steps on this page. */
  doc?: string;
  /** The text of the top line for a step of the person, and for a step that runs. */
  turns: Record<string, string>;
  works: Record<string, string>;
} & ({ kind: "platform"; platform: Platform } | { kind: "mac" } | { kind: "add"; title: string; step?: Step });

const mac: Part = {
  kind: "mac",
  id: "macos",
  name: "A Mac for iOS tests",
  yes: "Add a Mac",
  text: macText,
  doc: "Add a Mac: see docs/macos.md.",
  turns: { mac_added: "Add your Mac.", mac_agent: "Run one command on the Mac." },
  works: {
    mac_first_job: "The first job runs on the Mac.",
    mac_first_test: "The first test with a film runs on the Mac.",
  },
};
const platformText = (title: string) => `Connect ${title} so its tasks run in Groundcrew sandboxes.`;

const partName = (id: string, s: BrokerState) => s.platforms?.[id] || id;
/** partOf gives the part id, or null while the page has nothing to show for it. */
export function partOf(id: string, { d, s, platforms }: SetupData): Part | null {
  const p = platforms?.find((x) => x.name === id);
  const step = stepOf(d, `${id}_add`);
  if (step) return addPart(id, p?.title || partName(id, s), d, step);
  if (p && (!p.connected || cardsOf(p).length > 0))
    return {
      kind: "platform",
      platform: p,
      id,
      name: p.title,
      yes: `Connect ${p.title}`,
      text: platformText(p.title),
      doc: `Open Task platforms to connect ${p.title}.`,
      turns: {},
      works: {},
    };
  if (id === "macos") return mac;
  if (!platforms || p) return null;
  return addPart(id, partName(id, s), d);
}

/** addPart is a platform whose adapter is not there yet. Its question has the text of the adapter. */
function addPart(id: string, title: string, d: OnboardingData, step?: Step): Part {
  const own = stepOf(d, id);
  return {
    kind: "add",
    id,
    title,
    step,
    name: `${title} adapter`,
    yes: "Add adapter",
    text: (own?.source !== "file" && own?.detail) || platformText(title),
    turns: { [`${id}_add`]: `${title}: Add the adapter.` },
    works: { [`${id}_add`]: `${title}: Groundcrew adds the adapter.` },
  };
}

/** setupMac is the Mac of the procedure on the page Setup. */
export function setupMac({ d, machines }: Pick<SetupData, "d" | "machines">): Machine | null {
  return d.mac && (machineNamed(machines, d.mac.name) || { name: d.mac.name });
}

/** cardOf gives the card of the step st of a platform. */
const cardOf = (p: Platform, st: Step) =>
  cardsOf(p).find((c) => st.id.startsWith(`${p.name}_`) && c.id === st.id.slice(p.name.length + 1));

// ---- The top line ----

const turns: Record<string, string> = {
  sign_in: "Connect Claude or Codex.",
  github: "Give a GitHub token, or skip this step.",
  first_run: "Start the first run.",
};
const works: Record<string, string> = {
  sandbox_check: "Groundcrew checks the sandbox. There is no step for you.",
  github: "Groundcrew checks the GitHub token.",
  first_run: "The first run works in a sandbox. There is no step for you.",
};
const noStep = "There is no step for you.";

/**
 * isWhole: the person said no to the part id, or its steps tell that it is complete. A part
 * that the person started and that has no steps does not tell it.
 */
function isWhole(d: OnboardingData, id: string) {
  const st = stepOf(d, id);
  return !!st && (st.state === "skipped" || st.source === "file" || partSteps(d, id).length > 1);
}

/** nowLine gives the top line. An open step comes before a question. */
export function nowLine(data: SetupData): Now {
  const { d } = data;
  const st = d.steps.find(isOpen);
  const asks = d.steps.filter((x) => x.state === "ask").length;
  if (!st && asks) {
    const n = asks === 1 ? "One question" : asks === 2 ? "Two questions" : `${asks} questions`;
    return {
      kind: "wait",
      word: "Your step",
      text: `${n} about the optional parts.`,
      sub: `You can use Groundcrew now. ${asks === 1 ? "This part" : "These parts"} can wait.`,
    };
  }
  if (!st)
    return optionalPartIDs(d).every((id) => isWhole(d, id))
      ? {
          kind: "run",
          word: "Done",
          text: "Setup is complete.",
          sub: "After an update, this page shows what is old.",
          ready: true,
        }
      : { kind: "run", word: "Done", text: "The core part is complete." };
  if (st.part !== "core") return partLine(st, data);
  if (st.who === "terminal") return { kind: "wait", word: "Your step", text: "Run one command on the Docker host." };
  if (st.state === "running") return { kind: "run", word: "Runs", text: works[st.id] || `${st.detail} ${noStep}` };
  if (st.who === "groundcrew")
    return st.state === "failed"
      ? { kind: "bad", word: "Failed", text: "The sandbox check failed." }
      : { kind: "idle", word: "Waits", text: "The sandbox check is off. Look at the step Sandbox check." };
  return {
    kind: "wait",
    word: "Your step",
    text: st.id === "github" && st.state === "failed" ? "Look at the step GitHub token." : turns[st.id],
  };
}

/**
 * partLine is the top line for the open step st of an optional part. When there is no step
 * for the person in this part now, the line below tells the first step of the person in a
 * later part.
 */
function partLine(st: Step, data: SetupData): Now {
  const { d, s } = data;
  const part = partOf(st.part, data);
  const look = `Look at the part ${part?.name || partName(st.part, s)}.`;
  const other = partIDs(d)
    .filter((id) => id !== "core" && id !== st.part)
    .map((id) => partSteps(d, id).find(isOpen))
    .find(isTurn);
  let also = "";
  if (other) {
    const its = partOf(other.part, data);
    const card = its?.kind === "platform" ? cardOf(its.platform, other)?.title : "";
    const step = its?.turns[other.id] || card || "look at it below.";
    also = `Your step in the part ${its?.name || partName(other.part, s)}: ${step}`;
  }
  const own =
    part?.kind === "mac"
      ? macLine(st, also, data)
      : part?.kind === "platform"
        ? platformLine(part.platform, st, also)
        : null;
  if (own) return own;
  const text = part?.works[st.id];
  if (st.state === "running") return { kind: "run", word: "Runs", text: text || look, sub: also || (text && noStep) };
  if (st.state === "failed") return { kind: "bad", word: "Failed", text: look, sub: also };
  if (st.who === "groundcrew") return { kind: "idle", word: "Waits", text: look, sub: also };
  return { kind: "wait", word: "Your step", text: part?.turns[st.id] || look };
}

/** macLine is the top line for the steps of the Mac that need their own text (null: the usual one). */
function macLine(st: Step, also: string, { d }: SetupData): Now | null {
  const name = d.mac?.name;
  const runs = (text: string, sub: string): Now => ({
    kind: "run",
    word: "Runs",
    text,
    sub: [sub, also].filter(Boolean).join(" "),
  });
  const continues = "The page continues when the Mac connects.";
  if (st.id === "mac_added" && name)
    return { kind: "wait", word: "Your step", text: `Select the agents that can use the Mac ${name}.` };
  if (st.id === "mac_agent" && st.state === "todo")
    return { kind: "wait", word: "Your step", text: "Run one command on the Mac.", sub: continues };
  if (st.state !== "running") return null;
  if (st.id === "mac_agent") return runs("Groundcrew waits for the host agent of the Mac.", continues);
  if (st.id === "mac_online")
    return runs(
      `Groundcrew waits for the Mac${name ? ` ${name}` : ""}.`,
      "Make sure that the Mac is on and that it does not sleep.",
    );
  if (st.id === "mac_image")
    return also
      ? runs("The VM image builds.", "")
      : runs(`The VM image builds. ${noStep}`, "You can close this page. The build continues on the Mac.");
  return null;
}

/**
 * platformLine is the top line for the next open card. The text say of a card is for an
 * agent that tells the person where to look, not for this page.
 */
function platformLine(p: Platform, st: Step, also: string): Now | null {
  if (!p.connected) return { kind: "bad", word: "Failed", text: `Look at the part ${p.title}.`, sub: also };
  const card = cardOf(p, st);
  if (!card) return null;
  const text = `${p.title}: ${card.title}`;
  if (card.state === "running") return { kind: "run", word: "Runs", text, sub: also || noStep };
  if (card.state === "failed") return { kind: "bad", word: "Failed", text, sub: also };
  if (card.who === "groundcrew") return { kind: "idle", word: "Waits", text, sub: also };
  return { kind: "wait", word: "Your step", text, sub: also };
}
