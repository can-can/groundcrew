import type { KeyRow } from "../api/types.ts";
import { date, day } from "./format.ts";

// When the keys end, for the page Sign-ins and keys.

const aDay = 864e5;
const daysTo = (t: string, now: string) => Math.ceil((+new Date(t) - +new Date(now)) / aDay);

/** endText tells when a key ends. A key of more than one year from now has the year. */
export function endText(k: Pick<KeyRow, "state" | "ends" | "ends_text">, now: string): string {
  if (k.state === "fault") return "Fault";
  if (!k.ends) return k.state === "ended" ? "Ended" : k.ends_text || "Not known";
  const days = daysTo(k.ends, now);
  if (k.state === "ended" || days <= 0) return "Ended";
  if (days === 1) return "Ends in 1 day";
  if (days <= 30) return `Ends in ${days} days`;
  return `Ends ${days < 330 ? day(k.ends) : date(k.ends)}`;
}

const order: Record<KeyRow["state"], number> = { fault: 0, ended: 0, ending: 1, ok: 2 };
/** byEnd puts the keys that need the person first, then those that end, the first end first. */
export const byEnd = (keys: KeyRow[]) =>
  keys.toSorted(
    (a, b) =>
      order[a.state] - order[b.state] ||
      (a.ends ? +new Date(a.ends) : Infinity) - (b.ends ? +new Date(b.ends) : Infinity) ||
      0,
  );

export interface EndMark {
  id: string;
  names: string[];
  soon: boolean;
  /** Its place on the line, from 0 to 100. */
  at: number;
  /** The text is above the line. */
  high: boolean;
  text: string;
}
/**
 * endMarks gives the marks of the line with the ends. room: the part of the line that the
 * text of a mark needs. A mark with no room for its text goes into the mark before it.
 */
export function endMarks(keys: KeyRow[], now: string, room: number): EndMark[] {
  const list = byEnd(keys).filter((k) => k.ends && daysTo(k.ends, now) > 0);
  if (list.length < 2) return [];
  const days = (k: KeyRow) => daysTo(k.ends || "", now);
  const all = Math.max(90, ...list.map(days)) * 1.06;
  const out: EndMark[] = [];
  const last = { high: -100, low: -100 };
  for (const k of list.toSorted((a, b) => days(a) - days(b))) {
    const at = (100 * days(k)) / all;
    const before = out.at(-1);
    // The sides change, so that the line is calm.
    const sides = before?.high ? (["low", "high"] as const) : (["high", "low"] as const);
    const side = sides.find((x) => at - last[x] >= room);
    if (!side) {
      if (!before) continue;
      before.names.push(k.title);
      before.soon ||= k.state === "ending";
      continue;
    }
    last[side] = at;
    const n = days(k);
    out.push({
      id: k.id,
      names: [k.title],
      soon: k.state === "ending",
      at,
      high: side === "high",
      text: n <= 30 ? (n === 1 ? "1 day" : `${n} days`) : day(k.ends || ""),
    });
  }
  return out;
}
