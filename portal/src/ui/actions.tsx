import { type ReactNode, useEffect, useEffectEvent, useRef } from "react";
import { post } from "../api/client.ts";
import { load } from "../api/query.ts";
import { act, asking, useBusy, useError } from "../lib/actions.ts";
import { useStore } from "../lib/store.ts";
import { Fault } from "./basics.tsx";

export const byID = (id: string) => document.getElementById(id);

/** ErrorLine is the error of the action id. */
export function ErrorLine({ id }: { id: string }) {
  const error = useError(id);
  return error ? <Fault>Not done: {error}</Fault> : null;
}

interface ActButtonProps {
  id: string;
  className?: string;
  disabled?: boolean;
  onClick?: () => void;
  /** The button of a form: the form does the action, so Enter in a field works too. */
  submit?: boolean;
  children: ReactNode;
}
/** ActButton is the button of the action id. It is off and says "Wait" while the action runs. */
export function ActButton({ id, className, disabled, onClick, submit, children }: ActButtonProps) {
  const busy = useBusy(id);
  return (
    <button
      type={submit ? "submit" : "button"}
      id={id}
      className={className}
      disabled={disabled || busy}
      onClick={onClick}
    >
      {busy ? "Wait" : children}
    </button>
  );
}

const postID = (path: string) => `b:${path}`;
const send = (path: string, done: string) =>
  act(postID(path), () => post(path), { done, failed: load, focus: () => byID(postID(path)) });

/** PostButton sends a request with no values. With ask, it opens a Question with the same path first. */
export function PostButton({
  path,
  done,
  ask,
  disabled,
  children,
}: {
  path: string;
  done: string;
  ask?: boolean;
  disabled?: boolean;
  children: ReactNode;
}) {
  const busy = useBusy(postID(path));
  const open = useStore(asking) === path;
  return (
    <button
      type="button"
      id={postID(path)}
      className={ask ? "danger" : undefined}
      disabled={disabled || busy}
      aria-expanded={ask ? open : undefined}
      onClick={() => (ask ? asking.set(open ? null : path) : void send(path, done))}
    >
      {busy ? "Wait" : children}
    </button>
  );
}

interface AskBoxProps {
  text: ReactNode;
  label: string;
  yes: string;
  /** The IDs of the two buttons. */
  sureID?: string;
  keepID?: string;
  onYes: () => void;
  onKeep: () => void;
}
/** AskBox is a question before an action. The button Keep has the focus, and Escape is Keep. */
export function AskBox({ text, label, yes, sureID = "sure", keepID = "keep", onYes, onKeep }: AskBoxProps) {
  const keep = useRef<HTMLButtonElement>(null);
  const close = useEffectEvent(onKeep);
  useEffect(() => {
    keep.current?.focus();
    const heard = (ev: KeyboardEvent) => {
      if (ev.key === "Escape") close();
    };
    document.addEventListener("keydown", heard);
    return () => document.removeEventListener("keydown", heard);
  }, []);
  return (
    // biome-ignore lint/a11y/useSemanticElements: a fieldset has a different look and is for fields
    <div className="ask" role="group" aria-label={label}>
      <p>{text}</p>
      <button type="button" className="sure" id={sureID} onClick={onYes}>
        {yes}
      </button>
      <button type="button" id={keepID} ref={keep} onClick={onKeep}>
        Keep
      </button>
    </div>
  );
}

/** Question is the question of the PostButton with the same path. */
export function Question({ path, text, yes, done }: { path: string; text: string; yes: string; done: string }) {
  const open = useStore(asking) === path;
  // The thing that it asks about went away: the question does not come back with the next one.
  useEffect(() => () => void (asking.get() === path && asking.set(null)), [path]);
  if (!open) return null;
  return (
    <AskBox
      text={text}
      label={text}
      yes={yes}
      onYes={() => {
        asking.set(null);
        void send(path, done);
      }}
      onKeep={() => {
        asking.set(null);
        byID(postID(path))?.focus();
      }}
    />
  );
}
