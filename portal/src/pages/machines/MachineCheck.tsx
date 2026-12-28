import { useLayoutEffect, useRef, useState } from "react";
import type { Machine, Step } from "../../api/types.ts";
import { clock, day } from "../../lib/format.ts";
import { stepDo } from "../../lib/step-action.ts";
import { ActButton, ErrorLine } from "../../ui/actions.tsx";
import { ScrollText } from "../../ui/output.tsx";
import { JoinBox } from "./JoinBox.tsx";
import { checkSteps } from "./machines.ts";
import { machineFocus, machinePath, machineWrite } from "./work.ts";

interface CheckProps {
  machine: Machine;
  /** The start of the ID of the button. */
  id: string;
  step: string;
  className?: string;
  children: string;
}
export function CheckButton({ machine: m, id: start, step, className, children }: CheckProps) {
  const id = `${start}-${m.name}`;
  const go = () =>
    void stepDo(
      id,
      () => machineWrite(machinePath(m.name, "check"), { step }),
      "The check starts.",
      () => machineFocus(id),
    );
  return (
    <ActButton id={id} className={className} onClick={go}>
      {children}
    </ActButton>
  );
}

/**
 * FailedCheck is what the person can do when a step of the check failed. With an old host
 * agent, the job can fail too: then its output tells why. main: it is the next step.
 */
export function FailedCheck({ machine: m, step: st, main }: { machine: Machine; step: Step; main?: boolean }) {
  const old = m.old_agent && st.id === "mac_image";
  const output = (old ? m.steps?.find((x) => x.id === "mac_first_job") : st)?.output;
  return (
    <>
      {output && (
        <ScrollText className="runlog" id={`mac-out-${m.name}`} label="Output of the step">
          {output}
        </ScrollText>
      )}
      {old && m.saved && <JoinBox machine={m} main={main} />}
      <div className="bar">
        {old ? (
          <CheckButton id="mac-job" machine={m} step="job">
            Start the first job
          </CheckButton>
        ) : (
          <CheckButton id="mac-try" machine={m} step={checkSteps[st.id]} className={main ? "main" : ""}>
            Try again
          </CheckButton>
        )}
      </div>
      <ErrorLine id={`mac-try-${m.name}`} />
      <ErrorLine id={`mac-job-${m.name}`} />
    </>
  );
}

/** MachineFilm is the film of the last check. A new check gives it a new address. */
export function MachineFilm({ machine: m }: { machine: Machine }) {
  if (!m.film) return null;
  const at = Date.parse(m.film);
  return (
    <figure>
      <Film key={`${m.name}-${at}`} name={m.name} src={`${machinePath(m.name, "film")}?t=${at}`} />
      <figcaption className="sub">
        The film is of the check on {day(m.film)} at {clock(m.film)}. The test opens a sample app and taps its button.
        Then the text in the app changes to “Tapped 1”.
      </figcaption>
    </figure>
  );
}

function Film({ name, src }: { name: string; src: string }) {
  const [bad, setBad] = useState(false);
  const box = useRef<HTMLDivElement>(null);
  const move = useRef(false); // the focus goes with the change of the element
  const change = (to: boolean) => {
    move.current = !!box.current?.contains(document.activeElement);
    setBad(to);
  };
  // biome-ignore lint/correctness/useExhaustiveDependencies: the focus moves when the element changes
  useLayoutEffect(() => {
    if (move.current) box.current?.querySelector<HTMLElement>("video, button")?.focus();
    move.current = false;
  }, [bad]);
  return (
    <div ref={box}>
      {bad ? (
        <div className="bar">
          <p className="error">The browser cannot show the film.</p>
          <button type="button" id={`mac-film-again-${name}`} onClick={() => change(false)}>
            Load the film again
          </button>
        </div>
      ) : (
        // biome-ignore lint/a11y/useMediaCaption: the film has no sound
        <video
          controls
          preload="metadata"
          playsInline
          src={src}
          aria-label={`Film of the sample test on the Mac ${name}`}
          onError={() => change(true)}
        />
      )}
    </div>
  );
}
