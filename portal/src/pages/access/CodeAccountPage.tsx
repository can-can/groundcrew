import { useState } from "react";
import { useAgents, useBroker, useCodeAccounts } from "../../api/queries.ts";
import type { CodeAccount, CodeRepo } from "../../api/types.ts";
import { accountName, countText, endText, othersFor, pushText, stateOf, wayText } from "../../lib/code.ts";
import { ago } from "../../lib/format.ts";
import { href } from "../../lib/route.ts";
import { ActButton, AskBox, byID, ErrorLine } from "../../ui/actions.tsx";
import { Empty, Fault, OutLink, Section } from "../../ui/basics.tsx";
import { BackLink, PageHead } from "../../ui/Page.tsx";
import { ofAccount } from "../tools/access.ts";
import { WhoCanUse } from "../tools/WhoCanUse.tsx";
import { fileAgents, GitHubMark } from "./CodeAccounts.tsx";
import { AccountFault, checkAccount, removeAccount, selectRepo, TokenForm } from "./ConnectAccount.tsx";

const back = <BackLink to={href("access")}>Sign-ins and keys</BackLink>;

/** CodeAccountPage is the page of one account: its repositories, who can use it, and its connection. */
export function CodeAccountPage({ id }: { id: string }) {
  const { data, error } = useCodeAccounts();
  const a = data?.accounts.find((x) => x.id === id);
  if (!a)
    return (
      <>
        {back}
        <PageHead title="Code account" />
        <section>
          {error && !data ? (
            <AccountFault error={error} />
          ) : (
            <Empty>{data ? "This account is not here now." : "Reads the account."}</Empty>
          )}
        </section>
      </>
    );
  const [kind, word] = stateOf(a);
  return (
    <>
      {back}
      <PageHead title={accountName(a)} sub={[wayText(a), countText(a)].filter(Boolean).join(", ")}>
        <GitHubMark />
        <span className={`tag ${kind}`}>{word}</span>
      </PageHead>
      <div className="cols">
        <div className="stack">
          {a.state === "pending" ? <Finish account={a} /> : <Repos account={a} list={data?.accounts || []} />}
          <Who account={a} />
        </div>
        <div className="stack">
          <Connection account={a} />
        </div>
      </div>
    </>
  );
}

/** Finish is the second step of a new app: GitHub made it, and it has no repositories yet. */
const Finish = ({ account: a }: { account: CodeAccount }) => (
  <Section title="One more step">
    <div className="block">
      <p>GitHub made the app. Now select the repositories on GitHub. Then this page shows them.</p>
      <div className="bar">
        <a className="btn main" id="code-finish" href={a.app?.manage}>
          Select the repositories
        </a>
      </div>
    </div>
  </Section>
);

function Repos({ account: a, list }: { account: CodeAccount; list: CodeAccount[] }) {
  const id = `do:code-check:${a.id}`;
  return (
    <Section
      title="Repositories"
      sub="The broker asks GitHub if a push is possible. This changes nothing."
      end={
        <ActButton id={id} onClick={() => void checkAccount(id, a)}>
          Check again
        </ActButton>
      }
    >
      {a.detail && <Fault className="empty error">{a.detail}</Fault>}
      <ErrorLine id={id} />
      {a.repos.map((r) => (
        <RepoLine key={r.name} account={a} repo={r} others={othersFor(list, a, r.name)} />
      ))}
      {a.repo_count > a.repos.length && (
        <Empty>
          And {a.repo_count - a.repos.length} {a.way === "token" && a.repo_count >= 100 ? "or more" : "more"}. The
          broker asks GitHub about each one when an agent uses it.
        </Empty>
      )}
      {a.state === "ok" && a.repos_known && !a.repo_count && <Empty>GitHub gives no repository for it.</Empty>}
      {a.app && (
        <div className="block">
          <p className="sub">You select the repositories on GitHub. After a change, GitHub brings you back here.</p>
          <div className="bar">
            <OutLink id="code-manage" className="btn" href={a.app.manage}>
              Select repositories on GitHub
            </OutLink>
          </div>
        </div>
      )}
    </Section>
  );
}

