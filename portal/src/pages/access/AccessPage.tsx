import { useState, useSyncExternalStore } from "react";
import { post, textOf } from "../../api/client.ts";
import { useBroker, useKeys } from "../../api/queries.ts";
import { reload } from "../../api/query.ts";
import type { KeyRow, Keys } from "../../api/types.ts";
import { byEnd, endMarks, endText } from "../../lib/ends.ts";
import { count, date, programLabel } from "../../lib/format.ts";
import { href } from "../../lib/route.ts";
import { useNow } from "../../rows/labels.tsx";
import { ProgramUsage } from "../../rows/usage.tsx";
import { Empty, Fault, Lines, Section, ShortRow, Tag, type TagKind } from "../../ui/basics.tsx";
import { CommandBox } from "../../ui/output.tsx";
import { PageHead } from "../../ui/Page.tsx";
import { CodeAccountPage } from "./CodeAccountPage.tsx";
import { CodeAccounts } from "./CodeAccounts.tsx";
import { LoginRow } from "./LoginRow.tsx";

// The sign-ins of the agent programs, and each key that the owner gave to Groundcrew: who
// can use it, where it is kept, and when it ends. The broker gives no value of a key.

export function AccessPage({ parts }: { parts: string[] }) {
  const [id, owner] = parts;
  if (id && id !== "connect") return <CodeAccountPage id={id} />;
  return (
    <>
      <PageHead title="Sign-ins and keys" sub="Each agent program signs in with your own subscription." />
      <Programs />
      <CodeAccounts asked={id === "connect"} owner={owner || ""} />
      <KeyList />
    </>
  );
}

function Programs() {
  const s = useBroker();
  return (
    <Section title="Agent programs" sub="The mark in a line shows how much of the time is gone">
      <div className="programs">
        {s.logins.map((l) => (
          <div className="program" key={l.program} data-program={l.program}>
            <LoginRow login={l} name={programLabel(l.program)} fin />
            <ProgramUsage login={l} all />
          </div>
        ))}
        {!s.logins.length && <Empty>There are no programs.</Empty>}
      </div>
    </Section>
  );
}

const places: Record<KeyRow["kept"], string> = {
  store: "the secret store",
  connector: "OpenConnector",
  adapter: "its adapter",
  machine: "the machine itself",
  file: "a file in the folder secrets/",
};
const kinds: Record<KeyRow["state"], TagKind> = { ok: "", ending: "wait", ended: "bad", fault: "bad" };

function KeyList() {
  const { data: d, error } = useKeys();
  const now = useNow();
  if (!d)
    return (
      <Section title="Keys">
        {error ? (
          <Fault className="empty error">The broker cannot read the keys: {textOf(error)}</Fault>
        ) : (
          <Empty>Reads the keys.</Empty>
        )}
      </Section>
    );
  // A code account has its own row above. The line of the ends has all of them.
  const keys = byEnd(d.keys).filter((k) => !k.page.startsWith("access/"));
  return (
    <>
      <Section title="Keys" sub="Each other thing that you gave to Groundcrew, and when it ends">
        <Ends keys={d.keys} now={now} />
        {d.tools_error && <Fault className="empty error">{d.tools_error}</Fault>}
        {keys.map((k) => (
          <KeyLine key={k.id} k={k} now={now} />
        ))}
        {!keys.length && <Empty>Groundcrew has no key yet.</Empty>}
      </Section>
      <Store d={d} />
    </>
  );
}

const small = window.matchMedia("(max-width: 700px)");
const heard = (f: () => void) => {
  small.addEventListener("change", f);
  return () => small.removeEventListener("change", f);
};
/** Ends is a line from today, with a mark where each key ends. The rows below tell the same in words. */
function Ends({ keys, now }: { keys: KeyRow[]; now: string }) {
  const isSmall = useSyncExternalStore(heard, () => small.matches);
  const marks = endMarks(keys, now, isSmall ? 40 : 20);
  if (!marks.length) return null;
  return (
    <div className="ends-line" aria-hidden="true">
      {marks.map((m) => (
        <div
          key={m.id}
          className={`${m.high ? "high" : ""}${m.soon ? " soon" : ""}${m.at > 75 ? " late" : ""}`}
          style={{ left: `${m.at}%` }}
        >
          <i />
          <span>
            <b>{m.names[0]}</b>
            {m.names.length > 1 && ` and ${m.names.length - 1} more`}
            <br />
            {m.text}
          </span>
        </div>
      ))}
    </div>
  );
}

