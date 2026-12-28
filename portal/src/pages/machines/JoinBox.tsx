import { useState } from "react";
import type { Machine } from "../../api/types.ts";
import { useBusy } from "../../lib/actions.ts";
import { clock, forOS } from "../../lib/format.ts";
import { stepDo } from "../../lib/step-action.ts";
import { useStore } from "../../lib/store.ts";
import { ActButton, ErrorLine } from "../../ui/actions.tsx";
import { Field } from "../../ui/fields.tsx";
import { CommandBox } from "../../ui/output.tsx";
import { stepState } from "./machines.ts";
import { askCode, codes, machineFocus } from "./work.ts";

export const codeMade = "The page shows a new join command.";

/** JoinBox gives the join command of a machine, and the button for a new code. main: this is the next step of the person. */
export function JoinBox({ machine: m, main }: { machine: Machine; main?: boolean }) {
  const code = useStore(codes)[m.name];
  const id = `mac-code-${m.name}`;
  const to = `mac-to-${m.name}`;
  const [typed, setTyped] = useState<string>();
  const address = typed ?? m.address ?? "";
  const busy = useBusy(id);
  const state = stepState(m, "mac_agent");
  const send = async () => {
    await askCode(m.name, address.trim());
    setTyped(undefined);
  };
  const click = () => void stepDo(id, send, codeMade, () => machineFocus(id));
  return (
    <>
      {code?.command && (
        <>
          <div>
            <CommandBox key={code.command} id={`mac-copy-${m.name}`} command={code.command} />
          </div>
          <p className="sub">
            The code ends at {clock(code.until)}. The code works one time, for 30 minutes. The command installs the host
            agent as a service of your user.{" "}
            {m.os
              ? "It can use sudo one time: the service must run also when you are not signed in."
              : "It needs no admin password. macOS can ask one permission question."}
          </p>
        </>
      )}
      {code && !code.command && <p>The join code ended. Make a new one.</p>}
      {!code && state === "todo" && (
        <p className="sub">
          The page shows a join command only one time, in the window that made it. Make a new code to get a command.
        </p>
      )}
      <form
        className="newcode"
        onSubmit={(ev) => {
          ev.preventDefault();
          click();
        }}
      >
        <label htmlFor={to}>Address of the Docker host</label>
        <div className="bar">
          <Field
            id={to}
            type="text"
            autoCapitalize="off"
            spellCheck={false}
            disabled={busy}
            value={address}
            onText={setTyped}
          />
          <ActButton id={id} className={main && !code?.command && state !== "running" ? "main" : ""} onClick={click}>
            New code
          </ActButton>
        </div>
        <p className="sub">{forOS(m.os, "The Mac connects to this address. A new code ends the code before it.")}</p>
      </form>
      <ErrorLine id={id} />
    </>
  );
}
