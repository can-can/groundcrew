import type { UpdateNote } from "../api/types.ts";
import { cap, clock, count, day, noTime, span } from "../lib/format.ts";
import { Section, ShortRow, Tag } from "../ui/basics.tsx";
import { useNow } from "./labels.tsx";

/**
 * UpdateSection tells the result of the last update (scripts/onboard.sh update), and that
 * an adapter with tasks inside waits for a moment with no task. It is there for one day,
 * and longer while something is open. always: it stays.
 */
export function UpdateSection({ note: n, always }: { note: UpdateNote | undefined; always?: boolean }) {
  const now = useNow();
  if (!n) return null;
  const recent = (t: string | undefined) => !noTime(t) && +new Date(now) - +new Date(t) < 864e5;
  const at = (t = "") => (recent(t) ? clock(t) : `${day(t)} ${clock(t)}`);
  const back = n.result === "returned";
  const result = !!n.result && (always || back || recent(n.at));
  const adapter = n.agent === "waiting" || (n.agent === "done" && (always || recent(n.agent_at)));
  if (!result && !adapter) return null;
  return (
    <Section title="Update" className={back ? "problem short" : "short"}>
      <div>
        {result && back && (
          <ShortRow
            name="The update did not succeed. The old version runs again."
            sub={`${at(n.at)}. ${n.reason} ${n.runs ? `${cap(count(n.runs, "run", "runs"))} continued in the old version. ` : ""}On the Docker host, .groundcrew/update-failed.log has the log of the new version.`}
          >
            <Tag kind="bad">Went back</Tag>
          </ShortRow>
        )}
        {result && !back && (
          <ShortRow
            name="Update complete"
            sub={`${at(n.at)}. ${n.runs ? `${count(n.runs, "run", "runs")} continued.` : "No run was active."}${n.version ? ` Version ${n.version}.` : ""}`}
          >
            <Tag kind="run">Done</Tag>
          </ShortRow>
        )}
        {adapter && n.agent === "waiting" && (
          <ShortRow
            name="An adapter has a new version"
            sub={`It starts by itself when no task is active. The tasks continue. Waits for ${span(n.agent_at || now, now)}.`}
          >
            <Tag kind="wait">Waits</Tag>
          </ShortRow>
        )}
        {adapter && n.agent === "done" && (
          <ShortRow name="An adapter has its new version" sub={at(n.agent_at)}>
            <Tag kind="run">Done</Tag>
          </ShortRow>
        )}
      </div>
    </Section>
  );
}
