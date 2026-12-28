import { textOf } from "../../api/client.ts";
import { useAgents } from "../../api/queries.ts";
import type { Access, AgentGroup, ConnectorSummary } from "../../api/types.ts";
import { canUse, forNobody, isHere, notAll, singleAgent, wholeGroup, withAgent, withGroup } from "../../lib/access.ts";
import { count } from "../../lib/format.ts";
import { ErrorLine } from "../../ui/actions.tsx";
import { Fault } from "../../ui/basics.tsx";
import { Icon } from "../../ui/Icon.tsx";
import { accessID, setAccess } from "./access.ts";

/** groupText tells what a group is: a workspace of a platform, or this computer. */
export const groupText = (g: AgentGroup) => (isHere(g) ? "Tasks from the portal or a terminal" : g.title);

/** WhoCanUse selects the agents that can use a service. Each change counts at once. */
export function WhoCanUse({ service: r }: { service: Pick<ConnectorSummary, "service" | "name" | "access"> }) {
  const { data, error } = useAgents();
  const a = r.access;
  const set = (change: Change) => void setAccess(r.service, a, change);
  const groups = data?.groups || [];
  const agents = groups.filter((g) => !isHere(g)).reduce((n, g) => n + g.agents.length, 0);
  return (
    <div className="access" id={`who:${r.service}`}>
      <div className="seg">
        <button
          type="button"
          id={`who-all:${r.service}`}
          aria-pressed={a.all}
          onClick={() => a.all || set((x) => ({ ...x, all: true }))}
        >
          All agents
        </button>
        <button
          type="button"
          id={`who-some:${r.service}`}
          aria-pressed={!a.all}
          disabled={a.all && !data}
          onClick={() => a.all && set((x) => notAll(x, groups))}
        >
          Selected agents
        </button>
      </div>
      {a.all ? (
        <p className="sub">
          {agents > 0 && `${count(agents, "agent", "agents")} now, `}the tasks of this computer, and each agent that you
          add later.
        </p>
      ) : (
        <>
          {groups.map((g) => (
            <GroupAgents key={`${g.platform}/${g.scope}/${g.name}`} group={g} groups={groups} access={a} set={set} />
          ))}
          {error && !data && <Fault>The broker cannot read the agents: {textOf(error)}</Fault>}
          {data && !!data.away.length && (
            <p className="sub">
              {data.away.join(", ")} does not answer now, so {data.away.length > 1 ? "their" : "its"} agents are not
              here. What you selected before stays.
            </p>
          )}
          {forNobody(a) && (
            <p className="nobody">
              <b>Nobody can use {r.name} yet.</b> Select an agent or a workspace.
            </p>
          )}
        </>
      )}
      <ErrorLine id={accessID(r.service)} />
    </div>
  );
}

type Change = (a: Access) => Access;
interface GroupProps {
  group: AgentGroup;
  groups: AgentGroup[];
  access: Access;
  set: (change: Change) => void;
}
function GroupAgents({ group: g, groups, access: a, set }: GroupProps) {
  const whole = wholeGroup(a, g);
  const on = g.agents.filter((x) => canUse(a, g, x.agent)).length;
  const here = isHere(g);
  return (
    <div className="ws">
      <div className="wshead">
        <div className="grow">
          <h3>{g.name}</h3>
          <p className="sub">
            {groupText(g)}
            {!here && `, ${on} of ${g.agents.length}`}
          </p>
        </div>
        {g.whole && (
          <>
            <span className="sub">{here ? "All programs" : "All, also new ones"}</span>
            <button
              type="button"
              className="sw"
              role="switch"
              aria-checked={whole}
              aria-label={`All of ${g.name}`}
              onClick={() => set((x) => withGroup(x, g, !whole, groups))}
            />
          </>
        )}
      </div>
      <div className="agents">
        {g.agents.map((x) => {
          const single = singleAgent(a, g, x.agent);
          return (
            <button
              type="button"
              key={x.agent}
              aria-pressed={whole || single}
              disabled={whole}
              aria-label={`${x.name}, ${g.name}`}
              onClick={() => set((l) => withAgent(l, g, x.agent, !single))}
            >
              <Icon name={whole || single ? "ok" : "plus"} />
              {x.name}
            </button>
          );
        })}
        {!g.agents.length && <span className="sub">There is no agent here.</span>}
      </div>
    </div>
  );
}
