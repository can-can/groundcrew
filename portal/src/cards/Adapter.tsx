import type { ReactNode } from "react";
import { call, enc, post } from "../api/client.ts";
import type { Platform, Step } from "../api/types.ts";
import { asking } from "../lib/actions.ts";
import { stepDo } from "../lib/step-action.ts";
import { useStore } from "../lib/store.ts";
import { ActButton, AskBox, byID, ErrorLine } from "../ui/actions.tsx";
import { Fault } from "../ui/basics.tsx";
import { CommandBox, numbered, RunLog } from "../ui/output.tsx";
import { type Look, stepLook } from "../ui/StepRow.tsx";

// The adapter of a task platform: the setup helper adds it or removes it after one click.
// With no setup helper, the broker gives a command for a terminal.

/** canAdd: a click does the step. */
export const canAdd = (st: Step | undefined) => st?.act === "add_adapter";

/** terminalText tells where a command runs. A command of the repository needs its folder. */
export const terminalText = (command = "") =>
  `Paste this into a terminal on the computer that runs Groundcrew${command.startsWith("sh scripts/") ? ", in the Groundcrew folder" : ""}:`;

/** adapterLook is the look of the step that adds the adapter. */
export function adapterLook(st: Step): Look {
  const look = stepLook(st.state, true);
  const word = { running: "Adding", failed: "Not added" }[st.state as string];
  return word ? { ...look, word } : look;
}

const path = (name: string) => `api/platforms/${enc(name)}/adapter`;
export const addID = (name: string) => `adapter-add-${name}`;
export const removeID = (name: string) => `adapter-remove-${name}`;
/** The place of the adapter on the page Setup, or in Settings. */
const placeOf = (name: string) => byID(`step-${name}`) || byID(`adapter-${name}`);

interface AddButtonProps {
  name: string;
  /** The look of the button. */
  look?: string;
  children?: ReactNode;
}
/** AddButton gives the job to the setup helper. The broker also keeps the yes for the part. */
export function AddButton({ name, look = "main", children = "Add adapter" }: AddButtonProps) {
  const id = addID(name);
  return (
    <ActButton
      id={id}
      className={look}
      onClick={() =>
        void stepDo(
          id,
          () => post(path(name)),
          "",
          () => placeOf(name),
        )
      }
    >
      {children}
    </ActButton>
  );
}

/** Working tells what the setup helper does now. A download has a bar. */
export function Working({ step }: { step: Pick<Step, "detail" | "progress"> }) {
  const text = step.detail || "The setup helper works";
  const { done, total } = step.progress || { done: 0, total: 0 };
  const percent = total > 0 ? Math.min(100, Math.floor((done / total) * 100)) : null;
  return (
    <>
      {percent !== null && <progress aria-label={text} max={100} value={percent} />}
      <p className="sub">
        {text}
        {percent !== null && `: ${percent}%`}. You can close this page.
      </p>
    </>
  );
}

/** NotAdded has the cause, and the last lines of the output. */
export function NotAdded({ name, step }: { name: string; step: Step }) {
  return (
    <>
      <Fault>{step.detail}</Fault>
      {step.output && (
        <RunLog
          id={`adapter-log-${name}`}
          label="Output of the setup helper"
          lines={numbered(step.output.split("\n"))}
        />
      )}
    </>
  );
}

/** ByHand is the command for an installation with no setup helper. */
export const ByHand = ({ id, command = "" }: { id: string; command?: string }) => (
  <>
    <p className="sub">{terminalText(command)}</p>
    <CommandBox id={id} command={command} />
  </>
);

/** AddBody shows the step that adds an adapter. more: the buttons after the one that adds it. */
export function AddBody({ name, step, more }: { name: string; step: Step; more?: ReactNode }) {
  if (step.state === "running") return <Working step={step} />;
  const click = canAdd(step) && <AddButton name={name}>{step.state === "failed" ? "Try again" : undefined}</AddButton>;
  return (
    <>
      {step.state === "failed" && <NotAdded name={name} step={step} />}
      {!click && <ByHand id={`onb-copy-${name}`} command={step.do} />}
      {(click || more) && (
        <div className="bar">
          {click}
          {more}
        </div>
      )}
    </>
  );
}

/** Removal is the button "Remove adapter" of a platform, with its question. */
export function Removal({ platform: p }: { platform: Platform }) {
  const id = removeID(p.name);
  const open = useStore(asking) === id;
  const work = p.adapter?.action === "remove" ? p.adapter : undefined;
  if (!p.can_remove) return null;
  const remove = () => {
    asking.set(null);
    void stepDo(
      id,
      () => call(path(p.name), { method: "DELETE" }),
      "",
      () => placeOf(p.name),
    );
  };
  const keep = () => {
    asking.set(null);
    byID(id)?.focus();
  };
  return (
    <div className="block cardform">
      {work?.state === "failed" && <Fault>The adapter is not removed: {work.text}</Fault>}
      <div className="bar">
        <ActButton id={id} className="danger" disabled={p.runs > 0} onClick={() => asking.set(open ? null : id)}>
          Remove adapter
        </ActButton>
        {p.runs > 0 && (
          <span className="sub">
            You can remove the adapter when its {p.runs === 1 ? "1 run ends" : `${p.runs} runs end`}.
          </span>
        )}
      </div>
      {open && (
        <AskBox
          text={`Remove the adapter of ${p.title}? ${p.title} gives no tasks to Groundcrew then. Its settings stay for the next time.`}
          label="Remove the adapter"
          yes="Remove adapter"
          onYes={remove}
          onKeep={keep}
        />
      )}
      <ErrorLine id={id} />
    </div>
  );
}
