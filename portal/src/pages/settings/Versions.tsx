import { useRef } from "react";
import { post, textOf } from "../../api/client.ts";
import { useBroker, useSettings } from "../../api/queries.ts";
import type { Settings } from "../../api/types.ts";
import { act, useError } from "../../lib/actions.ts";
import { ago, cap, clock, day, noTime, programLabel } from "../../lib/format.ts";
import { ActButton, ErrorLine } from "../../ui/actions.tsx";
import { Empty, Fault, Section, ShortRow, Tag } from "../../ui/basics.tsx";
import { ReadAgain, readSettings } from "./read.tsx";
import { Updates } from "./Updates.tsx";

type Check = NonNullable<Settings["program_check"]>;
const parts: Record<string, string> = {
  broker: "Broker",
  opensandbox: "OpenSandbox",
  openconnector: "OpenConnector",
};

/** Versions has the versions of the services, and the daily check of the programs. */
export function Versions() {
  // The person started a daily check, and its result is not here yet. at is the time of the
  // check before: the first answers can be the old result. until ends the wait.
  const started = useRef<{ at: string; until: number }>(null);
  const checkRuns = (d: Settings | undefined) => {
    const c = d?.program_check;
    const begun = started.current;
    if (begun && (!c || c.at !== begun.at || Date.now() > begun.until)) started.current = null;
    return !!c && (c.running || !!started.current);
  };
  const { upgrades } = useBroker();
  const { data: d, error } = useSettings(checkRuns);
  const bad = error && <Fault className="empty error">The broker cannot read the settings: {textOf(error)}</Fault>;
  const startCheck = async (c: Check) => {
    await post("api/settings/check");
    started.current = { at: c.at, until: Date.now() + 20000 };
  };
  return (
    <>
      {upgrades && <Updates data={upgrades} check={d?.program_check} />}
      <Section
        title={upgrades ? "Services" : "Versions"}
        sub="The services of the foundation"
        className="short"
        end={(d || bad) && <ReadAgain>{d ? "Check" : "Try again"}</ReadAgain>}
      >
        {bad}
        {!d && !bad && <Empty>Reads the settings.</Empty>}
        {d?.versions.map((v) => (
          <ShortRow
            key={v.part}
            name={parts[v.part] || v.part}
            sub={v.version ? `Version ${v.version}` : v.error || "The service does not give its version"}
          >
            <Tag kind={v.ok ? "run" : "bad"}>{v.ok ? "Works" : "No answer"}</Tag>
          </ShortRow>
        ))}
      </Section>
      {!upgrades && d?.program_check && (
        <DailyCheck check={d.program_check} runs={checkRuns(d)} onStart={() => startCheck(d.program_check as Check)} />
      )}
      {upgrades && d?.program_check && (
        <div className="block">
          <ActButton
            id="do:check"
            disabled={checkRuns(d)}
            onClick={() => void act("do:check", () => startCheck(d.program_check as Check), { after: readSettings })}
          >
            Check now
          </ActButton>
          <ErrorLine id="do:check" />
        </div>
      )}
    </>
  );
}

/** DailyCheck: the broker starts each program in a sandbox and reads its version. */
function DailyCheck({ check: c, runs, onStart }: { check: Check; runs: boolean; onStart: () => Promise<void> }) {
  const { now } = useBroker();
  const id = "do:check";
  const failed = useError(id);
  const rows = c.programs || [];
  const when = runs
    ? "A check runs now"
    : noTime(c.at)
      ? "No check yet"
      : `Last check ${day(c.at)} at ${clock(c.at)}, ${ago(c.at, now)}`;
  return (
    <Section
      title="Daily check"
      sub={`Each program starts in a sandbox one time each day. ${when}`}
      className={`short${c.error || rows.some((p) => !p.ok) ? " problem" : ""}`}
      end={
        <ActButton id={id} disabled={runs} onClick={() => void act(id, onStart, { after: readSettings })}>
          {runs ? "Checks" : "Check now"}
        </ActButton>
      }
    >
      <div>
        {c.error && !runs && <Fault className="empty error">The last check did not run: {c.error}</Fault>}
        {failed && (
          <div className="block">
            <ErrorLine id={id} />
          </div>
        )}
        {rows.map((p) => (
          <ShortRow
            key={p.program}
            name={programLabel(p.program)}
            sub={
              p.ok
                ? p.version
                  ? `Version ${p.version}`
                  : "The program starts"
                : cap(p.error || "The program did not start")
            }
          >
            <Tag kind={p.ok ? "run" : "bad"}>{p.ok ? "Works" : "Failed"}</Tag>
          </ShortRow>
        ))}
        {c.missing?.map((p) => (
          <ShortRow key={p} name={programLabel(p)} sub="Not in the sandbox: the install could not get it">
            <Tag kind="idle">Missing</Tag>
          </ShortRow>
        ))}
        {!rows.length && !c.error && (
          <Empty>{runs ? "The check runs. This can take one minute." : "No result yet."}</Empty>
        )}
      </div>
    </Section>
  );
}