/** RepoLine is one repository. When two accounts can push to it, the owner can say which one the agents use. */
function RepoLine({ account: a, repo: r, others }: { account: CodeAccount; repo: CodeRepo; others: CodeAccount[] }) {
  const id = `do:code-repo:${a.id}:${r.name}`;
  const [kind, word] = pushText(r);
  const choice = a.source !== "agents" && r.push === "yes" && (others.length > 0 || r.selected);
  return (
    <div className="line repo">
      <span className="grow">
        <span className="name">{r.name}</span>
        {choice && (
          <span className="sub">
            {r.selected
              ? "You selected this account for this repository."
              : `${others.map(accountName).join(" and ")} can push here too.`}
          </span>
        )}
        <ErrorLine id={id} />
      </span>
      {choice && (
        <ActButton id={id} onClick={() => void selectRepo(id, a, r.name, !r.selected)}>
          {r.selected ? "Do not prefer it" : "Use this account"}
          <span className="heard"> for {r.name}</span>
        </ActButton>
      )}
      <span className={`tag ${kind}`}>{word}</span>
    </div>
  );
}

function Who({ account: a }: { account: CodeAccount }) {
  const { data } = useAgents();
  if (a.source !== "agents")
    return (
      <Section title="Who can use it">
        <WhoCanUse of={ofAccount(a)} />
        <p className="footnote sub">
          The broker selects the account for each request: the one that can push to that repository.
        </p>
      </Section>
    );
  return (
    <Section title="Who can use it">
      <div className="block">
        <div className="users">
          {fileAgents(a, data?.groups || []).map((t) => (
            <i key={t}>{t}</i>
          ))}
        </div>
        <p className="sub">
          These agents have a token file in the folder <code>secrets/</code>. To select the agents here, connect the
          account in the portal. Then delete the files.
        </p>
      </div>
    </Section>
  );
}

function Connection({ account: a }: { account: CodeAccount }) {
  const { now } = useBroker();
  const [changes, setChanges] = useState(false);
  const [asks, setAsks] = useState(false);
  const gone = `do:code-remove:${a.id}`;
  const page = a.source === "page";
  return (
    <Section title="Connection">
      <div className="block">
        <div className="name">{a.app ? a.app.name : wayText(a)}</div>
        <div className="sub">
          {a.app
            ? "A GitHub App that you own. Its key is in the secret store. No sandbox gets it."
            : page
              ? "The token is in the secret store. No sandbox gets it."
              : a.source === "file"
                ? "The token is the file secrets/gh_pat."
                : `The token is in ${a.agents?.length === 1 ? "a file" : `${a.agents?.length} files`} with the name secrets/gh_pat_ and the ID of the agent.`}
        </div>
        {endText(a) && <div className="sub">{endText(a)}</div>}
        {a.added && <div className="sub">Connected {ago(a.added, now)}.</div>}
        {page && (
          <div className="bar">
            {!a.app && (
              <button type="button" id="code-change" aria-expanded={changes} onClick={() => setChanges(!changes)}>
                Replace the token
              </button>
            )}
            <ActButton id={gone} className="danger" onClick={() => setAsks(true)}>
              Remove
            </ActButton>
          </div>
        )}
        {a.source === "file" && (
          <p className="sub">To replace it, change the file, or connect the account in the portal.</p>
        )}
        {changes && page && !a.app && (
          <TokenForm
            path={`api/code-accounts/${encodeURIComponent(a.id)}/token`}
            owner=""
            onGood={() => setChanges(false)}
          />
        )}
        {asks && (
          <AskBox
            label={`Remove ${accountName(a)}?`}
            text={
              a.app
                ? `Remove ${accountName(a)}? The agents cannot push there then. The app stays on GitHub until you delete it there.`
                : `Remove ${accountName(a)}? The agents cannot push there then. The token stays good until you delete it on GitHub.`
            }
            yes="Remove"
            onYes={() => {
              setAsks(false);
              void removeAccount(gone, a);
            }}
            onKeep={() => {
              setAsks(false);
              byID(gone)?.focus();
            }}
          />
        )}
        <ErrorLine id={gone} />
        {a.app && (
          <p className="sub">
            <OutLink href={a.app.settings}>Open the app on GitHub</OutLink>
          </p>
        )}
      </div>
    </Section>
  );
}
