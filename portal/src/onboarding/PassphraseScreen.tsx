import { type FormEvent, useState } from "react";
import { post, textOf } from "../api/client.ts";
import { useBroker } from "../api/queries.ts";
import { reload } from "../api/query.ts";
import { VersionNote } from "../app/VersionNote.tsx";
import { inFolder } from "../lib/command.ts";
import { say } from "../lib/message.ts";
import { Fault } from "../ui/basics.tsx";
import { CommandBox } from "../ui/output.tsx";
import { World } from "./World.tsx";

const Mark = () => (
  <svg viewBox="0 0 32 32" aria-hidden="true">
    <rect width="32" height="32" rx="7" />
    <path d="M9 24 14 9M23 24 18 9" />
  </svg>
);

/**
 * PassphraseScreen lets the owner set a passphrase when the computer has no
 * secure storage (first-time setup), or when switching off a disk key from Now.
 */
export function PassphraseScreen({
  lost,
  onBack,
  onDone,
}: {
  lost: boolean;
  onBack?: () => void;
  onDone?: () => void;
}) {
  const s = useBroker();
  const lock = s.lock;
  const [pass, setPass] = useState("");
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);

  const canType = lock ? lock.can_type_secret : true;
  const setupCmd = lock?.setup_command || "groundcrew unlock --setup";

  const submit = async (ev: FormEvent) => {
    ev.preventDefault();
    setError("");
    if (pass.length < 12) {
      setError("Use 12 characters or more.");
      return;
    }
    setBusy(true);
    try {
      await post("api/unlock/passphrase/setup", { passphrase: pass });
      setPass("");
      say("Your passphrase is saved.");
      await Promise.all([reload("state"), reload("keys")]);
      onDone?.();
    } catch (e) {
      setError(textOf(e));
    } finally {
      setBusy(false);
    }
  };

  return (
    <main className="onb" id="onboarding" data-screen="passphrase-setup">
      <World />
      <div className="sheet" data-sheet="">
        <div className="top">
          <p className="brand">
            <Mark />
            Groundcrew
          </p>
          <ol className="legs off" aria-hidden="true">
            <li>Agent</li>
            <li>Repositories</li>
            <li>First task</li>
          </ol>
          <VersionNote />
          {lost && (
            <p className="lost" role="status">
              The broker does not answer. This page tries again.
            </p>
          )}
        </div>
        <div className="stage">
          <div className="screen">
            {!canType ? (
              <>
                <h1>Unlock on the computer itself</h1>
                <p>
                  This address has no encryption (http). A passphrase that you type here can be read in your network.
                </p>
                <p>
                  On the computer that runs Groundcrew, open the portal, or run this in its terminal{inFolder(setupCmd)}
                  :
                </p>
                <CommandBox id="copy-setup-http" command={setupCmd} />
              </>
            ) : (
              <>
                <h1>Choose a passphrase</h1>
                <p>
                  This computer has no secure storage. Groundcrew asks for the passphrase after each restart of the
                  computer.
                </p>
                <form className="fieldset" onSubmit={(ev) => void submit(ev)}>
                  <label htmlFor="setup-passphrase">Passphrase, 12 characters or more</label>
                  <input
                    className="field"
                    style={{ width: "100%" }}
                    id="setup-passphrase"
                    type="password"
                    autoComplete="new-password"
                    value={pass}
                    disabled={busy}
                    onChange={(ev) => {
                      ev.target.dataset.typed = "";
                      setPass(ev.target.value);
                      if (error) setError("");
                    }}
                  />
                  {error && <Fault id="setup-passphrase-error">{error}</Fault>}
                  <button type="submit" id="setup-passphrase-submit" className="main big" disabled={busy}>
                    {busy ? "Wait" : "Continue"}
                  </button>
                </form>
                <p className="note">
                  On a Mac? Run <code>{setupCmd}</code> in its terminal{inFolder(setupCmd)}. Then you need no
                  passphrase.
                </p>
              </>
            )}
          </div>
        </div>
        <div className="foot">
          {onBack ? (
            <button type="button" id="setup-passphrase-back" className="lite" onClick={onBack}>
              Back
            </button>
          ) : (
            <span />
          )}
          <span />
        </div>
      </div>
    </main>
  );
}
