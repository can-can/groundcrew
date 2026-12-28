import { createContext, type ReactNode, useContext, useEffect, useRef, useState } from "react";
import type { OnboardingData } from "../api/queries.ts";
import type { BrokerState } from "../api/types.ts";
import { act, useBusy, useError } from "../lib/actions.ts";
import { say } from "../lib/message.ts";
import { replaceHash } from "../lib/route.ts";
import { ActButton, ErrorLine } from "../ui/actions.tsx";
import { Fault } from "../ui/basics.tsx";
import { Field } from "../ui/fields.tsx";
import type { Scene, Van } from "./apron.ts";
import { addressOf, badLamp, checkNames, firstProgram, lampsOf, type Stop } from "./flow.ts";
import { scene } from "./World.tsx";

// The parts that all screens of the onboarding use.

interface Flow {
  d: OnboardingData;
  s: BrokerState;
  /** The connected services. */
  vans: Van[];
}
export const FlowContext = createContext<Flow | null>(null);
export function useFlow(): Flow {
  const flow = useContext(FlowContext);
  if (!flow) throw new Error("this part is only for the onboarding");
  return flow;
}

export const go = (to: Stop) => {
  window.location.hash = addressOf(to);
};
/** useGo is go for the end of an action. It does nothing when the person left the screen before the end. */
export function useGo() {
  const here = useRef(false);
  useEffect(() => {
    here.current = true;
    return () => {
      here.current = false;
    };
  }, []);
  return (to: Stop) => {
    if (here.current) go(to);
  };
}

interface ScreenProps {
  title: ReactNode;
  /** good: the title is a good result. said: it is the sentence of the agent. */
  look?: "good" | "said";
  /** What the picture shows. The rest of the scene comes from the state of the broker. */
  view: Scene["view"];
  shows?: Partial<Scene>;
  /** The ID of a field that gets the focus, so that a paste works at once. If not, the title gets it. */
  first?: string;
  children?: ReactNode;
}
/**
 * Screen is one screen with one step. A new key makes a new screen: it moves in, it gets
 * the focus, and a screen reader says its title.
 */
export function Screen({ title, look, view, shows, first, children }: ScreenProps) {
  const { d, s, vans } = useFlow();
  const box = useRef<HTMLDivElement>(null);
  const now: Scene = {
    view,
    lamps: lampsOf(d),
    bad: badLamp(d),
    program: firstProgram(d, s),
    fuel: false,
    hose: false,
    cargo: false,
    loads: false,
    vans,
    guest: null,
    door: false,
    ...shows,
  };
  // The picture compares the scene with the one before, so each draw can give it.
  useEffect(() => scene.set(now));
  // biome-ignore lint/correctness/useExhaustiveDependencies: the focus moves one time, when the screen comes
  useEffect(() => {
    const e = box.current;
    const stage = e?.closest(".stage");
    if (!e || !stage) return;
    stage.scrollTop = 0;
    const has = document.activeElement;
    if (has && has !== document.body && !stage.contains(has)) return; // the person is at a different control
    const field = first && document.getElementById(first);
    (field || e.querySelector<HTMLElement>("h1"))?.focus({ preventScroll: true });
  }, []);
  return (
    <div className="screen" ref={box}>
      <h1 tabIndex={-1} className={look}>
        {look === "good" && <Tick />}
        {title}
      </h1>
      {children}
    </div>
  );
}

/** useNext goes to the next screen by itself, some moments after ready is true. */
export function useNext(ready: boolean, to: Stop, wait = 2100) {
  const address = addressOf(to);
  useEffect(() => {
    if (!ready) return;
    const timer = window.setTimeout(() => replaceHash(address), wait);
    return () => window.clearTimeout(timer);
  }, [ready, address, wait]);
}
/** useCame tells if a thing became true while the screen was open. If not, the person came back to it. */
export function useCame(now: boolean) {
  const [first] = useState(now);
  return now && !first;
}

// ---- Small parts ----

export const Tick = () => (
  <span className="tick" aria-hidden="true">
    <svg viewBox="0 0 16 16" aria-hidden="true">
      <path d="M3 8.5 6.5 12 13 4.5" />
    </svg>
  </span>
);
/** Waits tells what Groundcrew waits for. Its circle has no end: nobody knows the time. */
export const Waits = ({ children }: { children: ReactNode }) => (
  <p className="waits" role="status">
    <span className="spin" aria-hidden="true" />
    {children}
  </p>
);
/** Progress is a bar for a thing with a known end. name tells what it is. */
export const Progress = ({ name, percent, children }: { name: string; percent: number; children: ReactNode }) => (
  <div className="progress">
    <div role="progressbar" aria-label={name} aria-valuemin={0} aria-valuemax={100} aria-valuenow={percent}>
      <span style={{ width: `${percent}%` }} />
    </div>
    <p>{children}</p>
  </div>
);
export const Note = ({ children, id }: { children: ReactNode; id?: string }) => (
  <p className="note" id={id}>
    {children}
  </p>
);
export const Big = ({ id, onClick, children }: { id: string; onClick: () => void; children: ReactNode }) => (
  <button type="button" id={id} className="big" onClick={onClick}>
    {children}
  </button>
);
export const Lite = ({ id, onClick, children }: { id: string; onClick: () => void; children: ReactNode }) => (
  <button type="button" id={id} className="lite" onClick={onClick}>
    {children}
  </button>
);
/** BigAct is the main button of an action of the broker, with its error. */
export const BigAct = (props: { id: string; onClick?: () => void; submit?: boolean; children: ReactNode }) => (
  <ActButton className="big" {...props} />
);
export { ErrorLine };

