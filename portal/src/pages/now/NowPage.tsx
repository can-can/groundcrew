import { useState } from "react";
import { textOf } from "../../api/client.ts";
import {
  useArtifacts,
  useBroker,
  useConnectorCalls,
  useConnectors,
  useKeys,
  useOnboarding,
  useSessions,
  useTaskList,
} from "../../api/queries.ts";
import { reload } from "../../api/query.ts";
import type { BrokerState } from "../../api/types.ts";
import { act } from "../../lib/actions.ts";
import { ago, artifactKind, count, short } from "../../lib/format.ts";
import { canUsePasskey, passkeyLabel, registerPasskey } from "../../lib/passkey.ts";
import { withAccount } from "../../lib/services.ts";
import { taskHref } from "../../rows/labels.tsx";
import { ProgramUsage } from "../../rows/usage.tsx";
import { ActButton, ErrorLine } from "../../ui/actions.tsx";
import { Empty, Section } from "../../ui/basics.tsx";
import { NewTaskButton, PageHead } from "../../ui/Page.tsx";
import { NoThumb, Thumb } from "../../ui/Thumb.tsx";
import { type Group, taskGroups } from "../tasks/groups.ts";
import { Apron } from "./Apron.tsx";
import { Needs } from "./Needs.tsx";
import { needsOf } from "./needs.ts";
import { standsOf } from "./scene.ts";

let passkeyOfferDismissed = false;
const offerAct = "offer-add-passkey";

/** useNeeds gives all that needs the person now. The navigation shows their number. */
export function useNeeds() {
  const s = useBroker();
  const { data: keys } = useKeys();
  const { data: d } = useOnboarding();
  return needsOf(s, keys?.keys || [], d);
}

function headline(working: number, needs: number) {
  const agents = working ? count(working, "agent works", "agents work") : "No agent works";
  return `${agents}. ${needs ? count(needs, "thing needs", "things need") : "Nothing needs"} you.`;
}

/** The page Now: what runs, what needs the person, how much of the limits is used, and what is done. */
export function NowPage({ lost }: { lost: boolean }) {
  const s = useBroker();
  const on = !!s.connectors_on;
  const tasks = useTaskList();
  const artifacts = useArtifacts();
  const services = useConnectors("", "connected", on);
  const calls = useConnectorCalls(on);
  const sessions = useSessions();
  const [dismissed, setDismissed] = useState(passkeyOfferDismissed);
  const needs = useNeeds();
  const list = tasks.data || [];
  const working = standsOf(s, list).filter((x) => x.state !== "limit").length;
  const { groups } = taskGroups(s, list, artifacts.data?.artifacts || []);
  const sess = sessions.data;
  const rpID = sess?.passkey_rpid || "";
  const showOffer =
    !dismissed &&
    canUsePasskey() &&
    !!sess &&
    !sess.open &&
    !!sess.passkey_eligible &&
    !(sess.passkeys || []).some((k) => k.rp_id === rpID);
  const label = passkeyLabel();
  return (
    <>
      <PageHead title={headline(working, needs.length)}>
        <NewTaskButton />
      </PageHead>
      {showOffer && (
        <div className="nowbar run passkey-offer" id="passkey-offer">
          <p className="nowtext">
            Sign in with {label.offer} the next time?
            <br />
            <span className="sub">No link and no terminal, also after a long time.</span>
            <ErrorLine id={offerAct} />
          </p>
          <ActButton
            id={offerAct}
            className="main"
            onClick={() =>
              void act(offerAct, () => registerPasskey(), {
                done: `Done. The next time, use ${label.offer}.`,
                after: () => reload("sessions"),
              })
            }
          >
            Add a passkey
          </ActButton>
          <button
            type="button"
            id="offer-dismiss"
            onClick={() => {
              passkeyOfferDismissed = true;
              setDismissed(true);
            }}
          >
            Not now
          </button>
        </div>
      )}
      <Apron lost={lost} tasks={list} services={services.data?.items.filter(withAccount)} calls={calls.data} />
      <div className="under">
        <Needs needs={needs} />
        <Section title="Usage" sub="The line shows the time that is gone">
          <div>
            {s.logins
              .filter((l) => l.state !== "missing")
              .map((l) => (
                <ProgramUsage key={l.program} login={l} />
              ))}
          </div>
        </Section>
        <JustDone
          groups={groups}
          s={s}
          error={tasks.error || artifacts.error}
          read={!!(tasks.data && artifacts.data)}
        />
      </div>
    </>
  );
}

interface DoneProps {
  groups: Group[];
  s: BrokerState;
  error: Error | null;
  /** The page has the tasks and the artifacts. */
  read: boolean;
}
function JustDone({ groups, s, error, read }: DoneProps) {
  const waits = (g: Group) => g.sandboxes.some((x) => s.limits?.waits.some((w) => w.key_id === x.key_id));
  const done = groups
    .filter((g) => g.at && !waits(g) && !g.sandboxes.some((x) => x.runs.length) && g.view?.state !== "running")
    .slice(0, 3);
  return (
    <Section title="Just done" className="done">
      <div>
        {done.map((g) => {
          const type = g.artifacts[0]?.type;
          const what = g.view?.state === "failed" ? "Failed" : type ? artifactKind(type) : [...g.agents].join(", ");
          return (
            <a className="line" key={g.id} href={taskHref(g.label)} data-done={g.id}>
              {type ? <Thumb type={type} /> : <NoThumb />}
              <span className="grow">
                <span className="name">{g.view ? short(g.view.prompt) : g.label.title || g.label.issue}</span>
                <span className="sub">
                  {[what, ago(new Date(g.at).toISOString(), s.now)].filter(Boolean).join(", ")}
                </span>
              </span>
            </a>
          );
        })}
        {!read && error && <Empty>The broker cannot read all tasks: {textOf(error)}</Empty>}
        {!done.length && (read || !error) && <Empty>{read ? "No task ended yet." : "Reads the tasks."}</Empty>}
      </div>
    </Section>
  );
}
