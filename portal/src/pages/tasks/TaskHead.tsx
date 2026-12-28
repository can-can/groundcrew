import type { ReactNode } from "react";
import { BackLink } from "../../ui/Page.tsx";
import { PlaneIcon } from "../../ui/planes.tsx";
import { Live, Since } from "../../ui/time.tsx";

interface Props {
  title: string;
  /** Who works on it, and its number. */
  sub: string;
  program?: string;
  /** What happens now, or what happened last. */
  says: string;
  /** The start of the run that works now. */
  since?: string;
  /** The buttons, and the question of a button. */
  acts?: ReactNode;
  question?: ReactNode;
}
/** TaskHead is the head of a task: the sign of a stand of the apron, but large. */
export const TaskHead = ({ title, sub, program = "", says, since, acts, question }: Props) => (
  <>
    <BackLink to="#tasks" id="task-back">
      All tasks
    </BackLink>
    <div className="taskhead">
      <PlaneIcon program={program} />
      <div>
        <h2>{title}</h2>
        <p className="sub">{sub}</p>
        <div className="does">
          <Live text={says} />
          {since && <Since from={since} />}
        </div>
      </div>
      {acts && <div className="acts">{acts}</div>}
      {question}
    </div>
  </>
);
