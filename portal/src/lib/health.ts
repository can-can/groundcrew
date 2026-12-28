import type { BrokerState } from "../api/types.ts";
import { count, noTime } from "./format.ts";

/** backupFault tells what is wrong with the backups ("": nothing). */
export function backupFault({ backup: b }: Pick<BrokerState, "backup">): string {
  if (!b?.on) return "";
  if (b.error) return `${b.error}.`;
  for (const [name, r] of [
    ["backup", b.backup],
    ["restore test", b.restore_test],
  ] as const) {
    if (!noTime(r.time) && !r.ok) return `The last ${name} failed: ${r.error}.`;
    if (r.stale) return `The last ${name} is late.`;
  }
  return "";
}
/** checkFault tells what the health check of the stack found ("": nothing). */
export function checkFault({ doctor: d }: Pick<BrokerState, "doctor">): string {
  if (!d?.on) return "";
  if (!noTime(d.time) && !d.ok) return `${count(d.problems.length, "problem", "problems")}: ${d.problems.join("; ")}.`;
  return d.stale ? "The last check is late." : "";
}
