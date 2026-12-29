import { useState } from "react";
import { textOf } from "../../api/client.ts";
import { useBroker, useConnector } from "../../api/queries.ts";
import { reload } from "../../api/query.ts";
import type { ConnectorAuth, ConnectorDetail as Detail } from "../../api/types.ts";
import { act, useBusy } from "../../lib/actions.ts";
import { ago, count } from "../../lib/format.ts";
import { href } from "../../lib/route.ts";
import { ActButton, AskBox, byID, ErrorLine } from "../../ui/actions.tsx";
import { Empty, Fault, OutLink, Section } from "../../ui/basics.tsx";
import { BackLink, PageHead } from "../../ui/Page.tsx";
import { ofService } from "./access.ts";
import { deleteServer, disconnect, readTools, setLevel, signInAt } from "./connect.ts";
import { AccountForm, KeyForm, OAuthForm } from "./forms.tsx";
import { operations, wayOf } from "./names.ts";
import { ServiceLogo } from "./ServiceLogo.tsx";
import { WhoCanUse } from "./WhoCanUse.tsx";

/** NotRead tells why the page has no new data of a service. */
export function NotRead({ service, error }: { service: string; error: Error }) {
  const id = "do:conn-read";
  return (
    <div className="block">
      <Fault>The broker cannot read this service: {textOf(error)}</Fault>
      <div className="bar">
        <ActButton id={id} onClick={() => void act(id, () => reload("connector", service), { after: () => {} })}>
          Try again
        </ActButton>
      </div>
    </div>
  );
}

const back = <BackLink to={href("tools")}>Tools</BackLink>;

/** ServicePage is the page of one service: who can use it, what they can do, and its account. */
export function ServicePage({ service }: { service: string }) {
  const { data: d, error } = useConnector(service);
  const [changes, setChanges] = useState(false);
  // An old answer is better than none: a form on the page keeps its text.
  if (!d)
    return (
      <>
        {back}
        <PageHead title={service} />
        <section>{error ? <NotRead service={service} error={error} /> : <Empty>Reads the service.</Empty>}</section>
      </>
    );
  const ready = d.way === "ready";
  const on = d.connected || ready;
  return (
    <>
      {back}
      <PageHead title={d.name} sub={d.mcp ? d.mcp.url : d.categories?.join(", ")}>
        <ServiceLogo of={d} />
        <span className={`tag ${on ? "run" : ""}`}>{!on ? "Not connected" : ready ? "Ready" : "Connected"}</span>
      </PageHead>
      {error && (
        <section>
          <NotRead service={service} error={error} />
        </section>
      )}
      {on ? (
        <div className="cols">
          <div className="stack">
            {changes && <ConnectForms service={d} />}
            <Section title="Who can use it">
              <WhoCanUse of={ofService(d)} />
              <p className="footnote sub">
                The broker checks the agent of each call. An agent does not see a service that it cannot use.
              </p>
            </Section>
            <ToolList service={d} />
          </div>
          <div className="stack">
            <Level service={d} />
            <Account service={d} changes={changes} onChange={() => setChanges(!changes)} />
          </div>
        </div>
      ) : (
        <div className="stack">
          <ConnectForms service={d} />
          {!!d.action_list?.length && <ToolList service={d} />}
          {d.mcp && <Account service={d} changes />}
        </div>
      )}
    </>
  );
}

function ConnectForms({ service: d }: { service: Detail }) {
  const auth = d.auth || [];
  const key = auth.find((a) => a.type === "api_key");
  const accounts = auth.map((a, i): [ConnectorAuth, number] => [a, i]).filter(([a]) => a.type === "custom_credential");
  // The connector makes the OAuth app for an MCP server, so there is only the sign-in.
  const signIn = d.mcp && d.oauth?.configured;
  return (
    <Section title={d.connected ? "Change the account" : "Connect"} sub={d.connected ? "" : wayOf(d)}>
      <div className="blocks" id="connect">
        {key && <KeyForm service={d} auth={key} />}
        {accounts.map(([a, i]) => (
          <AccountForm key={i} service={d} auth={a} id={`conn-cred:${d.service}:${i}`} />
        ))}
        {signIn ? <SignIn service={d} /> : d.oauth && <OAuthForm service={d} oauth={d.oauth} />}
        {!key && !accounts.length && !d.oauth && (
          <div className="block">
            <h3>The portal cannot connect this service</h3>
            <p className="sub">The service gives no sign-in form that the portal knows.</p>
          </div>
        )}
      </div>
    </Section>
  );
}

function SignIn({ service: d }: { service: Detail }) {
  const go = `do:oauth:${d.service}`;
  return (
    <div className="block">
      <p>The sign-in page of {d.name} opens in this window. After that, this page comes back.</p>
      <div className="bar">
        <ActButton id={go} className="main" onClick={() => void signInAt(go, d)}>
          {d.connected ? "Sign in again" : `Sign in at ${d.name}`}
        </ActButton>
      </div>
      <ErrorLine id={go} />
    </div>
  );
}