const icons: Record<string, ReactNode> = {
  claude: <path d="M12 4v16M4 12h16M6.3 6.3l11.4 11.4M17.7 6.3 6.3 17.7" />,
  codex: <path d="M8 7l-5 5 5 5M16 7l5 5-5 5" />,
  plug: <path d="M9 3v5M15 3v5M6 8h12v3a6 6 0 0 1-12 0zM12 17v4" />,
  list: <path d="M5 6h14M5 12h14M5 18h8" />,
  mac: <path d="M5 5h14a2 2 0 0 1 2 2v8a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2V7a2 2 0 0 1 2-2zM9 21h6" />,
};
interface ChoiceProps {
  id: string;
  /** The name of an icon, or one letter. */
  icon: string;
  colour: string;
  name: string;
  /** What it is for, or its state. */
  text: ReactNode;
  small?: boolean;
  disabled?: boolean;
  onClick: () => void;
}
/** Choice is one thing that the person can select. */
export const Choice = ({ id, icon, colour, name, text, small, disabled, onClick }: ChoiceProps) => (
  <button type="button" id={id} className={small ? "choice small" : "choice"} disabled={disabled} onClick={onClick}>
    <span className="badge" style={{ background: colour }} aria-hidden="true">
      {icons[icon] ? (
        <svg viewBox="0 0 24 24" aria-hidden="true">
          {icons[icon]}
        </svg>
      ) : (
        icon
      )}
    </span>
    <b>{name}</b>
    <span className="what">{text}</span>
  </button>
);

/** Marks is a list of things that happen one after the other. The first `done` ones are complete. */
export const Marks = ({ of, done, ends = [] }: { of: string[]; done: number; ends?: ReactNode[] }) => (
  <ol className="marks">
    {of.map((text, i) => (
      <li key={text} className={i < done ? "ok" : i === done ? "now" : ""}>
        {i < done ? <Tick /> : <span className={i === done ? "spin" : "dot"} aria-hidden="true" />}
        <span>
          {text}
          {i < done && <span className="unseen">: done</span>}
        </span>
        <em>{ends[i]}</em>
      </li>
    ))}
  </ol>
);

/** Lamps shows the checks of this computer. */
export function Lamps() {
  const { d } = useFlow();
  const on = lampsOf(d);
  const bad = badLamp(d);
  return (
    <ul className="lamps" aria-label="Checks of this computer">
      {checkNames.map((name, i) => (
        <li key={name} className={i === bad ? "bad" : on[i] ? "on" : ""}>
          {name}
          <span className="unseen">{i === bad ? ": failed" : on[i] ? ": good" : ": not checked yet"}</span>
        </li>
      ))}
    </ul>
  );
}

interface PasteFieldProps {
  /** The ID of the action. The field has the ID `${id}-in`. */
  id: string;
  label: string;
  help?: ReactNode;
  secret?: boolean;
  placeholder?: string;
  /** An error from before, for example of a check that ended. */
  error?: string;
  /** Sends the value. It does the action id. */
  onSend: (value: string) => void;
}
/**
 * PasteField is the one field of a screen. A paste continues by itself. A person who types
 * uses the button or Enter.
 */
export function PasteField({ id, label, help, secret, placeholder, error, onSend }: PasteFieldProps) {
  const [text, setText] = useState("");
  const pasted = useRef(false);
  const busy = useBusy(id);
  const refused = useError(id) || error;
  const field = `${id}-in`;
  const send = (value: string) => {
    if (!value.trim()) return say("Put the value in the field first.");
    setText("");
    onSend(value.trim());
  };
  return (
    <form
      className="paste"
      noValidate
      onSubmit={(ev) => {
        ev.preventDefault();
        send(text);
      }}
    >
      <label htmlFor={field}>{label}</label>
      <Field
        id={field}
        className=""
        type={secret ? "password" : "text"}
        spellCheck={false}
        autoCapitalize="off"
        placeholder={placeholder}
        disabled={busy}
        aria-invalid={refused ? true : undefined}
        aria-describedby={[refused && `${field}-error`, help && `${field}-help`].filter(Boolean).join(" ") || undefined}
        value={text}
        onPaste={() => {
          pasted.current = true;
        }}
        onText={(t) => {
          setText(t);
          if (pasted.current && t.trim().length > 7) send(t);
          pasted.current = false;
        }}
      />
      {refused && <Fault id={`${field}-error`}>{refused}</Fault>}
      {help && <Note id={`${field}-help`}>{help}</Note>}
      {text.trim() && (
        <button type="submit" id={id} className="big">
          Continue
        </button>
      )}
    </form>
  );
}

/** later does an action and goes to the next screen when it was good. */
export async function actThen(id: string, f: () => Promise<unknown>, next: () => void) {
  if (await act(id, f)) next();
}
