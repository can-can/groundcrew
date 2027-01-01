import { type FormEvent, useEffect, useState } from "react";
import { ApiError, post, textOf } from "../../api/client.ts";
import { useBroker } from "../../api/queries.ts";
import { reload } from "../../api/query.ts";
import type { LockState, LockWait } from "../../api/types.ts";
import { inFolder } from "../../lib/command.ts";
import { count } from "../../lib/format.ts";
import { say } from "../../lib/message.ts";
import { Fault, Section, ShortRow, Tag } from "../../ui/basics.tsx";
import { Icon } from "../../ui/Icon.tsx";
import { CommandBox } from "../../ui/output.tsx";
import { PageHead } from "../../ui/Page.tsx";

type SubView = "auto" | "code" | "lost";

function elapsedSeconds(since: string | undefined, now: string): number {
  if (!since) return 0;
  return Math.max(0, Math.round((+new Date(now) - +new Date(since)) / 1000));
}

function waitLabel(w: LockWait): { title: string; sub: string } {
  const title = w.label.title || w.label.issue || (w.label.task ? `Task ${w.label.task}` : "Queued task");
  const sub = [w.label.agent, w.label.issue].filter(Boolean).join(", ") || w.program || "";
  return { title, sub };
}

function LockHead({ kind, title, sub }: { kind: "wait" | "bad" | "ok"; title: string; sub: string }) {
  return (
    <div className="line">
      <span className={`mark ${kind}`}>
        <Icon name="lock" />
      </span>
      <div className="grow">
        <div className="name">{title}</div>
        <div className="sub">{sub}</div>
      </div>
    </div>
  );
}

/**
 * LockedPage is shown while the secret store is locked after a restart.
 * Tasks queue in Waits rather than failing.
 */
