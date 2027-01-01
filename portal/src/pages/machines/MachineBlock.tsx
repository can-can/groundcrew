import { useBroker, useMachines, usePlatforms } from "../../api/queries.ts";
import type { Machine } from "../../api/types.ts";
import { asking, useBusy } from "../../lib/actions.ts";
import { forOS } from "../../lib/format.ts";
import { stepDo } from "../../lib/step-action.ts";
import { isOpen } from "../../lib/steps.ts";
import { useStore } from "../../lib/store.ts";
import { ActButton, AskBox, ErrorLine, PostButton } from "../../ui/actions.tsx";
import { Lines, ShortRow, Tag } from "../../ui/basics.tsx";
import { stepLook } from "../../ui/StepRow.tsx";
import { showThenFocus } from "../../ui/show.ts";
import { codeMade, JoinBox } from "./JoinBox.tsx";
import { CheckButton, FailedCheck } from "./MachineCheck.tsx";
import { MachineForm } from "./MachineForm.tsx";
import {
  askDone,
  askPath,
  checkSteps,
  envAgents,
  failedCheck,
  limitsText,
  machineAgents,
  sourceText,
  stepNames,
  stepState,
} from "./machines.ts";
import {
  askCode,
  closeMachineForm,
  codes,
  machineFocus,
  machineForm,
  machinePath,
  machineWrite,
  openMachineForm,
} from "./work.ts";

/** RemoveQuestion is the question before the values of the page for a machine go away. */
function RemoveQuestion({ machine: m, id }: { machine: Machine; id: string }) {
  const label = m.env ? "Use the values of .env" : forOS(m.os, "Remove the Mac");
  const text = m.env ? (
    `Use only the values of .env for the Mac ${m.name}? The values of this page go away. If the Mac joined with a command of this page, it must use its old token again.`
  ) : m.os ? (
    <>
      Remove the Linux machine {m.name}? Agents cannot send jobs to it then, and its settings and its token go away. The
      folder ~/gc-jobs on it stays. To remove the host agent, run this on the machine:{" "}
      <code>bash ~/.config/gc-host/join.sh --uninstall</code>
    </>
  ) : (
    <>
      Remove the Mac {m.name}? Agents cannot send jobs to it then, and its settings, its film and its token go away. The
      build VMs on the Mac stay. To remove the host agent, run this on the Mac:{" "}
      <code>bash ~/.config/gc-host/install-host-agent.sh --uninstall</code>
    </>
  );
  return (
    <AskBox
      text={text}
      label={label}
      yes={m.env ? "Use .env" : label}
      sureID="mac-sure"
      keepID="mac-keep"
      onKeep={() => showThenFocus(() => asking.set(null), id)}
      onYes={() => {
        asking.set(null);
        void stepDo(
          id,
          () => machineWrite(machinePath(m.name), undefined, "DELETE"),
          m.env ? "The values of .env are used." : forOS(m.os, "The Mac is removed."),
          () => machineFocus(id),
        );
      }}
    />
  );
}

/** Buttons are the actions for a machine with no open form and no open question. */
function Buttons({ machine: m, joins, checked }: { machine: Machine; joins: boolean; checked: boolean }) {
  const remove = `mac-remove-${m.name}`;
  const code = `mac-code-${m.name}`;
  const removing = useBusy(remove);
  return (
    <div className="bar">
      <button
        type="button"
        id={`mac-change-${m.name}`}
        onClick={() => {
          showThenFocus(() => openMachineForm(m.name, m.os));
          document.querySelector<HTMLElement>("#mac-agents input")?.focus();
        }}
      >
        Change
      </button>
      {m.saved && !joins && (
        <ActButton
          id={code}
          onClick={() =>
            void stepDo(
              code,
              () => askCode(m.name),
              codeMade,
              () => machineFocus(code),
            )
          }
        >
          New code
        </ActButton>
      )}
      {checked && (
        <CheckButton id="mac-try" machine={m} step={m.os ? "job" : "image"}>
          {m.film || m.os ? "Check again" : "Start the check"}
        </CheckButton>
      )}
      {m.saved && (
        <button
          type="button"
          id={remove}
          className="danger"
          disabled={removing}
          onClick={() => {
            closeMachineForm();
            asking.set(remove);
          }}
        >
          {removing ? "Wait" : m.env ? "Use the values of .env" : "Remove"}
        </button>
      )}
    </div>
  );
}

