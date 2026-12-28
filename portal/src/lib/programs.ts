import type { BrokerState } from "../api/types.ts";

/** The programs that can do a task of the portal. */
export const firstPrograms = ["claude", "codex"];
/** connected gives the programs with a good sign-in. */
export const connected = (s: Pick<BrokerState, "logins">) =>
  firstPrograms.filter((p) => s.logins.some((l) => l.program === p && (l.state === "ok" || l.state === "ending")));