export function LockedPage() {
  const s = useBroker();
  const lock = s.lock as LockState;
  const [view, setView] = useState<SubView>("auto");
  const [pass, setPass] = useState("");
  const [code, setCode] = useState("");
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);
  const [confirmEmpty, setConfirmEmpty] = useState(false);
  const [cooldown, setCooldown] = useState(() => lock.retry_after_seconds || 0);

  // Sync cooldown upward if the broker reports a longer lockout window.
  useEffect(() => {
    if (lock.retry_after_seconds && lock.retry_after_seconds > cooldown) {
      setCooldown(lock.retry_after_seconds);
    }
  }, [lock.retry_after_seconds, cooldown]);

  const cooling = cooldown > 0;
  useEffect(() => {
    if (!cooling) return;
    const id = window.setInterval(() => {
      setCooldown((c) => {
        if (c <= 1) {
          setError("");
          return 0;
        }
        return c - 1;
      });
    }, 1000);
    return () => window.clearInterval(id);
  }, [cooling]);

  const cmd = lock.command || "groundcrew unlock";
  const isMac = lock.mode === "mac_keychain" || (lock.mode !== "linux_tpm" && lock.mode !== "passphrase");
  const hostWord = isMac ? "this Mac" : "this computer";

  const switchView = (next: SubView) => {
    setView(next);
    setError("");
    setConfirmEmpty(false);
  };

  const submitPassphrase = async (ev: FormEvent) => {
    ev.preventDefault();
    if (cooldown > 0 || busy) return;
    setError("");
    setBusy(true);
    try {
      await post("api/unlock/passphrase", { passphrase: pass });
      setPass("");
      say("Groundcrew is unlocked. The waiting tasks continue.");
      await Promise.all([reload("state"), reload("keys")]);
    } catch (e) {
      setPass("");
      if (e instanceof ApiError && e.status === 429) {
        const sec = Number(e.data?.retry_after_seconds) || 60;
        setCooldown(sec);
      }
      setError(textOf(e));
    } finally {
      setBusy(false);
    }
  };

  const submitRecovery = async (ev: FormEvent) => {
    ev.preventDefault();
    if (busy) return;
    setError("");
    if (code.replace(/[^A-Za-z0-9]/g, "").length < 26) {
      setError("This code is not complete. It has 26 characters.");
      return;
    }
    setBusy(true);
    try {
      await post("api/unlock/recovery", { code });
      setCode("");
      say("Groundcrew is unlocked. The waiting tasks continue.");
      await Promise.all([reload("state"), reload("keys")]);
    } catch (e) {
      setError(textOf(e));
    } finally {
      setBusy(false);
    }
  };

  const emptyStore = async () => {
    if (!confirmEmpty) {
      setConfirmEmpty(true);
      return;
    }
    setBusy(true);
    setError("");
    try {
      await post("api/unlock/empty", { confirm: true });
      say("The secret store is empty. Connect your programs again.");
      await Promise.all([reload("state"), reload("keys")]);
    } catch (e) {
      setError(textOf(e));
    } finally {
      setBusy(false);
    }
  };

  const cooldownText =
    cooldown > 0 ? `Too many wrong tries. Try again in ${cooldown === 1 ? "1 second" : `${cooldown} seconds`}.` : error;

  const renderCard = () => {
    // Recovery or empty-store sub-views require a secure channel.
    if ((view === "code" || view === "lost") && !lock.can_type_secret) {
      return (
        <>
          <LockHead
            kind="wait"
            title="Unlock on the computer itself"
            sub="This address has no encryption (http). A passphrase or recovery code that you type here can be read in your network."
          />
          <div className="block stack" style={{ gap: "12px" }}>
            <p>On the computer that runs Groundcrew, open the portal, or run this in its terminal{inFolder(cmd)}:</p>
            <CommandBox id="copy-unlock-http" command={`${cmd} --recovery`} />
            <div>
              <button type="button" className="lite" onClick={() => switchView("auto")}>
                Back
              </button>
            </div>
          </div>
        </>
      );
    }

    if (view === "code") {
      return (
        <>
          <LockHead
            kind="wait"
            title="Type your recovery code"
            sub="Use it on a new computer, or when the key is lost."
          />
          <form className="block stack" style={{ gap: "12px" }} onSubmit={(ev) => void submitRecovery(ev)}>
            <div className="set">
              <label htmlFor="unlock-recovery">Recovery code</label>
              <input
                className="field mono"
                id="unlock-recovery"
                autoComplete="off"
                spellCheck={false}
                placeholder="XXXX-XXXX-XXXX-XXXX-XXXX-XXXX-XX"
                value={code}
                disabled={busy}
                onChange={(ev) => {
                  ev.target.dataset.typed = "";
                  setCode(ev.target.value);
                  if (error) setError("");
                }}
              />
            </div>
            {error && <Fault id="recovery-error">{error}</Fault>}
            <div className="bar" style={{ padding: 0 }}>
              <button className="main" type="submit" id="recovery-submit" disabled={busy}>
                {busy ? "Wait" : "Unlock"}
              </button>
              <button type="button" className="lite" id="no-recovery" onClick={() => switchView("lost")}>
                I have no code
              </button>
              <button type="button" className="lite" id="recovery-back" onClick={() => switchView("auto")}>
                Back
              </button>
            </div>
          </form>
        </>
      );
    }

    if (view === "lost") {
      return (
        <>
          <LockHead
            kind="bad"
            title="Start with an empty secret store"
            sub="The old secrets cannot be opened without the key."
          />
          <ShortRow name="You connect again" sub="Agent programs, code accounts, tools, task platforms, other machines">
            <Tag kind="bad">Goes away</Tag>
          </ShortRow>
          <ShortRow name="Your work" sub="Tasks, work folders, settings, artifacts">
            <Tag kind="run">Stays</Tag>
          </ShortRow>
          <div className="block stack" style={{ gap: "10px" }}>
            {error && <Fault id="empty-error">{error}</Fault>}
            <div className="bar" style={{ padding: 0 }}>
              <button
                type="button"
                id="empty-store"
                className={confirmEmpty ? "sure" : "danger"}
                disabled={busy}
                onClick={() => void emptyStore()}
              >
                {busy ? "Wait" : confirmEmpty ? "Yes, empty it" : "Empty the secret store"}
              </button>
              <button type="button" className="lite" id="empty-back" onClick={() => switchView("code")}>
                Back
              </button>
            </div>
          </div>
        </>
      );
    }

    // Passphrase mode.
    if (lock.mode === "passphrase") {
      if (!lock.can_type_secret) {
        return (
          <>
            <LockHead
              kind="wait"
              title="Unlock on the computer itself"
              sub="This address has no encryption (http). A passphrase that you type here can be read in your network."
            />
            <div className="block stack" style={{ gap: "12px" }}>
              <p>On the computer that runs Groundcrew, open the portal, or run this in its terminal{inFolder(cmd)}:</p>
              <CommandBox id="copy-unlock-http" command={cmd} />
            </div>
          </>
        );
      }
      return (
        <>
          <LockHead
            kind="wait"
            title="Type your passphrase"
            sub="This computer has no secure storage, so Groundcrew asks after each restart of the computer."
          />
          <form className="block stack" style={{ gap: "12px" }} onSubmit={(ev) => void submitPassphrase(ev)}>
            <div className="set">
              <label htmlFor="unlock-passphrase">Passphrase</label>
              <input
                className="field"
                id="unlock-passphrase"
                type="password"
                autoComplete="current-password"
                value={pass}
                disabled={busy || cooldown > 0}
                onChange={(ev) => {
                  ev.target.dataset.typed = "";
                  setPass(ev.target.value);
                  if (error && cooldown <= 0) setError("");
                }}
              />
            </div>
            {cooldownText && <Fault id="unlock-error">{cooldownText}</Fault>}
            <div className="bar" style={{ padding: 0 }}>
              <button className="main" type="submit" id="unlock-submit" disabled={busy || cooldown > 0}>
                {busy ? "Wait" : "Unlock"}
              </button>
              <button type="button" className="lite" id="use-recovery" onClick={() => switchView("code")}>
                Use a recovery code
              </button>
            </div>
          </form>
        </>
      );
    }

    // Host-managed mode (Mac Keychain or Linux TPM): timed out or host reported an error.
    if (lock.timed_out || lock.host_error) {
      let title = isMac ? "This Mac did not give the key" : "This computer did not give the key";
      let sub = isMac
        ? "Groundcrew asked for 1 minute. The keychain refused, or the unlock service does not run."
        : "Groundcrew asked for 1 minute. The TPM refused, or the unlock service does not run.";
      if (lock.host_error === "keychain_refused") {
        title = "The keychain refused";
        sub =
          "The keychain of this Mac is locked or refused access. The unlock service tries again every 30 seconds without popping up a dialog.";
      } else if (lock.host_error === "keychain_missing") {
        title = "The key is not in the keychain";
        sub = "The keychain entry was deleted or is on a different computer.";
      } else if (lock.host_error === "tpm_failed") {
        title = "The TPM did not give the key";
        sub = "The TPM could not decrypt the key file. The unlock service tries again every 30 seconds.";
      }
      return (
        <>
          <LockHead kind="bad" title={title} sub={sub} />
          <div className="block stack" style={{ gap: "12px" }}>
            <p>
              Sign in on the {isMac ? "Mac" : "computer"} that runs Groundcrew. Then run this in its terminal
              {inFolder(cmd)}:
            </p>
            <CommandBox id="copy-unlock" command={cmd} />
            <div style={{ marginLeft: "-8px" }}>
              <button type="button" className="lite" id="use-recovery" onClick={() => switchView("code")}>
                Use a recovery code
              </button>
            </div>
          </div>
        </>
      );
    }

    // Host-managed mode: waiting normally (< 60s).
    const sec = elapsedSeconds(lock.since, s.now);
    const agoText = sec < 60 ? count(sec, "second", "seconds") : `${Math.floor(sec / 60)} min`;
    return (
      <>
        <LockHead
          kind="wait"
          title={`Waits for the key from ${hostWord}`}
          sub={`Groundcrew started ${agoText} ago. This takes a few seconds. You do not need to do anything.`}
        />
        <div className="block">
          <p className="sub wait">
            <i className="spin" /> It opens by itself.
          </p>
        </div>
      </>
    );
  };

  return (
    <>
      <PageHead
        title="Groundcrew is locked"
        sub="After a restart, your secrets are locked. Tasks wait and do not fail."
      />
      <section className="short" id="lock-card">
        {renderCard()}
      </section>
      {lock.waits.length > 0 && (
        <Section title="Tasks" sub={String(lock.waits.length)} className="short">
          {lock.waits.map((w) => {
            const { title, sub } = waitLabel(w);
            return (
              <ShortRow key={w.key_id} name={title} sub={sub}>
                <Tag kind="wait">Waits</Tag>
              </ShortRow>
            );
          })}
        </Section>
      )}
    </>
  );
}
