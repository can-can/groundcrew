import { type ReactNode, useEffect, useRef, useState } from "react";
import { textOf } from "../../api/client.ts";
import { useAgents, useBroker, useConnectorCalls, useConnectors } from "../../api/queries.ts";
import { reload } from "../../api/query.ts";
import type { ConnectorCall, ConnectorSummary } from "../../api/types.ts";
import { agentsNamed, isHere, whoTexts } from "../../lib/access.ts";
import { act } from "../../lib/actions.ts";
import { ago, clock, count, day, isFar } from "../../lib/format.ts";
import { href } from "../../lib/route.ts";
import { added } from "../../lib/services.ts";
import { createStore, useStore } from "../../lib/store.ts";
import { ActButton } from "../../ui/actions.tsx";
import { Empty, Fault, Section } from "../../ui/basics.tsx";
import { Field } from "../../ui/fields.tsx";
import { Icon } from "../../ui/Icon.tsx";
import { PageHead, Seg } from "../../ui/Page.tsx";
import { AddMcp, addedNow } from "./AddMcp.tsx";
import { AgentPage, AgentsList } from "./AgentsPage.tsx";
import { levels, wayOf, ways } from "./names.ts";
import { OtherTools } from "./OtherTools.tsx";
import { OwnAgents } from "./OwnAgents.tsx";
import { ServiceLogo } from "./ServiceLogo.tsx";
import { ServicePage } from "./ServicePage.tsx";

export type ToolsPart = "tools" | "services" | "agents" | "calls";

/** ToolsPage has what agents can use: the services, and who can use each one. */
export function ToolsPage({ part, parts }: { part: ToolsPart; parts: string[] }) {
  const off = useBroker().connectors_on === false;
  if (part === "tools" && parts[0] && !off) return <ServicePage service={parts[0]} />;
  if (part === "agents" && parts.length > 1) return <AgentPage parts={parts} />;
  return off ? <NoConnector part={part} /> : <Services part={part} />;
}

function Services({ part }: { part: ToolsPart }) {
  const [adds, setAdds] = useState(false);
  const connected = useConnectors("", "connected");
  const mine = connected.data?.items.filter(added);
  const add = () => setAdds(true);
  const body: Record<ToolsPart, () => ReactNode> = {
    tools: () => <Connected services={mine} error={connected.error} onAdd={add} />,
    services: () => <AllServices onAdd={add} />,
    agents: () => <AgentsList services={mine} fault={connected.error} />,
    calls: () => <Calls />,
  };
  return (
    <>
      <PageHead title="Tools" sub="The broker keeps the keys. No sandbox gets one.">
        <button type="button" id="mcp-open" onClick={add}>
          <Icon name="plus" />
          Add an MCP server
        </button>
      </PageHead>
      <Parts now={part} connected={mine?.length} />
      {body[part]()}
      <AddMcp open={adds} onClose={() => setAdds(false)} />
    </>
  );
}

const Parts = ({ now, connected }: { now: ToolsPart; connected?: number }) => (
  <Seg
    label="Tools"
    now={now}
    of={[
      ["tools", href("tools"), `Connected${connected ? ` ${connected}` : ""}`],
      ["services", href("services"), "All services"],
      ["agents", href("agents"), "Agents"],
      ["calls", href("calls"), "Calls"],
    ]}
  />
);

/** The broker has no admin token of the connector: the owner uses the page of the connector. */
const NoConnector = ({ part }: { part: ToolsPart }) => (
  <>
    <PageHead title="Tools" />
    <Parts now={part} />
    {part === "agents" ? (
      <AgentsList />
    ) : (
      <>
        <Section title="Services">
          <Empty>
            This portal has no admin token of the connector, so it cannot show the services. Connect the accounts on the
            page of your connector.
          </Empty>
        </Section>
        <OwnAgents />
        <OtherTools />
      </>
    )}
  </>
);

const readAgain = (id: string) => void act(id, () => reload("connectors"), { after: () => {} });
const ReadFault = ({ error }: { error: Error }) => (
  <section>
    <div className="block">
      <Fault>The broker cannot read the services: {textOf(error)}</Fault>
      <div className="bar">
        <ActButton id="do:conn-list" onClick={() => readAgain("do:conn-list")}>
          Try again
        </ActButton>
      </div>
    </div>
  </section>
);

interface ConnectedProps {
  services?: ConnectorSummary[];
  error: Error | null;
  onAdd: () => void;
}
function Connected({ services, error, onAdd }: ConnectedProps) {
  const calls = useConnectorCalls(true);
  return (
    <>
      {error ? (
        <ReadFault error={error} />
      ) : (
        <section id="connected">
          {!services && <Empty>Reads the services.</Empty>}
          {services?.map((r) => (
            <ConnectedRow
              key={r.service}
              service={r}
              last={calls.data?.find((c) => c.action.startsWith(`${r.service}.`))}
            />
          ))}
          {services && !services.length && (
            <div className="block none">
              <h3>No service is connected</h3>
              <p className="sub">Connect the first one, for example your issues, your documents or your mail.</p>
              <div className="bar">
                <a className="btn main" href={href("services")}>
                  Find a service
                </a>
                <button type="button" onClick={onAdd}>
                  Add an MCP server
                </button>
              </div>
            </div>
          )}
        </section>
      )}
      <OwnAgents />
      <OtherTools />
    </>
  );
}

