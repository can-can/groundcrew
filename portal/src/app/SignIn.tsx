import { useEffect, useRef, useState } from "react";
import { terminalText } from "../cards/Adapter.tsx";
import { CommandBox } from "../ui/output.tsx";
import { signIn } from "./start.ts";

/** The broker writes the command of this installation in the page: there is no session to ask for it. */
const openCommand = () => document.getElementById("root")?.dataset.open || "sh scripts/onboard.sh portal-link";

/**
 * SignIn shows first the command that makes a one-time link: a link signs this browser in,
 * and the owner can end its session in Settings. The field for the owner key is the second
 * way. The browser of a person who used the link of the installation does not see this page.
 */
export function SignIn({ error: first }: { error: string }) {
  const field = useRef<HTMLInputElement>(null);
  const [error, setError] = useState(first);
  useEffect(() => field.current?.focus(), []);
  const send = async () => {
    setError("");
    setError(await signIn(field.current?.value || ""));
  };
  return (
    <main id="signin">
      <form
        id="signin-form"
        onSubmit={(ev) => {
          ev.preventDefault();
          void send();
        }}
      >
        <h1>Groundcrew</h1>
        <p id="link-help">This browser is not signed in. {terminalText(openCommand())}</p>
        <CommandBox id="copy-open" command={openCommand()} />
        <p className="sub">Open the link that it prints. A link works one time, for 30 minutes.</p>
        <label htmlFor="key">Or the owner key</label>
        <input
          id="key"
          ref={field}
          type="password"
          autoComplete="current-password"
          required
          aria-describedby="key-help key-error"
        />
        <p id="key-help" className="sub">
          The key is in the file <code>secrets/broker_admin_key</code> of the Groundcrew folder.
        </p>
        <p id="key-error" className="error" role="alert">
          {error}
        </p>
        <button className="main" type="submit">
          Sign in
        </button>
      </form>
    </main>
  );
}
