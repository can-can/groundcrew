import { useCallback, useEffect, useState } from "react";
import { call, post, statusOf, textOf } from "../api/client.ts";
import type { PairPoll, PairRequest, SignInOptions } from "../api/types.ts";
import { canUsePasskey, passkeyLabel, signInWithPasskey } from "../lib/passkey.ts";
import { Icon } from "../ui/Icon.tsx";
import { CommandBox } from "../ui/output.tsx";
import { completeSignIn } from "./start.ts";

/** The broker writes the command of this installation in the page: there is no session to ask for it. */
const openCommand = () => document.getElementById("root")?.dataset.open || "sh scripts/onboard.sh portal-link";

type Mode = "loading" | "waiting" | "expired" | "refused" | "full" | "offline";

/**
 * SignIn shows a passkey button when one is registered for this host, a 6-character code
 * that an already signed-in browser permits, and the terminal command when no browser is
 * signed in.
 */
export function SignIn({ error: first }: { error: string }) {
  const [mode, setMode] = useState<Mode>("loading");
  const [code, setCode] = useState("");
  const [secret, setSecret] = useState("");
  const [passkey, setPasskey] = useState(false);
  const [passkeyBusy, setPasskeyBusy] = useState(false);
  const [notice, setNotice] = useState(first);
  const [attempt, setAttempt] = useState(0);
  const label = passkeyLabel();

  const refresh = useCallback(() => {
    setNotice("");
    setCode("");
    setSecret("");
    setMode("loading");
    setAttempt((n) => n + 1);
  }, []);

  // Load passkey availability and request a fresh 6-character pairing code.
  useEffect(() => {
    if (attempt < 0) return;
    let gone = false;
    let retryTimer = 0;
    const begin = async () => {
      try {
        const opt = await call<SignInOptions>("api/sign-in/options");
        if (gone) return;
        if (opt.open) {
          await completeSignIn();
          return;
        }
        setPasskey(!!opt.passkey && canUsePasskey());
      } catch (e) {
        if (gone) return;
        if (statusOf(e) === 0) {
          setMode("offline");
          retryTimer = window.setTimeout(() => setAttempt((n) => n + 1), 3000);
          return;
        }
      }
      try {
        const req = await post<PairRequest>("api/sign-in/request", {});
        if (gone) return;
        setCode(req.code);
        setSecret(req.secret);
        setMode("waiting");
      } catch (e) {
        if (gone) return;
        const st = statusOf(e);
        if (st === 429) {
          setMode("full");
        } else if (st === 409) {
          await completeSignIn();
        } else if (st === 0) {
          setMode("offline");
          retryTimer = window.setTimeout(() => setAttempt((n) => n + 1), 3000);
        } else {
          setNotice(textOf(e));
          setMode("expired");
        }
      }
    };
    void begin();
    return () => {
      gone = true;
      if (retryTimer) window.clearTimeout(retryTimer);
    };
  }, [attempt]);

  // Poll the broker while waiting for another browser or terminal to permit this code.
  useEffect(() => {
    if (mode !== "waiting" || !secret) return;
    let gone = false;
    const id = window.setInterval(async () => {
      try {
        const res = await post<PairPoll>("api/sign-in/poll", { secret });
        if (gone) return;
        if (res.state === "signed_in") {
          window.clearInterval(id);
          await completeSignIn();
        } else if (res.state === "refused") {
          window.clearInterval(id);
          setSecret("");
          setMode("refused");
        } else if (res.state === "expired") {
          window.clearInterval(id);
          setSecret("");
          setMode("expired");
        }
      } catch (e) {
        if (gone) return;
        if (statusOf(e) === 0) {
          window.clearInterval(id);
          setSecret("");
          setMode("offline");
          window.setTimeout(() => {
            if (!gone) setAttempt((n) => n + 1);
          }, 3000);
        }
      }
    }, 2000);
    return () => {
      gone = true;
      window.clearInterval(id);
    };
  }, [mode, secret]);

  const tryPasskey = async () => {
    if (passkeyBusy) return;
    setPasskeyBusy(true);
    setNotice("");
    try {
      await signInWithPasskey();
      await completeSignIn();
    } catch (e) {
      if (e instanceof DOMException && e.name === "NotAllowedError") {
        setNotice("Passkey sign-in was cancelled.");
      } else {
        setNotice(statusOf(e) ? textOf(e) : "Passkey sign-in failed. Try again.");
      }
    } finally {
      setPasskeyBusy(false);
    }
  };

  return (
    <main id="signin">
      <form id="signin-form" onSubmit={(ev) => ev.preventDefault()}>
        <h1>Groundcrew</h1>
        {mode === "refused" ? (
          <p id="signin-error" className="error" role="alert">
            The other browser refused this sign-in.
          </p>
        ) : notice ? (
          <p id="signin-error" className="error" role="alert">
            {notice}
          </p>
        ) : mode === "offline" ? (
          <p id="signin-error" className="error" role="alert">
            The broker does not answer.
          </p>
        ) : mode === "full" ? (
          <p id="signin-error" className="error" role="alert">
            Too many devices wait for a sign-in. Try again in 5 minutes.
          </p>
        ) : (
          <p>This browser is not signed in.</p>
        )}

        {passkey && mode !== "offline" && (
          <>
            <button
              type="button"
              id="passkey-signin"
              className="main wide"
              disabled={passkeyBusy}
              onClick={() => void tryPasskey()}
            >
              <Icon name="access" />
              {passkeyBusy ? "Waiting for passkey..." : `Sign in with ${label.button}`}
            </button>
            {mode !== "full" && (
              <p className="or">
                <span>or</span>
              </p>
            )}
          </>
        )}

        {mode === "waiting" && (
          <>
            <div>
              <p className="name">On a browser that is signed in</p>
              <p className="sub">
                Open <b>Settings, Add a device</b> and type this code:
              </p>
            </div>
            <div className="bigcode" id="signin-code">
              {code}
            </div>
            <p className="sub wait">
              <i className="spin" aria-hidden="true" />
              This page waits. The code is good for 5 minutes.
            </p>
          </>
        )}

        {mode === "loading" && (
          <p className="sub wait">
            <i className="spin" aria-hidden="true" />
            Prepares a sign-in code.
          </p>
        )}

        {mode === "expired" && (
          <>
            <p>The code is too old.</p>
            <p className="sub">A code is good for 5 minutes.</p>
            <button type="button" id="new-code" className="main wide" onClick={refresh}>
              Show a new code
            </button>
          </>
        )}

        {mode === "refused" && (
          <button type="button" id="new-code" className="main wide" onClick={refresh}>
            Show a new code
          </button>
        )}

        {mode === "full" && (
          <p className="sub">
            A passkey, <code>{openCommand()}</code> and the browsers that are signed in work as before.
          </p>
        )}

        {mode === "offline" && (
          <p className="sub">This page tries again. Look if the computer that runs Groundcrew is on.</p>
        )}

        {mode !== "offline" && (
          <details id="no-browser-help" className="signin-help">
            <summary>No browser is signed in</summary>
            <p className="sub">On the computer that runs Groundcrew, run:</p>
            <CommandBox id="copy-open" command={openCommand()} />
            <p className="sub">It opens the portal there, and it shows a code to scan.</p>
          </details>
        )}
      </form>
    </main>
  );
}
