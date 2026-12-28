import type { Step } from "../../api/types.ts";
import { isOpen } from "../../lib/steps.ts";
import { StepRow, stepLook } from "../../ui/StepRow.tsx";

/** PlainRow has only the state of a step that this page does not know. */
export function PlainRow({ step: st }: { step: Step }) {
  const person = st.who === "person";
  return (
    <StepRow
      id={st.id}
      name={st.id}
      doer={person ? "You" : "Groundcrew"}
      look={stepLook(st.state, true)}
      now={person && isOpen(st) && st.state !== "running"}
      subs={[st.detail]}
    />
  );
}
