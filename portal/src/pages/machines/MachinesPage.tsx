import { textOf } from "../../api/client.ts";
import { useBroker, useMachines, usePlatforms } from "../../api/queries.ts";
import { forOS } from "../../lib/format.ts";
import { useStore } from "../../lib/store.ts";
import { JobRow } from "../../rows/jobs.tsx";
import { Fault, Section } from "../../ui/basics.tsx";
import { Icon } from "../../ui/Icon.tsx";
import { PageHead } from "../../ui/Page.tsx";
import { showThenFocus } from "../../ui/show.ts";
import { OwnAgentJobs } from "../tools/OwnAgents.tsx";
import { AddMachine } from "./AddMachine.tsx";
import { Hangar } from "./Hangar.tsx";
import { MachineNow } from "./MachineNow.tsx";
import { linuxText, machineNamed, macText } from "./machines.ts";
import { closeMachineForm, machineForm, openMachineForm } from "./work.ts";

const openAdd = (os: string) => showThenFocus(() => openMachineForm("", os), "mac-name");

/** GoneForm: the machine of the open form is not in the list now. */
function GoneForm() {
  const { open, os, agents } = useStore(machineForm);
  const name = open || "";
  const again = () =>
    showThenFocus(() => openMachineForm("", os, { agents, values: { "mac-name": name } }), "mac-name");
  return (
    <section>
      <div className="block macset">
        <p role="alert">
          {forOS(os, "The Mac ")}
          {name} is not in the list now. It was removed in a different window.
        </p>
        <div className="bar">
          <button type="button" id="mac-again" className="main" onClick={again}>
            Add it again
          </button>
          <button
            type="button"
            id="mac-cancel"
            onClick={() => showThenFocus(closeMachineForm, os ? "mac-add-linux" : "mac-add")}
          >
            Close
          </button>
        </div>
      </div>
    </section>
  );
}

/** NoMac is the hangar with no Mac in it. */
const NoMac = () => (
  <section className="hang none">
    <div className="rf">
      <h2>There are no Macs</h2>
    </div>
    <div className="slots">
      <div className="slot">
        <p>{macText}</p>
        <button type="button" onClick={() => openAdd("")}>
          Add a Mac
        </button>
      </div>
    </div>
  </section>
);

/** Jobs has the jobs that wait for a place, and the last jobs that ended. */
function Jobs() {
  const s = useBroker();
  return (
    <>
      <OwnAgentJobs />
      {s.queue.length > 0 && (
        <Section title="Next jobs" sub="They wait for a free place">
          {s.queue.map((j) => (
            <JobRow key={j.id} job={j} />
          ))}
        </Section>
      )}
      <Section title="Last jobs" sub="Since the broker started">
        {s.last_jobs.map((j) => (
          <JobRow key={j.id} job={j} />
        ))}
        {!s.last_jobs.length && <p className="empty">No job ended yet.</p>}
      </Section>
    </>
  );
}

const LinuxBox = ({ none }: { none: boolean }) => (
  <Section
    title="Linux machines"
    end={
      <button type="button" id="mac-add-linux" onClick={() => openAdd("linux")}>
        Add
      </button>
    }
  >
    <div className="block">
      {none && <p>There are no Linux machines.</p>}
      <p className="sub">{linuxText}</p>
    </div>
  </Section>
);

export function MachinesPage() {
  const s = useBroker();
  const machines = useMachines();
  const platforms = usePlatforms(); // the agents that the person can select
  const form = useStore(machineForm);
  if (machines.first || platforms.first) return null;
  const { data, error } = machines;
  // The Macs are first.
  const all = [...s.macs.filter((m) => !m.os), ...s.macs.filter((m) => m.os)];
  const gone = !!form.open && !!data && !machineNamed(data, form.open);
  return (
    <>
      <PageHead title="Machines">
        <button type="button" id="mac-add" onClick={() => openAdd("")}>
          <Icon name="plus" />
          Add a machine
        </button>
      </PageHead>
      {error && <Fault>The broker cannot read the settings of the machines: {textOf(error)}</Fault>}
      {gone && <GoneForm />}
      {!all.some((m) => !m.os) && (
        <div className="mach">
          <div className="stack">
            <NoMac />
            {!all.length && <Jobs />}
          </div>
          {!all.length && <LinuxBox none />}
        </div>
      )}
      {all.map((m, i) => {
        const last = i === all.length - 1; // the rest of the page is below the last machine
        const settings = machineNamed(data, m.name);
        return (
          <div className="mach" key={m.name}>
            <div className="stack">
              <Hangar machine={m} settings={settings} />
              {last && <Jobs />}
            </div>
            <div className="stack">
              <MachineNow machine={m} settings={settings} />
              {last && <LinuxBox none={!all.some((x) => x.os)} />}
            </div>
          </div>
        );
      })}
      <AddMachine />
    </>
  );
}
