import { useState } from "react";
import { useBroker, useMachines, useOnboarding, usePlatforms } from "../../api/queries.ts";
import { cardForms } from "../../cards/forms.ts";
import { actions, asking } from "../../lib/actions.ts";
import { coreOpen, isCheck, isOpen, partIDs, partSteps, stepOf } from "../../lib/steps.ts";
import { useStore } from "../../lib/store.ts";
import { Fault, Section } from "../../ui/basics.tsx";
import { machineForm } from "../machines/work.ts";
import { CoreRow, CoreRows, terminalStep } from "./core.tsx";
import { NowBar } from "./NowBar.tsx";
import { partView } from "./optional.tsx";
import { platformRows } from "./PlatformPart.tsx";
import { nowLine, type SetupData } from "./parts.ts";

/** useForms draws the page again when a form or a question opens: a part with an open form keeps its rows. */
function useForms() {
  useStore(cardForms);
  useStore(machineForm);
  useStore(actions);
  useStore(asking);
}

/** SetupPage has the steps from a new installation to the first run that passed (GET api/onboarding). */
export function SetupPage({ error }: { error: string }) {
  const s = useBroker();
  const { data: d } = useOnboarding();
  const platforms = usePlatforms();
  const machines = useMachines();
  const [rows, setRows] = useState(false);
  useForms();
  // The rows do not close under the person who sees the last step end. A check that
  // Groundcrew does again (a start of the broker) does not open them.
  const core = d ? partSteps(d, "core") : [];
  if (!rows && core.some((st) => isOpen(st) && !isCheck(st))) setRows(true);
  const bad = error && <Fault className="empty error">The broker cannot read the steps: {error}</Fault>;
  if (!d) return <Section title="Core">{bad}</Section>;
  if (platforms.first || machines.first) return null;

  const data: SetupData = { d, s, platforms: platforms.data, machines: machines.data };
  const done = ["sandbox_check", "sign_in", "github", "first_run"].filter((id) => stepOf(d, id)?.state === "done");
  const skipped = core.filter((st) => st.state === "skipped").length;
  const number = `${done.length + (terminalStep(d) ? 0 : 1)} of 5 steps are done${skipped ? `, ${skipped} skipped` : ""}`;

  const known = partIDs(d).filter((id) => id !== "core");
  const groups = known.map((id) => ({ id, rows: partView(id, data) }));
  // A platform that is not in the steps yet. It comes after the core part.
  if (!coreOpen(d))
    for (const p of platforms.data || [])
      if (!known.includes(p.name)) groups.push({ id: p.name, rows: platformRows(p) });
  const optional = groups.filter((g) => g.rows.length);
  return (
    <>
      <NowBar now={nowLine(data)} />
      {coreOpen(d) ? (
        <Section title="Core" sub={number} className="short setup">
          <div>
            {bad}
            <CoreRows d={d} />
          </div>
        </Section>
      ) : (
        <section className="short setup" aria-label="Core">
          {bad}
          <CoreRow d={d} number={skipped ? number : ""} rows={rows} onRows={() => setRows(!rows)} />
          {rows && <CoreRows d={d} />}
        </section>
      )}
      {optional.length > 0 && (
        <Section title="Optional parts" className="short setup">
          <div>
            {optional.map((g) => (
              <div className="group" data-part={g.id} key={g.id}>
                {g.rows}
              </div>
            ))}
          </div>
        </Section>
      )}
      <p className="sub">
        <a id="setup-onboarding" href="#onboarding">
          Show one step at a time
        </a>
      </p>
    </>
  );
}
