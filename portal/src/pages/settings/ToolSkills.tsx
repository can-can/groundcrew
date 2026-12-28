import { textOf } from "../../api/client.ts";
import { useAgents, useSkills } from "../../api/queries.ts";
import { reload } from "../../api/query.ts";
import { agentsNamed } from "../../lib/access.ts";
import { act } from "../../lib/actions.ts";
import { clock, day } from "../../lib/format.ts";
import { ActButton } from "../../ui/actions.tsx";
import { Empty, Fault, Lines, LongList, Section, Tag } from "../../ui/basics.tsx";

const readSkills = () => reload("skills");

function Agents({ of, skill }: { of: string[]; skill: string }) {
  const { data } = useAgents();
  if (of[0] === "all") return "All agents";
  if (!of.length) return "None";
  // The broker has the IDs of the agents. One that no platform has now stays an ID.
  const names = of.flatMap((id) => {
    const found = data ? agentsNamed(id, data) : [];
    return found.length ? found.map((x) => `${x.agent.name}, ${x.group.name}`) : id;
  });
  if (names.length <= 3) return <Lines of={names} />;
  return (
    <LongList id={`agents:${skill}`} summary={`${names.length} agents`}>
      <Lines of={names} />
    </LongList>
  );
}

/** ToolSkills tells which agents get the skill of each tool. Agents of other platforms get them by a download. */
export function ToolSkills() {
  const { data, error } = useSkills();
  const bad = error && <Fault className="empty error">The broker cannot read the tool skills: {textOf(error)}</Fault>;
  return (
    <Section
      title="Tool skills"
      sub="What the agents know about their tools"
      className={data ? "short" : undefined}
      end={
        error && (
          <ActButton id="do:skills" onClick={() => void act("do:skills", readSkills, { after: () => {} })}>
            Try again
          </ActButton>
        )
      }
    >
      {!data ? (
        bad || <Empty>{data === false ? "This broker has no tool skills." : "Reads the tool skills."}</Empty>
      ) : (
        <div>
          {bad}
          <p className="block">
            An agent gets the skills of the tools that are on for it. The broker puts them in the sandbox when a run
            starts. Your own skills stay as they are.
          </p>
          <table className="skills">
            <thead>
              <tr>
                <th scope="col">Skill</th>
                <th scope="col">Agents</th>
                <th scope="col">State</th>
              </tr>
            </thead>
            <tbody>
              {data.skills.map((s) => (
                <tr key={s.name}>
                  <td className="name">{s.name}</td>
                  <td className="sub">
                    <Agents of={s.agents} skill={s.name} />
                  </td>
                  <td>
                    <Tag kind={s.on ? "run" : ""}>{s.on ? "On" : "Off"}</Tag>
                    {s.why && <div className="sub">{s.why}</div>}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
          <div className="block">
            {/* The broker keeps the time of a download, so the page reads it again. */}
            <a
              id="skills-zip"
              className="btn"
              href="api/skills.zip"
              download
              onClick={() => window.setTimeout(readSkills, 1000)}
            >
              Download the skills
            </a>
            <p className="sub">For another platform: put these folders into the skills folder of your agent.</p>
            <p className="sub">
              {data.downloaded
                ? `Last download: ${day(data.downloaded)} at ${clock(data.downloaded)}`
                : "No download yet."}
            </p>
          </div>
        </div>
      )}
    </Section>
  );
}