function KeyLine({ k, now }: { k: KeyRow; now: string }) {
  return (
    <div className="line keyline" id={`key-${k.id}`}>
      <div className="grow">
        <div className="name">{k.title}</div>
        <div className="sub">
          <Lines of={[`${k.who} Kept in ${places[k.kept]}.`, k.warn && <span className="warn">{k.warn}</span>]} />
        </div>
      </div>
      <Tag kind={kinds[k.state]}>{endText(k, now)}</Tag>
      {/* A sign-in has its button above. */}
      {k.page !== "access" && (
        <a className="btn" href={href(...k.page.split("/"))}>
          {/^(tools|settings\/platform)/.test(k.page) ? "Replace" : "Open"}
          <span className="heard"> {k.title}</span>
        </a>
      )}
    </div>
  );
}

/** Store is where Groundcrew keeps what the owner gave. */
function Store({ d }: { d: Keys }) {
  const s = d.store;
  const [madeCode, setMadeCode] = useState("");
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState("");

  const makeRecovery = async () => {
    setBusy(true);
    setErr("");
    try {
      const res = await post<{ code: string }>("api/unlock/recovery/make", {});
      setMadeCode(res.code);
      await Promise.all([reload("keys"), reload("state")]);
    } catch (e) {
      setErr(textOf(e));
    } finally {
      setBusy(false);
    }
  };

  const keyTagKind: TagKind =
    s.key_mode === "disk" || s.key_mode === "ephemeral" || s.key_mode === "unencrypted" ? "wait" : "run";

  return (
    <Section title="Secret store" sub="Where Groundcrew keeps what you gave" className="short">
      <ShortRow name={s.title} sub={s.error || `${s.place} It answers. ${count(s.count, "secret", "secrets")}.`}>
        <Tag kind={s.error ? "bad" : s.encrypted ? "run" : "wait"}>
          {s.error ? "No answer" : s.encrypted ? "Encrypted" : "Not encrypted"}
        </Tag>
      </ShortRow>
      {s.key_place && (
        <ShortRow name="Key of the store" sub={s.key_place}>
          <Tag kind={keyTagKind}>{s.key_tag || "Automatic"}</Tag>
        </ShortRow>
      )}
      {s.encrypted && !s.error && s.key_mode && (
        <div id="recovery-row">
          {madeCode ? (
            <div className="block stack" style={{ gap: "12px" }}>
              <div>
                <div className="name">Your recovery code</div>
                <div className="sub">
                  Groundcrew shows it one time. Keep it in your password manager, not on this computer.
                </div>
              </div>
              <CommandBox id="copy-recovery-code" command={madeCode} what="recovery code" />
              <div>
                <button
                  type="button"
                  className="main"
                  id="recovery-saved"
                  onClick={() => {
                    setMadeCode("");
                  }}
                >
                  I saved it
                </button>
              </div>
            </div>
          ) : (
            <ShortRow
              name="Recovery code"
              sub={
                <>
                  {s.has_recovery
                    ? `You have one${s.recovery_at ? `, from ${date(s.recovery_at)}` : ""}.`
                    : "You have none. With a code, you can open the store on a different computer."}
                  {err && <Fault>{err}</Fault>}
                </>
              }
            >
              {s.can_type_secret === false ? (
                <span className="sub">Open on localhost or HTTPS</span>
              ) : (
                <button type="button" id="make-recovery" disabled={busy} onClick={() => void makeRecovery()}>
                  {busy ? "Wait" : s.has_recovery ? "Make a new code" : "Make a code"}
                </button>
              )}
            </ShortRow>
          )}
        </div>
      )}
      {d.hand_files.length > 0 && (
        <ShortRow
          name={d.hand_files.length === 1 ? "A file that you can delete" : "Files that you can delete"}
          sub={
            <>
              The secret store has what is in the folder <code>secrets/</code> in:{" "}
              <code>{d.hand_files.join(", ")}</code>
            </>
          }
        />
      )}
    </Section>
  );
}
