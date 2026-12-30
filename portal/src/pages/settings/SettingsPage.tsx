import type { ReactNode } from "react";
import { useArtifacts, useBroker, useMachines, usePlatforms, useTaskList } from "../../api/queries.ts";
import { PlatformSections } from "../../cards/PlatformSections.tsx";
import { clock } from "../../lib/format.ts";
import { href } from "../../lib/route.ts";
import { SandboxRows } from "../../rows/sandboxes.tsx";
import { UpdateSection } from "../../rows/update.tsx";
import { PostButton } from "../../ui/actions.tsx";
import { Empty, Section, ShortRow } from "../../ui/basics.tsx";
import { Icon } from "../../ui/Icon.tsx";
import { PageHead } from "../../ui/Page.tsx";
import { SetupPage } from "../setup/SetupPage.tsx";
import { taskGroups } from "../tasks/groups.ts";
import { AllowedHosts } from "./AllowedHosts.tsx";
import { Browsers } from "./Browsers.tsx";
import { Health } from "./Health.tsx";
import { ToolSkills } from "./ToolSkills.tsx";
import { Versions } from "./Versions.tsx";

const parts = [
  ["setup", "Setup"],
  ["platform", "Task platforms"],
  ["hosts", "Allowed hosts"],
  ["skills", "Tool skills"],
  ["health", "Versions and health"],
  ["browsers", "Browsers"],
  ["log", "Log"],
] as const;
type PartID = (typeof parts)[number][0];

/** toMiddle puts the link of the part in the middle of the parts: on a phone they are one row that scrolls. */
const toMiddle = (a: HTMLElement | null) => {
  const row = a?.parentElement;
  if (!row) return;
  const link = a.getBoundingClientRect();
  const all = row.getBoundingClientRect();
  row.scrollLeft += link.left - all.left - (all.width - link.width) / 2;
};

/** SettingsPage has its parts at the left. asked: the part of the address. */
export function SettingsPage({
  asked,
  sub,
  stepsError,
}: {
  asked: string | undefined;
  sub?: string;
  stepsError: string;
}) {
  const now = parts.find(([id]) => id === asked)?.[0] || "setup";
  const body: Record<PartID, () => ReactNode> = {
    setup: () => <SetupPage error={stepsError} />,
    platform: () => <PlatformSections />,
    hosts: () => <AllowedHosts />,
    skills: () => <ToolSkills />,
    health: () => <HealthPart />,
    browsers: () => <Browsers openAdd={sub === "add"} />,
    log: () => <Log />,
  };
  return (
    <>
      <PageHead title="Settings" />
      <div className="settings">
        <nav aria-label="Settings">
          {parts.map(([id, name]) => (
            <a
              key={id}
              ref={id === now ? toMiddle : undefined}
              href={href("settings", id)}
              aria-current={id === now ? "page" : undefined}
            >
              <Icon name={id} />
              {name}
            </a>
          ))}
        </nav>
        <div className="stack">{body[now]()}</div>
      </div>
    </>
  );
}

/** HealthPart has the versions, the results of the checks, and the sandboxes that belong to no task. */
function HealthPart() {
  const s = useBroker();
  const platforms = usePlatforms();
  const machines = useMachines();
  if (platforms.first || machines.first) return null;
  return (
    <>
      <UpdateSection note={s.update} always />
      <Versions />
      <Health />
      <Sandboxes />
    </>
  );
}

function Sandboxes() {
  const s = useBroker();
  const tasks = useTaskList();
  const artifacts = useArtifacts();
  if (tasks.first || artifacts.first) return null;
  const { other } = taskGroups(s, tasks.data || [], artifacts.data?.artifacts || []);
  return (
    <Section title="Sandboxes" sub="A task shows its own sandbox on its page">
      <div className="short">
        <ShortRow
          name="Clean up"
          sub="It pauses idle sandboxes and deletes those of closed issues. The broker also does this by itself."
        >
          <PostButton
            path="api/clean-up"
            done="The clean-up started. It pauses idle sandboxes and deletes those of closed issues."
            disabled={s.clean_up}
          >
            {s.clean_up ? "Cleans up" : "Clean up now"}
          </PostButton>
        </ShortRow>
      </div>
      {other.length > 0 && (
        <div id="other-sandboxes">
          <h3 className="line sub">Sandboxes of chats, autopilots, model checks and old tasks</h3>
          {other.map((x) => (
            <SandboxRows key={x.key_id} sandbox={x} />
          ))}
        </div>
      )}
    </Section>
  );
}

function Log() {
  const { log } = useBroker();
  return (
    <Section title="Log" sub="Newest first">
      {log.length ? (
        // A person with a keyboard scrolls the list.
        <dl className="log" tabIndex={0} id="log" aria-label="Log">
          {log.map((x, i) => (
            // biome-ignore lint/suspicious/noArrayIndexKey: two lines can have the same time and text
            <LogLine key={i} {...x} />
          ))}
        </dl>
      ) : (
        <Empty>No lines yet.</Empty>
      )}
    </Section>
  );
}
const LogLine = ({ at, text }: { at: string; text: string }) => (
  <>
    <dt>{clock(at)}</dt>
    <dd>{text}</dd>
  </>
);