/** AgentsText tells which agents can send jobs, with one line for each workspace. */
function AgentsText({ machine: m }: { machine: Machine }) {
  const { data: all } = useMachines();
  const { data: platforms } = usePlatforms();
  const env = envAgents(all, m.os);
  const groups = machineAgents(platforms, m);
  return (
    <>
      {groups.map(([place, agents]) => (
        <div key={place}>
          {groups.length > 1 && place && <b>{place}: </b>}
          {agents.map((a) => a.name).join(", ")}
        </div>
      ))}
      {!groups.length && !m.env && <div>{forOS(m.os, "No agent can use this Mac.")}</div>}
      {env.length > 0 && <div>The agents of .env can also send jobs: {env.join(", ")}.</div>}
    </>
  );
}

/** Asks has the button for a machine that started again and has no token. */
function Asks({ name }: { name: string }) {
  const asks = useBroker().macs.find((m) => m.name === name)?.asks || [];
  if (!asks.length) return null;
  return (
    <div className="asks" role="status">
      <p>
        <b>{name} started again and waits for your permission.</b> Its token was only in its memory, never on its disk.
      </p>
      {asks.length > 1 && (
        <p className="error">
          {asks.length} computers ask with this name. Allow only the one with the code in the log of your machine:{" "}
          <code>bash ~/.config/gc-host/join.sh --status</code>
        </p>
      )}
      {asks.map((a) => (
        <div className="bar" key={a.id}>
          <PostButton path={askPath(name, a)} done={askDone}>
            Allow
          </PostButton>
          <span className="sub">Code {a.code}</span>
        </div>
      ))}
    </div>
  );
}

/** MachineBlock has the settings of a machine, its check and its buttons. It is below the places of the machine. */
export function MachineBlock({ machine: m }: { machine: Machine }) {
  const form = useStore(machineForm);
  const code = useStore(codes)[m.name];
  const question = useStore(asking);
  const remove = `mac-remove-${m.name}`;
  const checks = (m.steps || []).filter((st) => checkSteps[st.id]);
  const failed = failedCheck(m);
  const open = checks.some(isOpen);
  const connected = stepState(m, "mac_agent") === "done";
  const old = !!failed && !!m.old_agent && failed.id === "mac_image"; // FailedCheck has the join box then
  const joins = !connected || !!code;
  const label = forOS(m.os, "Settings of the Mac ") + m.name;
  return (
    // biome-ignore lint/a11y/useSemanticElements: a fieldset has a different look and is for fields
    <div className="block macset" id={`macbox-${m.name}`} tabIndex={-1} role="group" aria-label={label}>
      <Asks name={m.name} />
      <dl className="terms">
        <dt>Agents</dt>
        <dd>
          <AgentsText machine={m} />
        </dd>
        <dt>Limits</dt>
        <dd>
          <Lines of={[limitsText(m), sourceText(m)]} />
        </dd>
        {m.token_on_disk && (
          <>
            <dt>Token</dt>
            <dd>
              It is in a file on the disk of {forOS(m.os, "this Mac")}.{" "}
              {m.os
                ? "A new join command takes it off the disk."
                : "A new join command moves it to the keychain, and the file goes away."}
            </dd>
          </>
        )}
      </dl>
      {connected && open && (
        <div className="checks">
          {checks.map((st) => {
            const look = stepLook(st.state);
            return (
              <ShortRow
                key={st.id}
                name={stepNames[st.id]}
                sub={st.state === "failed" ? <span className="error">{st.detail}</span> : st.detail}
              >
                <Tag kind={look.tag}>{look.word}</Tag>
              </ShortRow>
            );
          })}
        </div>
      )}
      {connected && !open && <p>{checks.at(-1)?.detail}</p>}
      {connected && failed && <FailedCheck machine={m} step={failed} />}
      {joins && !old && (
        <>
          {!connected && code?.command && (
            <p className="sub">
              {m.os
                ? "On the Linux machine, as the user who will run the jobs (not root):"
                : "On the Mac, as the user who will own the VMs:"}
            </p>
          )}
          <JoinBox machine={m} />
        </>
      )}
      {form.open === m.name ? (
        <MachineForm machine={m} />
      ) : question === remove ? (
        <RemoveQuestion machine={m} id={remove} />
      ) : (
        <Buttons machine={m} joins={joins || old} checked={connected && !open} />
      )}
      {!joins && <ErrorLine id={`mac-code-${m.name}`} />}
      {!failed && <ErrorLine id={`mac-try-${m.name}`} />}
      <ErrorLine id={remove} />
    </div>
  );
}
