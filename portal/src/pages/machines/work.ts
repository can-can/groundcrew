import { call, enc, statusOf } from "../../api/client.ts";
import { brokerTime, machinesNow, platformsNow } from "../../api/queries.ts";
import { client, load } from "../../api/query.ts";
import { session } from "../../api/session.ts";
import type { BrokerState, Machine } from "../../api/types.ts";
import { asking, clearError, errorOf } from "../../lib/actions.ts";
import { createStore } from "../../lib/store.ts";
import { agentsNow, BadField, type MachineForm, noForm, readForm } from "./form.ts";
import { checkCodes, type JoinCode } from "./join.ts";
import { machineNamed } from "./machines.ts";

export const machinePath = (name: string, end = "") => `api/macs/${enc(name)}${end && `/${end}`}`;

// ---- The join command ----

interface CodeAnswer {
  name: string;
  command: string;
  until: string;
}
export const codes = createStore<Record<string, JoinCode>>({});
export const saveCode = (r: CodeAnswer) =>
  codes.set((all) => ({ ...all, [r.name]: { command: r.command, until: r.until, started: "", seen: false } }));

client.getQueryCache().subscribe((ev) => {
  if (ev.type !== "updated" || ev.action.type !== "success") return;
  const [key] = ev.query.queryKey;
  if (key !== "state" && key !== "macs") return;
  const s = client.getQueryData<BrokerState>(["state"]);
  const list = machinesNow();
  // The list can come before the state that belongs to it. The end of a code needs the new state.
  const early = key === "macs" && client.isFetching({ queryKey: ["state"] }) > 0;
  if (s && list && !early && Object.keys(codes.get()).length) {
    const now = new Date(brokerTime()).toISOString();
    codes.set((all) => checkCodes(all, { started: s.started, now }, list));
  }
  if (key === "macs") foundMachine();
});
session.subscribe(() => {
  if (session.get().status === "out") codes.set({});
});

// ---- Changes ----

/** NoAnswer: the page cannot tell if the change is done. */
class NoAnswer extends Error {}

/**
 * machineWrite does a change of a machine. After an answer that tells of a change in a
 * different window, and after no answer, the page reads the list again. command: the
 * answer must have a join command; an answer that broke off has none.
 */
export async function machineWrite<T>(
  path: string,
  body?: unknown,
  method: "POST" | "DELETE" = "POST",
  command = false,
) {
  try {
    const r = await call<T & { command?: string }>(path, { body, method });
    if (command && !r?.command) throw new Error("no command");
    return r as T;
  } catch (e) {
    const status = statusOf(e);
    const lost = !status || status >= 502;
    if (lost || status === 404 || status === 409) await load();
    if (!lost) throw e;
    throw new NoAnswer(
      "The broker gave no answer, so the page cannot tell if the change is done. Look at the list before you try again.",
    );
  }
}
export const askCode = async (name: string, address = "") =>
  saveCode(await machineWrite<CodeAnswer>(machinePath(name, "code"), address ? { address } : {}, "POST", true));

// ---- The form: a new machine, or the agents and the limits of a machine ----

export const machineForm = createStore<MachineForm>(noForm);
export function closeMachineForm() {
  machineForm.set(noForm);
  clearError("mac-save");
}
window.addEventListener("hashchange", closeMachineForm);

export function openMachineForm(name: string, os = "", more: Partial<MachineForm> = {}) {
  closeMachineForm();
  asking.set(null);
  machineForm.set({ ...noForm, open: name, os, ...more });
}
/** changeForm keeps what the person did. The form is open then: a new read does not close it. */
export const changeForm = (m: Machine | null, change: (f: MachineForm) => Partial<MachineForm>) =>
  machineForm.set((f) => ({ ...f, open: m ? m.name : "", ...change(f) }));

/** foundMachine closes the form when the machine that got no answer is in the list. */
function foundMachine(): boolean {
  const { unsure } = machineForm.get();
  if (!unsure || !machineNamed(machinesNow(), unsure)) return false;
  closeMachineForm();
  return true;
}

let nextFocus = ""; // the ID of the element that gets the focus after a good save
export async function saveMachine(m: Machine | null, needed: boolean, address: string) {
  machineForm.set((f) => ({ ...f, bad: "" }));
  const f = machineForm.get();
  try {
    const body = readForm(f, m, needed, agentsNow(f, m, platformsNow()), address);
    if (m) {
      await machineWrite(machinePath(m.name), body);
      nextFocus = `mac-change-${m.name}`;
      return closeMachineForm();
    }
    const name = body.name || "";
    try {
      saveCode(await machineWrite<CodeAnswer>("api/macs", body, "POST", true));
    } catch (e) {
      if (e instanceof NoAnswer) machineForm.set((now) => ({ ...now, unsure: name }));
      // The broker did it, but its answer was lost.
      if (!foundMachine()) throw e;
      nextFocus = `mac-code-${name}`;
      return;
    }
    nextFocus = `mac-copy-${name}`;
    closeMachineForm();
  } catch (e) {
    if (e instanceof BadField) machineForm.set((now) => ({ ...now, bad: e.field }));
    throw e;
  }
}

/** machineFocus gives the place of the focus after the action of the button id, or null for the usual one. */
export function machineFocus(id: string): HTMLElement | null {
  const by = (x: string) => document.getElementById(x);
  if (id === "mac-save") {
    if (!errorOf(id)) return by(nextFocus);
    const { bad } = machineForm.get();
    if (bad === "mac-agents") return document.querySelector<HTMLElement>("#mac-agents input");
    return by(bad) || by(id) || by("mac-again");
  }
  if (errorOf(id) && by(id)) return by(id);
  const name = id.replace(/^mac-(?:code|try|job|remove)-/, "");
  if (id.startsWith("mac-code-")) return by(`mac-copy-${name}`);
  // Only the page Machines has these two.
  return by(`macbox-${name}`) || by("mac-add");
}
