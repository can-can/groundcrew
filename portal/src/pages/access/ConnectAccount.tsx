import { useEffect, useRef, useState } from "react";
import { call, enc, post, statusOf, textOf } from "../../api/client.ts";
import { useCodeAccounts } from "../../api/queries.ts";
import { reload } from "../../api/query.ts";
import type { CodeAccount } from "../../api/types.ts";
import { act, clearError, useError } from "../../lib/actions.ts";
import { accountName, checksText, isOwnerName, pushText, stateOf, tokenPage } from "../../lib/code.ts";
import { href } from "../../lib/route.ts";
import { ActButton, ErrorLine } from "../../ui/actions.tsx";
import { Empty, Fault, OutLink } from "../../ui/basics.tsx";
import { Field, FieldBox } from "../../ui/fields.tsx";
import { ofAccount } from "../tools/access.ts";
import { WhoCanUse } from "../tools/WhoCanUse.tsx";

// The form that connects an account of GitHub: a GitHub App of the owner, or a token.

const go = "do:code-app";
/** startApp goes to GitHub, which makes the app after one click of the owner. GitHub sends the browser back. */
export const startApp = (id: string, org: string, from?: "onboarding") =>
  act(id, () => post<{ url: string }>("api/code-accounts/app", { org, ...(from && { from }) }), {
    after: (r) => window.location.assign(r.url),
  });

export function ConnectAccount({ owner, onClose }: { owner: string; onClose: () => void }) {
  const [way, setWay] = useState<"app" | "token">("app");
  const [org, setOrg] = useState(owner);
  // With the owner of a repository, the page does not know if this is a person or an organization.
  const [isOrg, setIsOrg] = useState(owner ? null : false);
  const [bad, setBad] = useState("");
  const [made, setMade] = useState("");
  if (made) return <Connected id={made} onClose={onClose} />;
  const select = (organization: boolean) => {
    setBad("");
    setIsOrg(organization);
  };
  const start = () => {
    if (isOrg === null) return setBad(`Select if ${owner} is your own account or an organization.`);
    const name = isOrg ? org.trim() : "";
    if (isOrg && !isOwnerName(name)) return setBad("Give the name of the organization, as in its address on GitHub.");
    void startApp(go, name);
  };
  return (
    <div className="stack">
      {owner && (
        <p>
          The repository is of <b>{owner}</b>. Connect that account, or an account that can push there.
        </p>
      )}
      <div className="set">
        <h3>Whose repositories?</h3>
        <div className="seg">
          <button type="button" id="code-own" aria-pressed={isOrg === false} onClick={() => select(false)}>
            My own
          </button>
          <button type="button" id="code-org" aria-pressed={isOrg === true} onClick={() => select(true)}>
            An organization
          </button>
        </div>
        {isOrg === null && bad && (
          <p className="error" role="alert">
            {bad}
          </p>
        )}
        {isOrg && (
          <div className="fields">
            <FieldBox
              id="code-org-name"
              label="Name of the organization"
              placeholder="acme"
              value={org}
              error={bad}
              onText={(t) => {
                setBad("");
                setOrg(t);
              }}
            />
          </div>
        )}
      </div>
      {way === "app" ? (
        <>
          <div className="quiet">
            <p>GitHub opens. You confirm two times and select the repositories. Then this portal comes back.</p>
            <p className="sub">
              GitHub makes an app that only you own. You copy nothing, and it has no end date.
              {isOrg && " You must be an owner of the organization."}
            </p>
            <p className="sub" id="code-checks">
              {checksText}
            </p>
          </div>
          <div className="bar">
            <ActButton id={go} className="main" onClick={start}>
              Continue on GitHub
            </ActButton>
            <button type="button" className="lite" id="code-token" onClick={() => setWay("token")}>
              Use a token
            </button>
          </div>
          <ErrorLine id={go} />
        </>
      ) : (
        <TokenForm
          path="api/code-accounts/token"
          owner={isOrg && isOwnerName(org.trim()) ? org.trim() : ""}
          onGood={(r) => setMade(r?.id || "")}
          onOther={() => setWay("app")}
        />
      )}
    </div>
  );
}

interface TokenFormProps {
  path: string;
  owner: string;
  onGood: (answer: { id: string } | null) => void;
  /** Goes back to the GitHub App. */
  onOther?: () => void;
}
/**
 * TokenForm sends a token. The broker tries it first: a token that can only read is not
 * saved. The form keeps such a token until it closes, because the owner can change its
 * permissions on GitHub and check the same token again.
 */
