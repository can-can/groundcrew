import type { ReactNode } from "react";
import { useAnyError } from "../lib/actions.ts";
import { ErrorLine } from "./actions.tsx";
import { Tag, type TagKind } from "./basics.tsx";

/** Look is the icon and the tag of a step. */
export interface Look {
  icon: string;
  mark: string;
  tag: TagKind;
  word: string;
}
const looks: Record<string, Look> = {
  done: { icon: "ok", mark: "✓", tag: "run", word: "Done" },
  running: { icon: "turn", mark: "", tag: "run", word: "Runs" },
  failed: { icon: "bad", mark: "!", tag: "bad", word: "Failed" },
  old: { icon: "you", mark: "!", tag: "wait", word: "Old" },
  skipped: { icon: "", mark: "", tag: "", word: "Skipped" },
};
const yours: Look = { icon: "you", mark: "!", tag: "wait", word: "Your step" };
const waits: Look = { icon: "", mark: "", tag: "", word: "Waits" };
/** stepLook gives the look of a state. open: the step is the next one. */
export const stepLook = (state: string, open = false): Look => looks[state] || (open ? yours : waits);

interface StepRowProps {
  /** The end of the element ID. */
  id: string;
  name: string;
  /** Who does the step. None: the row is not one step. */
  doer?: string;
  look: Look;
  /** This row needs an action. */
  now?: boolean;
  /** The lines below the name. */
  subs?: ReactNode[];
  /** What is below the row. */
  children?: ReactNode;
  /** The IDs of the actions whose errors are below the row. */
  errors?: string[];
  /** What is at the end of the row in place of the tag. */
  end?: ReactNode;
}
/** StepRow is one row of the page Setup. */
export function StepRow({ id, name, doer, look, now, subs = [], children, errors = [], end }: StepRowProps) {
  const failed = useAnyError(errors);
  const open = !!children || failed;
  return (
    <div id={`step-${id}`} tabIndex={-1} className={`step${now ? " now" : ""}${open ? " open" : ""}`}>
      <span className={`icon ${look.icon}`} aria-hidden="true">
        {look.mark}
      </span>
      <div>
        <span className="name">{name}</span>{" "}
        {doer && <span className={`doer${doer === "You" ? " you" : ""}`}>{doer}</span>}
        <SubLines of={subs} />
      </div>
      {end || <Tag kind={look.tag}>{look.word}</Tag>}
      {open && (
        <div className="in">
          {children}
          {errors.map((e) => (
            <ErrorLine key={e} id={e} />
          ))}
        </div>
      )}
    </div>
  );
}

const SubLines = ({ of }: { of: ReactNode[] }) =>
  of.filter(Boolean).map((x, i) => (
    // biome-ignore lint/suspicious/noArrayIndexKey: the lines have no other name, and they do not move
    <div className="sub" key={i}>
      {x}
    </div>
  ));
