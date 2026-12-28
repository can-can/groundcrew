import { type ReactNode, useState } from "react";
import { post } from "../../api/client.ts";
import { onboardingNow, useBroker } from "../../api/queries.ts";
import { load } from "../../api/query.ts";
import type { Login } from "../../api/types.ts";
import { act } from "../../lib/actions.ts";
import { ago, date, programLabel } from "../../lib/format.ts";
import { say } from "../../lib/message.ts";
import { ActButton, PostButton } from "../../ui/actions.tsx";
import { OutLink, Tag, type TagKind } from "../../ui/basics.tsx";
import { Field } from "../../ui/fields.tsx";

/**
 * connect starts a sign-in. For Mobbin, the browser goes to the service, which sends it
 * back here. For an agent program, the browser stays here: the broker starts the sign-in
 * program, and the row shows the link and the code.
 */
export const connect = (id: string, path: string) =>
  act(id, () => post<{ url?: string } | null>(path), {
    after: (r) => (r?.url ? window.location.assign(r.url) : load()),
  });

const tags: Record<string, [TagKind, string]> = {
  ok: ["run", "OK"],
  missing: ["bad", "Missing"],
  ended: ["bad", "Ended"],
  ending: ["wait", "Ends soon"],
};

function detail(l: Login, now: string): string {
  const help = `(runbook, section ${l.help || "11"})`;
  if (l.missing)
    return `The install could not get this program. On the Docker host, run: ${onboardingNow()?.commands.update || "groundcrew update"}`;
  if (l.state === "missing")
    return `${l.error ? `${l.error}. ` : "There is no login. "}${l.can_sign_in ? "Select Connect" : `Sign in ${help}`}.`;
  if (l.kind === "token") {
    if (l.state === "ended")
      return `The token is more than one year old. ${l.can_sign_in ? "Select Connect." : `Make a new one ${help}.`}`;
    const soon = l.state === "ending" ? ` ${l.can_sign_in ? "Sign in again." : `Make a new one ${help}.`}` : "";
    return `Token of ${date(l.since || "")}. Nobody refreshes it. It ends about ${date(l.ends || "")}.${soon}`;
  }
  if (l.state === "ended")
    return `The service refused the login. ${l.can_sign_in ? "Select Connect." : `Sign in again ${help}.`}`;
  if (l.kind === "agent") return `Each sandbox refreshes its own copy. Login of ${date(l.since || "")}.`;
  if (l.error) return `Last error: ${l.error}`;
  return l.last_refresh
    ? `The program refreshed it ${ago(l.last_refresh, now)}`
    : "The program refreshes it. Not refreshed yet";
}

/** SignInSteps tells what the person does while the sign-in program runs. */
function SignInSteps({ login: l }: { login: Login }) {
  const [code, setCode] = useState("");
  if (!l.sign_in_link)
    return <div className="sub code">The sign-in program starts in a sign-in sandbox. This can take one minute.</div>;
  if (l.sign_in_paste) {
    const id = `code-${l.program}`;
    const send = () => {
      if (!code.trim()) return say("Put the code from the sign-in page in the field first.");
      void act(`send-${id}`, () => post(`api/logins/${l.program}/code`, { code: code.trim() }), {
        done: () => {
          setCode("");
          return "The code is sent. The program finishes the sign-in now.";
        },
        failed: load,
      });
    };
    return (
      <div className="sub code">
        1. <OutLink href={l.sign_in_link}>Open the sign-in page</OutLink> and sign in. 2. Copy the code that the page
        shows. 3. Put the code here:{" "}
        <Field
          id={id}
          className="codein"
          spellCheck={false}
          aria-label="Code from the sign-in page"
          value={code}
          onText={setCode}
        />{" "}
        <ActButton id={`send-${id}`} onClick={send}>
          Send code
        </ActButton>{" "}
        This row changes when the sign-in is done.
      </div>
    );
  }
  const link = <OutLink href={l.sign_in_link}>{l.sign_in_link.replace("https://", "").split("?")[0]}</OutLink>;
  if (l.sign_in_code)
    return (
      <div className="sub code">
        Open {link} and type this code: <code className="usercode">{l.sign_in_code}</code> The code is good for 15
        minutes. This row changes when the sign-in is done.
      </div>
    );
  return <div className="sub code">Open {link} and sign in.</div>;
}

/** LoginRow is the sign-in of one agent program. fin: with the tail of its plane. */
export function LoginRow({ login: l, name, fin }: { login: Login; name?: string; fin?: boolean }) {
  const s = useBroker();
  const [kind, word] = tags[l.state] || ["", l.state];
  const elsewhere = l.can_sign_in && !l.signing_in && !l.device && s.page_url !== window.location.origin;
  const again = l.state === "ok";
  const id = `login-${l.program}`;
  let tag: ReactNode = <Tag kind={kind}>{word}</Tag>;
  if (l.signing_in) tag = <Tag kind="wait">Signing in</Tag>;
  else if (l.state === "ok" && l.usage?.limited) tag = <Tag kind="bad">Limit reached</Tag>;
  return (
    <div className="row">
      <div>
        <div className="name">
          {fin && <i className="fin" />}
          {name || programLabel(l.program)}
        </div>
        <div className="sub">{detail(l, s.now)}</div>
        {l.can_sign_in && l.signing_in && <SignInSteps login={l} />}
        {l.sign_in_error && <div className="sub error">Last sign-in: {l.sign_in_error}.</div>}
        {elsewhere && <div className="sub">To sign in, open {s.page_url} on the Mac.</div>}
      </div>
      <div className="act login">
        {tag}
        {l.can_sign_in && l.signing_in && (
          <PostButton path={`api/logins/${l.program}/cancel`} done="The sign-in is cancelled.">
            Cancel
          </PostButton>
        )}
        {l.can_sign_in && !l.signing_in && !elsewhere && (
          <ActButton
            id={id}
            className={again ? "" : "main"}
            onClick={() => void connect(id, `api/logins/${l.program}/connect`)}
          >
            {again ? "Sign in again" : "Connect"}
          </ActButton>
        )}
      </div>
    </div>
  );
}
