import type { BrokerState, Machines } from "../../api/types.ts";
import { machineNamed, stepState } from "./machines.ts";

/**
 * A join command, by the name of the machine. The broker gives a command one time, and the
 * code in it is a secret, so it is only in this variable and in the command box.
 */
export interface JoinCode {
  /** Empty when the code ended. */
  command: string;
  until: string;
  /** When the broker started that has this code. */
  started: string;
  /** The list of the machines had this code. */
  seen: boolean;
}
/**
 * checkCodes runs at each new state and at each new list. A code ends at its time and when
 * the broker starts again: then the page forgets the command. When the list has no such
 * code before that time, nothing stays: the machine used it, a new code replaced it, or
 * the values of the page are removed.
 */
export function checkCodes(
  all: Record<string, JoinCode>,
  s: Pick<BrokerState, "started" | "now">,
  list: Machines | false | undefined,
): Record<string, JoinCode> {
  const out: Record<string, JoinCode> = {};
  for (const [name, old] of Object.entries(all)) {
    const m = machineNamed(list, name);
    const open = !!m && m.code_until === old.until;
    const c = { ...old, started: old.started || s.started, seen: old.seen || open };
    const ended = c.started !== s.started || +new Date(s.now) >= +new Date(c.until);
    if (c.seen && (!m || (!open && !ended))) continue;
    if (ended && m && stepState(m, "mac_agent") === "done") continue;
    out[name] = ended ? { ...c, command: "" } : c;
  }
  return out;
}
