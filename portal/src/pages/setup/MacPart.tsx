import type { ReactElement, ReactNode } from "react";
import { textOf } from "../../api/client.ts";
import { useMachines } from "../../api/queries.ts";
import type { Machine, Step } from "../../api/types.ts";
import { isOpen, isTurn, partSteps } from "../../lib/steps.ts";
import { Fault } from "../../ui/basics.tsx";
import { StepRow, stepLook } from "../../ui/StepRow.tsx";
import { JoinBox } from "../machines/JoinBox.tsx";
import { FailedCheck, MachineFilm } from "../machines/MachineCheck.tsx";
import { MachineForm } from "../machines/MachineForm.tsx";
import { machineAgents, stepNames } from "../machines/machines.ts";
import { machineForm } from "../machines/work.ts";
import { PlainRow } from "./PlainRow.tsx";
import { type SetupData, setupMac } from "./parts.ts";

// The rows of the first Mac on the page Setup.

const doers = { person: "You", terminal: "Terminal", groundcrew: "Groundcrew" };
const before = ["mac_added", "mac_agent", "mac_online"];

/** ReadError is there while the page cannot read the settings of the Macs. */
function ReadError() {
  const { error } = useMachines();
  return error && <Fault>The broker cannot read the settings of the Macs: {textOf(error)}</Fault>;
}

/** macRows gives the rows of the steps. A complete part has only its own row. */
export function macRows(data: SetupData): ReactElement[] {
  const { d, machines, platforms } = data;
  const form = machineForm.get();
  const steps = partSteps(d, "macos").filter((st) => st.id !== "macos");
  const first = steps.find(isOpen);
  const m = setupMac(data);
  if (!steps.length || (!first && form.open === null)) return [];
  const next = form.open === null; // an open form has its own main button
  const body = (st: Step): ReactNode => {
    if (st.id === "mac_added") {
      // The Mac of a different window does not close the form.
      if (m && form.open === "")
        return (
          <>
            <p>The Mac {m.name} was added in a different window. This form adds one more Mac.</p>
            <MachineForm machine={null} />
          </>
        );
      return (
        isOpen(st) && (
          <>
            <ReadError />
            {!m ? <MachineForm machine={null} needed /> : machines && <MachineForm machine={m} needed />}
          </>
        )
      );
    }
    if (st !== first || !m || (st.id !== "mac_agent" && st.state !== "failed")) return null;
    return (
      <>
        <ReadError />
        {machines && st.id === "mac_agent" && <JoinBox machine={m} main={next} />}
        {machines && st.id !== "mac_agent" && <FailedCheck machine={m} step={st} main={next} />}
      </>
    );
  };
  const row = (st: Step) =>
    stepNames[st.id] ? (
      <StepRow
        key={st.id}
        id={st.id}
        name={stepNames[st.id]}
        doer={doers[st.who]}
        look={stepLook(st.state, st === first)}
        now={st === first && isTurn(st)}
        subs={[
          st.state === "failed" ? (
            <span key="error" className="error">
              {st.detail}
            </span>
          ) : (
            st.detail
          ),
          st.id === "mac_agent" &&
            st === first &&
            st.state === "todo" &&
            "On the Mac, as the user who will own the VMs.",
        ]}
      >
        {body(st)}
      </StepRow>
    ) : (
      <PlainRow key={st.id} step={st} />
    );
  // The steps before the check are one row when they are done.
  const start = steps.filter((st) => before.includes(st.id));
  if (!m || form.open === "" || start.length < 3 || start.some(isOpen)) return steps.map(row);
  const names = [m.name, ...machineAgents(platforms, m).flatMap(([, agents]) => agents.map((a) => a.name))].join(", ");
  return [
    <StepRow
      key="before"
      id="mac_before"
      name="3 steps"
      look={stepLook("done")}
      subs={[`Name and agents (${names}), join command, Mac online`]}
    />,
    ...steps.filter((st) => !before.includes(st.id)).map(row),
  ];
}

/** macSubs gives the lines below the name of the part. */
export function macSubs({ d }: SetupData, st: Step, others: Step[]) {
  const done = others.filter((x) => x.state === "done").length;
  const text = (id: string) => others.find((x) => x.id === id)?.detail;
  return [
    st.detail,
    done < others.length && `${done} of ${others.length} steps are done`,
    d.mac && done === others.length && [text("mac_online"), text("mac_first_test")].filter(Boolean).join(" "),
    d.mac && <a href="#machines">Change or add a Mac on the page Machines</a>,
  ];
}

/** macFilm is the film in the row of a complete part. */
export const macFilm = (m: Machine | null) => m?.film && <MachineFilm machine={m} />;
