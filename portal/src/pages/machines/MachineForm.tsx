import type { ReactNode } from "react";
import { textOf } from "../../api/client.ts";
import { useMachines, useOnboarding, usePlatforms } from "../../api/queries.ts";
import type { Machine } from "../../api/types.ts";
import { awayText as platformAway } from "../../cards/CardBody.tsx";
import { useBusy, useError } from "../../lib/actions.ts";
import { forOS } from "../../lib/format.ts";
import { stepDo } from "../../lib/step-action.ts";
import { useStore } from "../../lib/store.ts";
import { ErrorLine } from "../../ui/actions.tsx";
import { Fault } from "../../ui/basics.tsx";
import { FieldBox } from "../../ui/fields.tsx";
import { showThenFocus } from "../../ui/show.ts";
import { agentsNow, limitValue } from "./form.ts";
import { agentChoices, baseText, byPlace, chosenAgents, envAgents, hostAddresses, numbersOf } from "./machines.ts";
import { changeForm, closeMachineForm, machineFocus, machineForm, saveMachine } from "./work.ts";

const saveID = "mac-save";

/** AgentBoxes is the choice of the agents that can send jobs. */
function AgentBoxes({ machine: m, os, off }: { machine: Machine | null; os: string; off: boolean }) {
  const form = useStore(machineForm);
  const platforms = usePlatforms();
  const machines = useMachines();
  const error = useError(saveID);
  const chosen = agentsNow(form, m, platforms.data);
  const bad = error && form.bad === "mac-agents";
  const env = envAgents(machines.data, os);
  const pick = (id: string, on: boolean) =>
    changeForm(m, (f) => ({
      agents: [...agentsNow(f, m, platforms.data).filter((x) => x !== id), ...(on ? [id] : [])],
    }));
  return (
    <fieldset id="mac-agents" aria-describedby={`mac-agents-help${bad ? " mac-agents-error" : ""}`}>
      <legend>{forOS(os, "Agents that can send macOS jobs")}</legend>
      {byPlace(agentChoices(platforms.data, [...chosenAgents(platforms.data, m?.agents || []), ...chosen])).map(
        ([place, agents]) => (
          <div className="picks" key={place}>
            {place && <b>{place}</b>}
            {agents.map((a) => (
              <label className="pick" key={a.id}>
                <input
                  id={`mac-agent-${a.id}`}
                  type="checkbox"
                  checked={chosen.includes(a.id)}
                  disabled={off}
                  onChange={(ev) => pick(a.id, ev.target.checked)}
                />
                <span>
                  {a.name}
                  {place && <span className="heard">, {place}</span>}
                </span>
              </label>
            ))}
          </div>
        ),
      )}
      {bad && <Fault id="mac-agents-error">{error}</Fault>}
      {platforms.error && <Fault>The broker cannot read the agents of the platforms: {textOf(platforms.error)}</Fault>}
      {platforms.data
        ?.filter((p) => !p.connected)
        .map((p) => (
          <p className="sub" key={p.name}>
            {platformAway(p)}
          </p>
        ))}
      <p className="sub" id="mac-agents-help">
        {forOS(os, "An agent that you select for one Mac can send jobs to all Macs.")}
        {env.length > 0 && ` The agents of .env can also send jobs: ${env.join(", ")}.`}
      </p>
    </fieldset>
  );
}

/**
 * MachineForm is the form for a machine (null: a new one). needed: the step of the page
 * Setup needs the form, so it has no Cancel.
 */
export function MachineForm({ machine: m, needed = false }: { machine: Machine | null; needed?: boolean }) {
  const form = useStore(machineForm);
  const { data: d } = useOnboarding();
  const off = useBusy(saveID);
  const error = useError(saveID);
  const os = (m ? m.os : form.os) || "";
  const { first, others } = hostAddresses(window.location.hostname, d?.addresses);
  const box = (
    id: string,
    label: string,
    help: string,
    value: string,
    more: { placeholder?: string; inputMode?: "decimal" | "numeric" },
  ) => (
    <FieldBox
      key={id}
      id={id}
      label={label}
      help={help}
      error={form.bad === id ? error : ""}
      type="text"
      autoCapitalize="off"
      disabled={off}
      value={form.values[id] ?? value}
      onText={(t) => changeForm(m, (f) => ({ values: { ...f.values, [id]: t } }))}
      {...more}
    />
  );
  const save = () =>
    void stepDo(
      saveID,
      () => saveMachine(m, needed, first),
      forOS(os, m ? "The settings of the Mac are saved." : "The Mac is in the list."),
      () => machineFocus(saveID),
    );
  const cancel = () =>
    showThenFocus(closeMachineForm, m ? `mac-change-${m.name}` : "", os ? "mac-add-linux" : "mac-add", "step-macos");
  const addressHelp: ReactNode[] = [
    forOS(os, "The Mac connects to this address."),
    others.length > 0 && `Other addresses of this computer: ${others.join(", ")}.`,
    forOS(os, "Use localhost only when Docker runs on the same Mac."),
    "With GC_MACOS_BIND=127.0.0.1 in .env, no other computer can connect.",
  ];
  return (
    <form
      className="in macform"
      noValidate
      onSubmit={(ev) => {
        ev.preventDefault();
        save();
      }}
    >
      <div className="fields">
        {!m &&
          box(
            "mac-name",
            forOS(os, "Name of the Mac"),
            `Small letters, digits and hyphens, for example ${os ? "tests-1." : "mini-1."}`,
            "",
            {},
          )}
        <AgentBoxes machine={m} os={os} off={off} />
        {!m && box("mac-address", "Address of the Docker host", addressHelp.filter(Boolean).join(" "), first, {})}
        {m && !needed && (
          <>
            <div className="numbers">
              {numbersOf(m).map((x) =>
                box(x.id, x.label, "", limitValue(m, x), {
                  inputMode: x.unit ? "decimal" : "numeric",
                  placeholder: baseText(m, x),
                }),
              )}
            </div>
            <p className="sub">
              An empty field uses {m.env ? "the value of .env" : "the default"}. No job stops: new limits are for the
              next jobs
              {os ? "." : ", and a new size is for the next new build VM."}
            </p>
          </>
        )}
      </div>
      {!form.bad && <ErrorLine id={saveID} />}
      <div className="bar">
        <button id={saveID} type="submit" className="main" disabled={off}>
          {off ? "Wait" : m ? "Save" : forOS(os, "Add the Mac")}
        </button>
        {!needed && !off && (
          <button type="button" id="mac-cancel" onClick={cancel}>
            Cancel
          </button>
        )}
      </div>
    </form>
  );
}
