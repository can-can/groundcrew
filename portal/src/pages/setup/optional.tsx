import type { ReactElement, ReactNode } from "react";
import { post } from "../../api/client.ts";
import { AddBody, AddButton, adapterLook, addID, canAdd, Working } from "../../cards/Adapter.tsx";
import { closePlatform } from "../../cards/forms.ts";
import { clearError } from "../../lib/actions.ts";
import { choiceID, stepDo } from "../../lib/step-action.ts";
import { isOpen, partSteps, stepOf } from "../../lib/steps.ts";
import { ActButton, ErrorLine } from "../../ui/actions.tsx";
import { StepRow, stepLook } from "../../ui/StepRow.tsx";
import { closeMachineForm } from "../machines/work.ts";
import { macFilm, macRows, macSubs } from "./MacPart.tsx";
import { openRows, platformHeld, platformSubs } from "./PlatformPart.tsx";
import { type Part, partOf, type SetupData, setupMac } from "./parts.ts";

/** Choice is the answer of the person to the question about a part. */
function Choice({ part, yes, main, children }: { part: Part; yes?: boolean; main?: boolean; children: ReactNode }) {
  const choice = yes ? "yes" : "no";
  const id = choiceID(choice, part.id);
  const send = async () => {
    await post("api/onboarding/parts", { part: part.id, choice });
    // A good choice removes also the old error of the other button.
    clearError(choiceID("yes", part.id));
    clearError(choiceID("no", part.id));
    if (yes) return;
    if (part.kind === "mac") closeMachineForm();
    if (part.kind === "platform") closePlatform(part.platform);
  };
  return (
    <ActButton
      id={id}
      className={main ? "main" : ""}
      onClick={() => void stepDo(id, send, yes ? "" : "This part can wait. You can start it at any time.")}
    >
      {children}
    </ActButton>
  );
}

/** rowsOf gives the rows of the steps of a part. None: the part has nothing to do now. */
function rowsOf(part: Part, data: SetupData): ReactElement[] {
  if (part.kind === "platform") return openRows(part.platform, data);
  return part.kind === "mac" ? macRows(data) : [];
}

/** partView gives the rows of one optional part. None: the part has no step now. */
export function partView(id: string, data: SetupData): ReactElement[] {
  const { d } = data;
  const st = stepOf(d, id);
  const part = partOf(id, data);
  if (!st || !part) return [];
  if (st.state === "failed") return rowsOf(part, data);
  // The setup helper removes the adapter now.
  if (st.state === "running")
    return [
      <StepRow key="part" id={id} name={part.name} look={{ ...stepLook("running"), word: "Removing" }}>
        <Working step={st} />
      </StepRow>,
    ];
  const errors = [choiceID("yes", id), choiceID("no", id), addID(id)];
  const notNow = <Choice part={part}>Not now</Choice>;
  const row = { id, name: part.name, errors };
  const click = part.kind === "add" && canAdd(st);
  if (st.state === "skipped")
    return [
      <StepRow
        key="part"
        {...row}
        look={stepLook("skipped")}
        subs={["Skipped. You said not now."]}
        end={
          click ? (
            <AddButton name={id} look="" />
          ) : (
            <Choice part={part} yes>
              {part.kind === "add" ? part.yes : "Start this part"}
            </Choice>
          )
        }
      />,
    ];
  if (st.state === "done" && part.kind === "add" && part.step) {
    const { step } = part;
    const file = st.source === "file";
    return [
      <StepRow
        key="part"
        {...row}
        look={adapterLook(step)}
        now={step.state !== "running"}
        subs={[!file && step.state !== "running" && part.text]}
      >
        <AddBody name={id} step={step} more={!file && notNow} />
      </StepRow>,
    ];
  }
  if (st.state === "done") {
    const rows = rowsOf(part, data);
    const others = partSteps(d, id).filter((x) => x !== st);
    const open = others.find(isOpen);
    const file = st.source === "file";
    const subs =
      part.kind === "platform"
        ? platformSubs(part.platform, st, others)
        : part.kind === "mac"
          ? macSubs(data, st, others)
          : [];
    if (!open && (file || others.length))
      return [
        <StepRow key="part" id={id} name={part.name} look={stepLook("done")} subs={subs}>
          {part.kind === "mac" && macFilm(setupMac(data))}
        </StepRow>,
        ...rows,
      ];
    // The broker accepts a no until the part is complete, but not when files set it up.
    const held = file || (part.kind === "mac" && !!d.mac) || (part.kind === "platform" && platformHeld(part.platform));
    if (open && (file || rows.length))
      return [<StepRow key="part" {...row} look={stepLook(open.state)} subs={subs} end={!held && notNow} />, ...rows];
  }
  // The question, or a part that the person started and that has no rows here.
  return [
    <div key="part" id={`step-${id}`} tabIndex={-1} className="block part">
      <h3>{part.name}</h3>
      <p className="sub">{part.text}</p>
      <div className="bar">
        {click ? (
          <AddButton name={id} />
        ) : st.state === "ask" ? (
          <Choice part={part} yes main>
            {part.yes}
          </Choice>
        ) : (
          <p>{part.doc}</p>
        )}
        {notNow}
      </div>
      {errors.map((e) => (
        <ErrorLine key={e} id={e} />
      ))}
    </div>,
  ];
}
