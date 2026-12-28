import { post, textOf } from "../../api/client.ts";
import { useSettings } from "../../api/queries.ts";
import { act } from "../../lib/actions.ts";
import { programs } from "../../lib/format.ts";
import { createStore, useStore } from "../../lib/store.ts";
import { ActButton, ErrorLine } from "../../ui/actions.tsx";
import { Empty, Fault, LongList, Section, Tag } from "../../ui/basics.tsx";
import { Area } from "../../ui/fields.tsx";
import { ReadAgain, readSettings } from "./read.tsx";

/** AllowedHosts has the hosts that a sandbox can reach: those that are fixed, and those of the owner. */
export function AllowedHosts() {
  const { data: d, error } = useSettings();
  const bad = error && <Fault className="empty error">The broker cannot read the settings: {textOf(error)}</Fault>;
  if (!d)
    return (
      <Section title="Allowed hosts" end={bad && <ReadAgain>Try again</ReadAgain>}>
        {bad || <Empty>Reads the settings.</Empty>}
      </Section>
    );
  // The model hosts of the programs are first, then GitHub and the packages.
  const fixed = Object.entries(d.fixed_hosts).sort(
    ([a], [b]) => Number(!programs[a]) - Number(!programs[b]) || a.localeCompare(b),
  );
  return (
    <Section title="Allowed hosts" sub="A sandbox has no network, apart from these hosts" className="short">
      {bad}
      {fixed.map(([k, hosts]) => (
        <div className="row" key={k}>
          <div>
            <div className="name">
              {programs[k] ? `Model hosts of ${programs[k]}` : k === "github" ? "GitHub" : "Packages"}
            </div>
            <Hosts id={`hosts:${k}`} of={hosts} />
          </div>
          <Tag>Fixed</Tag>
        </div>
      ))}
      <OwnHosts saved={d.extra_hosts} />
    </Section>
  );
}

/** Hosts shows the first names of a long list. */
function Hosts({ id, of }: { id: string; of: string[] }) {
  if (of.length <= 8) return <div className="sub">{of.join(", ")}</div>;
  return (
    <LongList id={id} summary={`${of.slice(0, 4).join(", ")} and ${of.length - 4} more`}>
      {of.slice(4).join(", ")}
    </LongList>
  );
}

// The typed hosts stay when the person goes to another page and comes back.
const typedHosts = createStore<string | null>(null);
function OwnHosts({ saved }: { saved: string[] }) {
  const text = useStore(typedHosts) ?? saved.join("\n");
  const id = "do:set-hosts";
  const save = () =>
    void act(id, () => post("api/settings/hosts", { hosts: text.split(/\s+/).filter(Boolean) }), {
      done: "Saved.",
      after: () => {
        typedHosts.set(null);
        return readSettings();
      },
    });
  return (
    <div className="block">
      <h3>Hosts that you add</h3>
      <p className="sub">
        One name on each line, for example pypi.org or *.pythonhosted.org. A sandbox that starts after the change can
        reach them. Addresses and local names are refused.
      </p>
      <Area
        id="set-hosts"
        rows={5}
        spellCheck={false}
        aria-label="Hosts that you add"
        value={text}
        onText={typedHosts.set}
      />
      <div className="bar">
        <ActButton id={id} className="main" onClick={save}>
          Save
        </ActButton>
      </div>
      <ErrorLine id={id} />
    </div>
  );
}
