import type { ReactNode } from "react";
import { useBroker, useMachines } from "../../api/queries.ts";
import type { BackupResult } from "../../api/types.ts";
import { ago, count, forOS, noTime, size } from "../../lib/format.ts";
import { Section, ShortRow, Tag, type TagKind } from "../../ui/basics.tsx";
import { awayText, machineNamed, machineWaits } from "../machines/machines.ts";

interface Line {
  name: string;
  sub: ReactNode;
  kind: TagKind;
  word: string;
}

/** backupLine: r is a result of the backup container. */
function backupLine(name: string, r: BackupResult, now: string, good: string, late: string): Line {
  if (noTime(r.time)) return { name, sub: "No result yet", kind: "wait", word: "None" };
  if (!r.ok) return { name, sub: `Failed ${ago(r.time, now)}: ${r.error}`, kind: "bad", word: "Failed" };
  const sub = `${ago(r.time, now)}${r.bytes ? `, ${size(r.bytes)}` : ""}${r.stale ? `. ${late}` : ""}`;
  return r.stale ? { name, sub, kind: "bad", word: "Late" } : { name, sub, kind: "run", word: good };
}

/** Health is one place for the machines, the backups and the health check of the stack (scripts/doctor.sh). */
export function Health() {
  const { macs, backup: b, doctor: d, now } = useBroker();
  const { data } = useMachines();
  const rows: Line[] = macs.map((m) => {
    const name = forOS(m.os, "Mac ") + m.name;
    if (m.online) return { name, sub: "Its host agent is connected", kind: "run", word: "Connected" };
    const waits = machineWaits(machineNamed(data, m.name));
    return {
      name,
      sub: awayText(m.os, waits),
      kind: waits ? "wait" : "bad",
      word: waits ? "Waits" : "Not connected",
    };
  });
  if (b?.on) {
    if (b.error)
      rows.push({
        name: "Backup",
        sub: `${b.error}. Is the backup container running?`,
        kind: "bad",
        word: "No status",
      });
    else
      rows.push(
        backupLine("Last backup", b.backup, now, "OK", "It must run each hour."),
        backupLine("Restore test", b.restore_test, now, "Passed", "It must run each night."),
      );
  }
  if (d?.on) {
    const late = d.stale ? ". This result is old: the check must run each hour (scripts/doctor-timer.sh)." : "";
    const name = "Health check";
    if (noTime(d.time))
      rows.push({
        name,
        sub: "No result yet. Run scripts/doctor.sh on this Mac.",
        kind: "wait",
        word: "No result",
      });
    else if (!d.ok)
      rows.push({
        name,
        sub: `${ago(d.time, now)}: ${d.problems.join("; ")}${late}`,
        kind: "bad",
        word: count(d.problems.length, "problem", "problems"),
      });
    else
      rows.push({
        name,
        sub: `Images, services, backups, daemon, setup files, execd source: no problem, ${ago(d.time, now)}${late}`,
        kind: d.stale ? "bad" : "run",
        word: d.stale ? "Late" : "OK",
      });
  }
  if (!rows.length) return null;
  // A backup or a check that did not run is late for the broker, also with no result.
  const bad =
    rows.some((r) => r.kind === "bad") ||
    !!(b?.on && !b.error && (b.backup.stale || b.restore_test.stale)) ||
    !!(d?.on && (d.stale || !d.ok));
  return (
    <Section
      title="Health"
      sub="Machines, backups and the health check of the stack"
      className={bad ? "problem short" : "short"}
    >
      <div>
        {rows.map((r) => (
          <ShortRow key={r.name} name={r.name} sub={r.sub}>
            <Tag kind={r.kind}>{r.word}</Tag>
          </ShortRow>
        ))}
      </div>
    </Section>
  );
}