function ConnectedRow({ service: r, last }: { service: ConnectorSummary; last?: ConnectorCall }) {
  const s = useBroker();
  const agents = useAgents();
  const row = useRef<HTMLAnchorElement>(null);
  const isNew = useStore(addedNow) === r.service;
  useEffect(() => {
    if (!isNew) return;
    row.current?.scrollIntoView({ block: "center" });
    const timer = window.setTimeout(() => addedNow.set(""), 2000); // the time of the light on the row
    return () => window.clearTimeout(timer);
  }, [isNew]);
  return (
    <a className={isNew ? "tool new" : "tool"} ref={row} href={href("tools", r.service)} data-tool={r.service}>
      <ServiceLogo of={r} />
      <span>
        <span className="name">{r.name}</span>
        <span className="sub">{r.connected ? wayOf(r) : "Waits for your sign-in"}</span>
      </span>
      <span className="users">{agents.data && whoTexts(r.access, agents.data).map((t) => <i key={t}>{t}</i>)}</span>
      <span className={`tag ${r.level === "read" ? "" : "wait"}`}>{levels[r.level] || r.level}</span>
      <span className="last">
        <span className="mono">{last?.action || "No call yet"}</span>
        <span className="sub">{last && `${ago(last.at, s.now)}${last.refused ? ", refused" : ""}`}</span>
      </span>
      <Icon name="go" />
    </a>
  );
}

// The search stays when the person opens a service and comes back.
const search = createStore({ text: "", q: "", way: "" });

function AllServices({ onAdd }: { onAdd: () => void }) {
  const { text, q, way } = useStore(search);
  useEffect(() => {
    const timer = window.setTimeout(() => search.set((s) => ({ ...s, q: text.trim() })), 300);
    return () => window.clearTimeout(timer);
  }, [text]);
  const { data, error } = useConnectors(q, way);
  return (
    <>
      <div className="tools">
        <Field
          id="conn-q"
          type="search"
          placeholder="Search the services"
          aria-label="Search the services"
          value={text}
          onText={(t) => search.set((s) => ({ ...s, text: t }))}
        />
        <select
          id="conn-way"
          aria-label="How you connect it"
          value={way}
          onChange={(ev) => search.set((s) => ({ ...s, way: ev.target.value }))}
        >
          <option value="">Any sign-in</option>
          {Object.entries(ways).map(([id, name]) => (
            <option key={id} value={id}>
              {name}
            </option>
          ))}
        </select>
      </div>
      {error ? (
        <ReadFault error={error} />
      ) : (
        <Section title="All services" sub={data && count(data.total, "service", "services")}>
          {!data ? (
            <Empty>Reads the services.</Empty>
          ) : data.items.length ? (
            <div className="catalog">
              {data.items.map((r) => (
                <CatalogItem key={r.service} service={r} />
              ))}
            </div>
          ) : (
            <div className="block">
              <p>No service matches{q && ` “${q}”`}. If it has an MCP server, you can add that.</p>
              <div className="bar">
                <button type="button" onClick={onAdd}>
                  Add an MCP server
                </button>
              </div>
            </div>
          )}
          {data && data.total > data.items.length && (
            <Empty>
              The list shows {data.items.length} of {data.total}. Search to find a service.
            </Empty>
          )}
        </Section>
      )}
    </>
  );
}

const CatalogItem = ({ service: r }: { service: ConnectorSummary }) => (
  <div data-tool={r.service}>
    <ServiceLogo of={r} small />
    <span>
      <span className="name">{r.name}</span>
      <span className="sub">{wayOf(r)}</span>
    </span>
    <a className="btn" href={href("tools", r.service)} aria-label={`${r.connected ? "Open" : "Connect"} ${r.name}`}>
      {r.connected ? "Open" : "Connect"}
    </a>
  </div>
);

function Calls() {
  const { data, error } = useConnectorCalls(true);
  return (
    <Section title="Calls of agents" sub="Newest first. No input and no output is kept.">
      <ul className="calls">
        {data?.map((c, i) => (
          // biome-ignore lint/suspicious/noArrayIndexKey: two calls can have the same time
          <CallLine key={`${c.at}-${i}`} call={c} />
        ))}
      </ul>
      {error ? <Empty>The broker cannot read the calls: {textOf(error)}</Empty> : null}
      {data && !data.length && <Empty>No agent ran an action yet.</Empty>}
    </Section>
  );
}
function CallLine({ call: c }: { call: ConnectorCall }) {
  const { data } = useAgents();
  const { now } = useBroker();
  // The log has the ID of an agent. The list of the agents has its name and its workspace.
  const named = data ? agentsNamed(c.agent, data) : [];
  const [one] = named;
  const name = !one
    ? c.agent
    : named.length > 1 || isHere(one.group)
      ? one.agent.name
      : `${one.agent.name} in ${one.group.name}`;
  return (
    <li>
      <time dateTime={c.at}>
        {isFar(c.at, now) && <span>{day(c.at)}</span>}
        {clock(c.at)}
      </time>
      <span className="mono">{c.action}</span>
      <span>{name || "This computer"}</span>
      <span className={c.refused || c.error ? "sub error" : "sub"}>
        {c.refused ? `Refused: ${c.error}` : `${c.error || `Status ${c.status}`}, ${c.millis} ms`}
      </span>
    </li>
  );
}
