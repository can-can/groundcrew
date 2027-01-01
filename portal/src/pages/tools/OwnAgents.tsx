import { post } from "../../api/client.ts";
import { useBroker, useConnectors, useOwnAgents } from "../../api/queries.ts";
import { reload } from "../../api/query.ts";
import type { OwnAgent, OwnRights } from "../../api/types.ts";
import { act, useBusy } from "../../lib/actions.ts";
import { ago, date } from "../../lib/format.ts";
import { href } from "../../lib/route.ts";
import { ErrorLine, PostButton, Question } from "../../ui/actions.tsx";
import { Empty, Section } from "../../ui/basics.tsx";

// The own agents: coding agents on the computer of the owner that use the API of Groundcrew.
// The page Tools has their services and artifacts, the page Machines their jobs.

const title = "Your own agents";
const pageOf = (a: Pick<OwnAgent, "id">) => href("agents", "own", "own", a.id);
const rightsID = (a: OwnAgent) => `do:own:${a.id}`;

/** RightSwitch turns one thing on or off for an own agent. The next request of the agent has the change. */
function RightSwitch({ agent: a, right, name }: { agent: OwnAgent; right: keyof OwnRights; name: string }) {
  const id = rightsID(a);
  const busy = useBusy(id);
  const swID = `own:${a.id}:${right}`;
  const set = () =>
    void act(
      id,
      () =>
        post(`api/own-agents/${a.id}/rights`, {
          macos: a.macos,
          linux: a.linux,
          artifacts: a.artifacts,
          [right]: !a[right],
        }),
      { after: () => reload("own-agents"), focus: () => document.getElementById(swID) },
    );
  return (
    <button
      type="button"
      id={swID}
      className="sw"
      role="switch"
      aria-checked={a[right]}
      aria-label={`${name} for ${a.name}`}
      disabled={busy}
      onClick={set}
    />
  );
}

/** OwnAgents is the list of the own agents on the page Tools. */
export function OwnAgents() {
  const { now, connectors_on } = useBroker();
  const { data } = useOwnAgents();
  const services = useConnectors("", "connected", connectors_on !== false).data?.items;
  if (!data?.agents.length) return null;
  return (
    <Section title={title} sub="On your computer, with no sandbox" className="short">
      <div>
        {data.agents.map((a) => {
          const path = `api/own-agents/${a.id}/remove`;
          const names = a.services.map((s) => services?.find((x) => x.service === s)?.name || s);
          return (
            <div className="row own" key={a.id} data-own={a.id}>
              <div>
                <a className="name" href={pageOf(a)}>
                  {a.name}
                </a>
                <div className="sub">{names.length ? names.join(", ") : "No service"}</div>
                <div className="sub">
                  Connected on {date(a.created)}. Last use: {ago(a.last_use, now)}.
                </div>
                <ErrorLine id={rightsID(a)} />
                <ErrorLine id={`b:${path}`} />
              </div>
              <div className="act">
                {data.artifacts_on && (
                  <span className="swbox">
                    <span className="sub">Artifacts</span>
                    <RightSwitch agent={a} right="artifacts" name="Artifacts" />
                  </span>
                )}
                <PostButton path={path} done={`${a.name} has no access now.`} ask>
                  Remove access
                </PostButton>
              </div>
              <Question
                path={path}
                text={`Remove the access of ${a.name}? Its next request fails. A job that runs now continues.`}
                yes="Remove access"
                done={`${a.name} has no access now.`}
              />
            </div>
          );
        })}
      </div>
    </Section>
  );
}

/** OwnAgentJobs selects on the page Machines which own agents can send jobs. */
export function OwnAgentJobs() {
  const { data } = useOwnAgents();
  if (!data?.agents.length) return null;
  return (
    <Section title={title} sub="A job gets the GitHub token of its repository" className="short">
      <div>
        {data.agents.map((a) => (
          <div className="row own" key={a.id} data-own={a.id}>
            <div>
              <div className="name">{a.name}</div>
              <div className="sub">
                {a.macos || a.linux ? "It can send jobs from your computer" : "It can send no jobs"}
              </div>
              <ErrorLine id={rightsID(a)} />
            </div>
            <div className="act">
              <span className="swbox">
                <span className="sub">macOS jobs</span>
                <RightSwitch agent={a} right="macos" name="macOS jobs" />
              </span>
              <span className="swbox">
                <span className="sub">Linux jobs</span>
                <RightSwitch agent={a} right="linux" name="Linux jobs" />
              </span>
            </div>
          </div>
        ))}
      </div>
    </Section>
  );
}

/** OwnAgentRights has the jobs and the artifacts on the page of one own agent. */
export function OwnAgentRights({ id }: { id: string }) {
  const { data } = useOwnAgents();
  const a = data?.agents.find((x) => x.id === id);
  const rows: [keyof OwnRights, string, string][] = [
    ["macos", "macOS jobs", "Build and test on your Macs"],
    ["linux", "Linux jobs", "Work that needs Docker"],
    ["artifacts", "Artifacts", "Make pages for you"],
  ];
  return (
    <Section title="Jobs and artifacts">
      <div>
        {!a && <Empty>{data ? "The access of this agent ended." : "Reads the agent."}</Empty>}
        {a &&
          rows.map(([right, name, text]) => (
            <div className="line" key={right}>
              <span className="grow">
                <span className="name">{name}</span>
                <span className="sub">{text}</span>
              </span>
              <RightSwitch agent={a} right={right} name={name} />
            </div>
          ))}
        {a && <ErrorLine id={rightsID(a)} />}
        <p className="footnote sub">A job gets the GitHub token of its repository.</p>
      </div>
    </Section>
  );
}