const shown = 80;
function ToolList({ service: d }: { service: Detail }) {
  const { now } = useBroker();
  const list = d.action_list || [];
  const again = `do:sync:${d.service}`;
  const read = d.mcp?.read_at;
  return (
    <Section
      title={`Tools of ${d.name}`}
      sub={
        read
          ? `Read ${ago(read, now)}`
          : `${d.actions} in all${list.length > shown ? `, the first ${shown} are here` : ""}`
      }
      end={
        d.mcp && (
          <ActButton id={again} onClick={() => void readTools(again, d)}>
            Read again
          </ActButton>
        )
      }
    >
      <div>
        <ErrorLine id={again} />
        {d.mcp?.fault && <p className="empty error">The connector could not read the tools the last time.</p>}
        {list.slice(0, shown).map((a) => {
          const [kind, word] = operations[a.operationType || ""] || ["", "Not known"];
          return (
            <div className="line" key={a.id || a.name}>
              <span className="grow">
                <span className="mono">{a.name}</span>
                {a.description && <span className="sub two">{a.description}</span>}
              </span>
              <span className={`tag ${kind}`}>{word}</span>
            </div>
          );
        })}
        {!list.length && <Empty>This service has no tools.</Empty>}
      </div>
    </Section>
  );
}

const choices = [
  ["read", "Read only", "Agents look up data."],
  ["write", "Read and write", "Agents also make and change data."],
  ["all", "All, also delete", "Agents can use each tool."],
] as const;

/** notMarked tells if an MCP server does not say what its tools do: the broker then takes the worst. */
export const notMarked = (d: Pick<Detail, "mcp" | "action_list">) =>
  !!d.mcp && !!d.action_list?.length && d.action_list.every((a) => a.operationType === "destructive");

function Level({ service: d }: { service: Detail }) {
  const id = `do:conn-level:${d.service}`;
  const busy = useBusy(id);
  return (
    <Section title="What agents can do">
      <fieldset className="levelset" disabled={busy}>
        <legend className="heard">What agents can do</legend>
        {choices.map(([level, name, text]) => (
          <button
            type="button"
            key={level}
            id={`conn-level:${d.service}:${level}`}
            aria-pressed={d.level === level}
            onClick={() => d.level !== level && void setLevel(id, d, level)}
          >
            <b>{name}</b>
            <span className="sub">{text}</span>
          </button>
        ))}
      </fieldset>
      {notMarked(d) && d.level !== "all" && (
        <p className="footnote nobody" id="not-marked">
          <b>Agents can use no tool yet.</b> {d.name} does not say which of its tools only read, so the broker takes
          them all as tools that delete. To use them, select “All, also delete”.
        </p>
      )}
      <ErrorLine id={id} />
    </Section>
  );
}

function Account({ service: d, changes, onChange }: { service: Detail; changes: boolean; onChange?: () => void }) {
  const [asks, setAsks] = useState(false);
  const off = `do:off:${d.service}`;
  const gone = `do:del:${d.service}`;
  const text = d.mcp ? { none: "Open to all, no key", key: "A key", oauth: "A sign-in" }[d.mcp.auth] : wayOf(d);
  if (d.way === "ready" && !d.mcp)
    return (
      <Section title="Account">
        <Empty>This service needs no account.{d.homepage && <Home d={d} />}</Empty>
      </Section>
    );
  return (
    <Section title="Account">
      <div className="block">
        <div className="name">{d.connected ? d.account || "Connected" : "Not connected"}</div>
        <div className="sub">{text}</div>
        <div className="bar">
          {onChange && d.way !== "ready" && (
            <button type="button" id="conn-change" aria-expanded={changes} onClick={onChange}>
              {d.way === "key" ? "Replace the key" : "Sign in again"}
            </button>
          )}
          {d.connected && !d.mcp && (
            <ActButton id={off} className="danger" onClick={() => void disconnect(off, d)}>
              Disconnect
            </ActButton>
          )}
          {d.mcp && (
            <ActButton id={gone} className="danger" onClick={() => setAsks(true)}>
              Delete
            </ActButton>
          )}
        </div>
        {asks && (
          <AskBox
            label={`Delete ${d.name}?`}
            text={`Delete ${d.name}? Its key and its list of agents go too (${count(d.actions, "tool", "tools")}).`}
            yes="Delete"
            onYes={() => {
              setAsks(false);
              void deleteServer(gone, d);
            }}
            onKeep={() => {
              setAsks(false);
              byID(gone)?.focus();
            }}
          />
        )}
        <ErrorLine id={off} />
        <ErrorLine id={gone} />
      </div>
    </Section>
  );
}
const Home = ({ d }: { d: Detail }) => (
  <>
    {" "}
    <OutLink href={d.homepage || ""}>Open its page</OutLink>
  </>
);
