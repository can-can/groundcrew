import { textOf } from "../../api/client.ts";
import { useAgents, useConnectors } from "../../api/queries.ts";
import type { Agent, AgentGroup, ConnectorSummary } from "../../api/types.ts";
import { agentAt, canUse, isHere, isOwn, singleAgent, wholeGroup, withAgent } from "../../lib/access.ts";
import { count } from "../../lib/format.ts";
import { href } from "../../lib/route.ts";
import { added } from "../../lib/services.ts";
import { ErrorLine } from "../../ui/actions.tsx";
import { Empty, Section } from "../../ui/basics.tsx";
import { Icon } from "../../ui/Icon.tsx";
import { BackLink, PageHead } from "../../ui/Page.tsx";
import { accessID, ofService, setAccess } from "./access.ts";
import { levels, skillTexts } from "./names.ts";
import { OwnAgentRights } from "./OwnAgents.tsx";
import { ServiceLogo } from "./ServiceLogo.tsx";
import { groupText } from "./WhoCanUse.tsx";

export const agentHref = (g: Pick<AgentGroup, "platform" | "scope">, a: Pick<Agent, "agent">) =>
  href("agents", g.platform, g.scope, a.agent);

/** AgentsList has all agents that the broker knows, with the services and the skills of each one. */
export function AgentsList({ services = [], fault }: { services?: ConnectorSummary[]; fault?: Error | null }) {
  const { data, error } = useAgents();
  if (!data)
    return (
      <section>
        <Empty>{error ? `The broker cannot read the agents: ${textOf(error)}` : "Reads the agents."}</Empty>
      </section>
    );
  return (
    <>
      {fault && (
        <section>
          <Empty>The broker cannot read the services, so this list does not show them: {textOf(fault)}</Empty>
        </section>
      )}
      {data.groups.map((g) => (
        <Section key={`${g.platform}/${g.scope}/${g.name}`} title={g.name} sub={groupText(g)}>
          <div>
            {g.agents.map((a) => (
              <a className="tool agent" key={a.agent} href={agentHref(g, a)}>
                <span className="name">{a.name}</span>
                <span className="logos">
                  {services
                    .filter((r) => canUse(r.access, g, a.agent))
                    .map((r) => (
                      <ServiceLogo key={r.service} of={r} small alone />
                    ))}
                </span>
                <span className="users">
                  {a.skills.map((k) => (
                    <i key={k}>{k}</i>
                  ))}
                </span>
                <span className="sub few">{!isOwn(g) && count(a.skills.length, "skill", "skills")}</span>
                <Icon name="go" />
              </a>
            ))}
            {!g.agents.length && <Empty>There is no agent here.</Empty>}
          </div>
        </Section>
      ))}
      {!!data.away.length && (
        <section>
          <Empty>{data.away.join(", ")} does not answer now. Its agents come back with its next answer.</Empty>
        </section>
      )}
    </>
  );
}

/** AgentPage shows what one agent can use. */
export function AgentPage({ parts }: { parts: string[] }) {
  const { data, error } = useAgents();
  const found = data && agentAt(data, parts);
  const back = <BackLink to={href("agents")}>Agents</BackLink>;
  if (!found)
    return (
      <>
        {back}
        <section>
          <Empty>
            {error
              ? `The broker cannot read the agents: ${textOf(error)}`
              : data
                ? "The broker does not know this agent now."
                : "Reads the agent."}
          </Empty>
        </section>
      </>
    );
  const { group: g, agent: a } = found;
  return (
    <>
      {back}
      <PageHead title={a.name}>
        <span className="tag">{g.name}</span>
      </PageHead>
      <div className="cols">
        <AgentServices group={g} agent={a} />
        {isOwn(g) ? (
          <OwnAgentRights id={a.agent} />
        ) : (
          <Section title="Skills of its tools">
            <div>
              {a.skills.map((k) => (
                <div className="line" key={k} data-skill={k}>
                  <span className="grow">
                    <span className="mono">{k}</span>
                    <span className="sub">{skillTexts[k]}</span>
                  </span>
                </div>
              ))}
              <p className="footnote sub">
                The broker puts them in the sandbox when a run starts.
                {!isHere(g) && ` The other skills of ${a.name} are in ${g.title}.`}
              </p>
            </div>
          </Section>
        )}
      </div>
    </>
  );
}

function AgentServices({ group: g, agent: a }: { group: AgentGroup; agent: Agent }) {
  const { data, error } = useConnectors("", "connected");
  const services = data?.items.filter(added);
  return (
    <Section title="Services" sub="What the broker permits">
      <div>
        {services?.map((r) => {
          const open = r.access.all && !isOwn(g) ? "all agents" : wholeGroup(r.access, g) ? `all of ${g.name}` : "";
          const on = singleAgent(r.access, g, a.agent);
          return (
            <div className="line" key={r.service} data-tool={r.service}>
              <ServiceLogo of={r} small />
              <span className="grow">
                <span className="name">{r.name}</span>
                <span className="sub">
                  {open ? `Open to ${open}. ${levels[r.level]}` : on ? levels[r.level] : "No access"}
                </span>
                <ErrorLine id={accessID(r.service)} />
              </span>
              {open ? (
                <a className="btn" href={href("tools", r.service)} aria-label={`Change who can use ${r.name}`}>
                  Change
                </a>
              ) : (
                <button
                  type="button"
                  className="sw"
                  role="switch"
                  aria-checked={on}
                  aria-label={r.name}
                  onClick={() => void setAccess(ofService(r), (l) => withAgent(l, g, a.agent, !on))}
                />
              )}
            </div>
          );
        })}
        {!services && <Empty>{error ? textOf(error) : "Reads the services."}</Empty>}
        {services && !services.length && <Empty>No service is connected.</Empty>}
        <p className="footnote sub">
          {isOwn(g)
            ? "An agent on your computer can use a service only after you turn it on here."
            : "A service that needs no account is open to all agents, until you change it on its page."}
        </p>
      </div>
    </Section>
  );
}
