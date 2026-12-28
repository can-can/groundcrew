import { useBusy } from "../../lib/actions.ts";
import { forOS } from "../../lib/format.ts";
import { useStore } from "../../lib/store.ts";
import { Drawer } from "../../ui/Drawer.tsx";
import { MachineForm } from "./MachineForm.tsx";
import { linuxText, macText } from "./machines.ts";
import { closeMachineForm, machineForm } from "./work.ts";

const systems = [
  ["", "Mac"],
  ["linux", "Linux machine"],
] as const;

/** AddMachine is the form for a new machine. Its join command is on the page, after the machine is in the list. */
export function AddMachine() {
  const { open, os } = useStore(machineForm);
  const busy = useBusy("mac-save");
  return (
    <Drawer open={open === ""} title={forOS(os, "Add a Mac")} onClose={() => open === "" && closeMachineForm()}>
      <div className="stack macset">
        <fieldset className="set">
          <legend>What is it?</legend>
          <div className="opts">
            {systems.map(([id, name]) => (
              <button
                key={id}
                type="button"
                id={`mac-os:${id || "mac"}`}
                aria-pressed={os === id}
                disabled={busy}
                onClick={() => machineForm.set((f) => ({ ...f, os: id, bad: "" }))}
              >
                {name}
              </button>
            ))}
          </div>
        </fieldset>
        <p className="sub">{os ? linuxText : macText}</p>
        <MachineForm machine={null} />
      </div>
    </Drawer>
  );
}
