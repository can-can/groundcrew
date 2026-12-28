import type { Machine, Platform } from "../../api/types.ts";
import { chosenAgents, type NumberField, numbersOf } from "./machines.ts";

// The form for a new machine, or for the agents and the limits of a machine.

export interface MachineForm {
  /** null: no form. "": a new machine. If not, the name of the machine. */
  open: string | null;
  /** The system of the new computer. */
  os: string;
  /** The selected agents. null: those of the machine. */
  agents: string[] | null;
  /** The typed texts, by the ID of the field. */
  values: Record<string, string>;
  /** The ID of the field of the last error. */
  bad: string;
  /** A new machine for which the broker gave no answer. */
  unsure: string;
}
export const noForm: MachineForm = { open: null, os: "", agents: null, values: {}, bad: "", unsure: "" };
export const agentsNow = (f: MachineForm, m: Machine | null, platforms: Platform[] | undefined) =>
  chosenAgents(platforms, f.agents || m?.agents || []);

/** BadField is the error of one field. */
export class BadField extends Error {
  field: string;
  constructor(field: string, text: string) {
    super(text);
    this.field = field;
  }
}
/**
 * readForm gives the body of the request for the values in the form. The broker replaces
 * all values, so a form with no limits (needed) sends the saved ones. agents: the selected
 * ones. address: the address that the form proposes.
 */
export function readForm(
  f: MachineForm,
  m: Machine | null,
  needed: boolean,
  agents: string[],
  address: string,
): Record<string, unknown> & { name?: string } {
  const text = (id: string, first = "") => (f.values[id] ?? first).trim();
  const body: Record<string, unknown> & { name?: string } = m || !f.os ? {} : { os: f.os };
  if (!m) {
    body.name = text("mac-name");
    if (!/^[a-z0-9][a-z0-9-]{0,30}$/.test(body.name))
      throw new BadField("mac-name", "Give a name with small letters, digits and hyphens, for example mini-1.");
  }
  if (!agents.length && !m?.env) throw new BadField("mac-agents", "Select at least one agent.");
  body.agents = agents;
  if (!m) {
    body.address = text("mac-address", address);
    if (!/^[A-Za-z0-9]([A-Za-z0-9.-]{0,251}[A-Za-z0-9])?$/.test(String(body.address)))
      throw new BadField("mac-address", "Give a name or an IPv4 address, with no port.");
  }
  if (m && needed) Object.assign(body, m.limits);
  for (const x of m && !needed ? numbersOf(m) : []) {
    const typed = text(x.id, limitValue(m, x));
    if (!typed) continue;
    const n = Number(typed);
    if (!(n >= x.min && n <= x.max) || (!x.unit && !Number.isInteger(n)))
      throw new BadField(x.id, `Give a ${x.unit ? "" : "whole "}number from ${x.min} to ${x.max}, or no number.`);
    body[x.name] = x.unit ? Math.round(n * x.unit) : n;
  }
  return body;
}
/** limitValue is the text of the field for a limit of the machine. */
export const limitValue = (m: Machine | null, x: NumberField) => {
  const n = m?.limits?.[x.name];
  return n ? String(n / (x.unit || 1)) : "";
};