export function TokenForm({ path, owner, onGood, onOther }: TokenFormProps) {
  const [token, setToken] = useState("");
  const [cannot, setCannot] = useState("");
  const id = "do:code-token";
  const error = useError(id);
  const send = (read_only = false) =>
    void act(
      id,
      async () => {
        if (!token.trim()) throw new Error("Paste the token first.");
        try {
          return await post<{ id: string } | null>(path, { token: token.trim(), read_only });
        } catch (e) {
          if (statusOf(e) === 422) setCannot(textOf(e));
          else if (statusOf(e) === 400) {
            // GitHub refused it. With no answer of GitHub, the token stays here for a second try.
            setCannot("");
            setToken("");
          }
          throw e;
        }
      },
      {
        done: "The account is connected.",
        after: async (r) => {
          setToken("");
          await Promise.all([reload("code-accounts"), reload("keys"), reload("state")]);
          onGood(r);
        },
        focus: () => document.getElementById(cannot ? id : "code-token-in"),
      },
    );
  if (cannot)
    return (
      <div className="stack">
        <div className="nobody" role="alert">
          <b>{cannot}</b>
          <p>
            On GitHub, open the token and set Contents and Pull requests to “Read and write”. Then check it again.
            Groundcrew did not save this token.
          </p>
        </div>
        <div className="bar">
          <ActButton id={id} className="main" onClick={() => send()}>
            Check again
          </ActButton>
          <button
            type="button"
            id="code-other-token"
            onClick={() => {
              setCannot("");
              setToken("");
              clearError(id);
            }}
          >
            Use a different token
          </button>
          <ActButton id="code-read-only" className="lite" onClick={() => send(true)}>
            Connect it, to read only
          </ActButton>
        </div>
        {error && error !== cannot && <ErrorLine id={id} />}
      </div>
    );
  return (
    <form
      className="stack"
      noValidate
      onSubmit={(ev) => {
        ev.preventDefault();
        send();
      }}
    >
      <div className="quiet">
        <p>1. Make a token on GitHub. The permissions are selected already. You select the repositories.</p>
        <div className="bar">
          <OutLink id="code-token-page" className="btn" href={tokenPage(owner)}>
            Open GitHub to make a token
          </OutLink>
        </div>
        <p className="sub" id="code-token-checks">
          To show the agents the results of GitHub Actions in private repositories, also set Actions and Commit statuses
          to “Read-only”.
        </p>
      </div>
      <div className="set">
        <label htmlFor="code-token-in">2. Paste it here</label>
        <Field
          id="code-token-in"
          type="password"
          spellCheck={false}
          aria-describedby="code-token-help"
          value={token}
          onText={setToken}
        />
        <p className="sub" id="code-token-help">
          The broker checks that it can push before it saves it. No page shows it again.
        </p>
      </div>
      <div className="bar">
        <ActButton id={id} className="main" submit>
          Check and connect
        </ActButton>
        {onOther && (
          <button type="button" className="lite" id="code-app" onClick={onOther}>
            Use the GitHub App
          </button>
        )}
      </div>
      <ErrorLine id={id} />
    </form>
  );
}

/** Connected shows what the new account can do, and asks who can use it. */
function Connected({ id, onClose }: { id: string; onClose: () => void }) {
  const { data } = useCodeAccounts();
  const first = useRef<HTMLParagraphElement>(null);
  const a = data?.accounts.find((x) => x.id === id);
  const there = !!a;
  useEffect(() => {
    if (there && document.activeElement === document.body) first.current?.focus();
  }, [there]);
  if (!a) return <Empty>Reads the account.</Empty>;
  const [kind, word] = stateOf(a);
  return (
    <div className="stack">
      <p role="status" tabIndex={-1} ref={first}>
        <b>{accountName(a)} is connected.</b> <span className={`tag ${kind}`}>{word}</span>
      </p>
      <div className="unload">
        {a.repos.map((r) => (
          <div key={r.name}>
            <span className="grow">{r.name}</span>
            <span className={`tag ${pushText(r)[0]}`}>{pushText(r)[1]}</span>
          </div>
        ))}
      </div>
      <div className="set">
        <h3>Who can use it</h3>
        <WhoCanUse of={ofAccount(a)} />
      </div>
      <p className="sub">The next push of these agents can use this account. You do not start anything again.</p>
      <div className="bar">
        <button type="button" id="code-done" className="main" onClick={onClose}>
          Done
        </button>
      </div>
    </div>
  );
}

const at = (a: CodeAccount, end: string) => `api/code-accounts/${enc(a.id)}/${end}`;
const read = () => Promise.all([reload("code-accounts"), reload("keys"), reload("state")]);
export const checkAccount = (id: string, a: CodeAccount) =>
  act(id, () => post(at(a, "check")), { done: "GitHub answered.", after: read });
export const selectRepo = (id: string, a: CodeAccount, repo: string, on: boolean) =>
  act(id, () => post(at(a, "repo"), { repo, on }), { done: "Saved.", after: read });
export const removeAccount = (id: string, a: CodeAccount) =>
  act(id, () => call(`api/code-accounts/${enc(a.id)}`, { method: "DELETE" }), {
    done: "The account is removed.",
    after: async () => {
      await read();
      window.location.hash = href("access");
    },
    focus: () => document.getElementById(id),
  });
/** AccountFault tells why the page has no accounts. */
export const AccountFault = ({ error }: { error: Error }) => (
  <Fault className="empty error">The broker cannot read the accounts: {textOf(error)}</Fault>
);
