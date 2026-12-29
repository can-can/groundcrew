import { useState } from "react";
import { useAgents, useCodeAccounts } from "../../api/queries.ts";
import type { AgentGroup, CodeAccount } from "../../api/types.ts";
import { agentsNamed, whoTexts } from "../../lib/access.ts";
import { accountName, countText, stateOf, wayText } from "../../lib/code.ts";
import { href, replaceHash } from "../../lib/route.ts";
import { Empty, Fault, Section } from "../../ui/basics.tsx";
import { Drawer } from "../../ui/Drawer.tsx";
import { Icon } from "../../ui/Icon.tsx";
import { AccountFault, ConnectAccount } from "./ConnectAccount.tsx";

/** The mark of GitHub. */
export const GitHubMark = () => (
  <span className="logo code">
    <svg viewBox="0 0 16 16" fill="currentColor" aria-hidden="true">
      <path d="M8 0a8 8 0 0 0-2.53 15.59c.4.07.55-.17.55-.38v-1.34c-2.23.48-2.7-1.07-2.7-1.07-.36-.93-.89-1.17-.89-1.17-.73-.5.05-.49.05-.49.8.06 1.23.83 1.23.83.72 1.23 1.88.87 2.34.67.07-.52.28-.88.5-1.08-1.77-.2-3.64-.89-3.64-3.95 0-.88.31-1.59.82-2.15-.08-.2-.36-1.02.08-2.12 0 0 .67-.21 2.2.82a7.6 7.6 0 0 1 4 0c1.53-1.04 2.2-.82 2.2-.82.44 1.1.16 1.92.08 2.12.51.56.82 1.27.82 2.15 0 3.07-1.87 3.75-3.65 3.95.29.25.54.73.54 1.48v2.2c0 .21.15.46.55.38A8 8 0 0 0 8 0Z" />
    </svg>
  </span>
);

/** fileAgents gives the names of the agents that have the same token file. */
export const fileAgents = (a: CodeAccount, groups: AgentGroup[]) =>
  (a.agents || []).map((id) => {
    const x = agentsNamed(id, { groups })[0];
    return x ? `${x.agent.name} in ${x.group.name}` : id;
  });

/**
 * CodeAccounts is the list of the accounts of GitHub, with the form for a new one. asked:
 * the address opens the form, with the owner of a repository.
 */
export function CodeAccounts({ asked, owner }: { asked: boolean; owner: string }) {
  const { data, error } = useCodeAccounts();
  const [open, setOpen] = useState(asked);
  const close = () => {
    setOpen(false);
    if (asked) replaceHash(href("access"));
  };
  const agents = useAgents();
  const list = data?.accounts || [];
  const who = (a: CodeAccount) =>
    a.source === "agents"
      ? fileAgents(a, agents.data?.groups || [])
      : agents.data || a.access.all
        ? whoTexts(a.access, agents.data || { groups: [] })
        : [];
  return (
    <Section
      title="Code accounts"
      sub="Where the agents clone, push and open pull requests"
      className="codes"
      end={
        <button type="button" className="main" id="code-add" onClick={() => setOpen(true)}>
          <Icon name="plus" />
          Connect an account
        </button>
      }
    >
      {data?.problem && <Fault className="empty error">The GitHub App is not connected: {data.problem}</Fault>}
      {error && !data && <AccountFault error={error} />}
      {!data && !error && <Empty>Reads the accounts.</Empty>}
      {list.map((a) => {
        const [kind, word] = stateOf(a);
        const texts = who(a);
        return (
          <a className="tool account" key={a.id} href={href("access", a.id)} data-account={a.id}>
            <GitHubMark />
            <span>
              <span className="name">{accountName(a)}</span>
              <span className="sub">{[wayText(a), countText(a)].filter(Boolean).join(", ")}</span>
            </span>
            <span className="users">
              {texts.slice(0, 3).map((t) => (
                <i key={t}>{t}</i>
              ))}
              {texts.length > 3 && <i>{texts.length - 3} more</i>}
            </span>
            <span className={`tag ${kind}`}>{word}</span>
            <Icon name="go" />
          </a>
        );
      })}
      {data && !list.length && (
        <Empty>There is no account. Agents can read only public repositories, and they cannot push.</Empty>
      )}
      <Drawer open={open} title="Connect an account" onClose={close}>
        <ConnectAccount owner={owner} onClose={close} />
      </Drawer>
    </Section>
  );
}
