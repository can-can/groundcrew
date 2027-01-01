import { type ReactNode, useEffect, useState } from "react";
import { textOf } from "../api/client.ts";
import { type OnboardingData, StateContext, useBroker, useOnboarding, useStateQuery } from "../api/queries.ts";
import { asking, clearErrors } from "../lib/actions.ts";
import { clock } from "../lib/format.ts";
import { say } from "../lib/message.ts";
import { closeNewTask, openNewTask } from "../lib/new-task.ts";
import { href, isPage, type PageID, placeOf, replaceHash, routeParts, useHash } from "../lib/route.ts";
import { coreOpen } from "../lib/steps.ts";
import { Onboarding } from "../onboarding/Onboarding.tsx";
import { PassphraseScreen } from "../onboarding/PassphraseScreen.tsx";
import { AccessPage } from "../pages/access/AccessPage.tsx";
import { ArtifactsPage } from "../pages/artifacts/ArtifactsPage.tsx";
import { ConnectPage } from "../pages/connect/ConnectPage.tsx";
import { LockedPage } from "../pages/lock/LockedPage.tsx";
import { MachinesPage } from "../pages/machines/MachinesPage.tsx";
import { NewTask } from "../pages/new/NewTask.tsx";
import { NowPage } from "../pages/now/NowPage.tsx";
import { SettingsPage } from "../pages/settings/SettingsPage.tsx";
import { TasksPage } from "../pages/tasks/TasksPage.tsx";
import { ToolsPage } from "../pages/tools/ToolsPage.tsx";
import { FaultBox } from "./FaultBox.tsx";
import { Bottom, Rail } from "./Rail.tsx";
import { VersionNote } from "./VersionNote.tsx";
import { seeVersion } from "./version.ts";

// A new page starts with no question, no old error, no open form, and at its top.
window.addEventListener("hashchange", () => {
  asking.set(null);
  clearErrors();
  closeNewTask();
  window.scrollTo(0, 0);
});

/** Portal reads the state of the broker. It shows nothing before the first answer. */
export function Portal() {
  const state = useStateQuery();
  const steps = useOnboarding();
  const { data, error } = state;
  useEffect(() => {
    if (error && !data) say("The broker does not answer. The page tries again.");
  }, [error, data]);
  useEffect(() => {
    if (data) seeVersion(data.version);
  }, [data]);
  if (!data || steps.first) return null;
  return (
    <StateContext value={data}>
      <Pages
        d={steps.data}
        stepsError={steps.error ? textOf(steps.error) : ""}
        lost={error ? state.dataUpdatedAt : 0}
      />
    </StateContext>
  );
}

/**
 * homeOf is what an address with no page opens. A new installation opens the onboarding,
 * until the person leaves it, and then Setup, until the core part is complete.
 */
const homeOf = (d: OnboardingData | undefined): string[] =>
  d?.flow ? ["onboarding"] : d && coreOpen(d) ? ["settings", "setup"] : ["now"];

interface PagesProps {
  d: OnboardingData | undefined;
  stepsError: string;
  /** The time of the last answer, when the broker does not answer now. */
  lost: number;
}
function Pages({ d, stepsError, lost }: PagesProps) {
  const s = useBroker();
  const hash = useHash();
  const [setupPass, setSetupPass] = useState(false);
  // The end of a step does not change the page under the person: the home page is
  // selected one time for each address.
  const [visit, setVisit] = useState(() => ({ hash, home: homeOf(d) }));
  if (visit.hash !== hash) setVisit({ hash, home: homeOf(d) });
  const asked = routeParts(hash);
  const [first, ...parts] = isPage(asked[0]) || asked[0] === "onboarding" ? asked : visit.home;
  const wantsTask = !s.lock?.locked && first === "now" && parts[0] === "new";
  useEffect(() => {
    if (!wantsTask) return;
    replaceHash(href("now"));
    openNewTask();
  }, [wantsTask]);

  if (s.lock?.needs_setup || setupPass) {
    return (
      <PassphraseScreen
        lost={!!lost}
        onBack={setupPass && !s.lock?.needs_setup ? () => setSetupPass(false) : undefined}
        onDone={() => setSetupPass(false)}
      />
    );
  }
  if (s.lock?.locked) {
    return (
      <>
        <div className="shell">
          <Rail place="now" d={d} lost={lost} />
          <main id="page">
            {!!lost && (
              <div className="nowbar bad" id="lost" role="status">
                <p className="nowtext">
                  The broker does not answer. The page tries again. This data is from{" "}
                  {clock(new Date(lost).toISOString())}.
                </p>
              </div>
            )}
            <VersionNote />
            <FaultBox key="locked">
              <div className="body">
                <LockedPage />
              </div>
            </FaultBox>
          </main>
        </div>
        <Bottom place="now" d={d} />
      </>
    );
  }

  if (first === "onboarding" && d) return <Onboarding parts={parts} d={d} lost={!!lost} />;
  // Setup tells why the broker cannot read the steps of the onboarding.
  const page = isPage(first) ? first : "settings";
  const body: Record<PageID, () => ReactNode> = {
    now: () => <NowPage lost={!!lost} onPassphrase={() => setSetupPass(true)} />,
    tasks: () => <TasksPage parts={parts} />,
    artifacts: () => <ArtifactsPage />,
    tools: () => <ToolsPage part="tools" parts={parts} />,
    services: () => <ToolsPage part="services" parts={parts} />,
    agents: () => <ToolsPage part="agents" parts={parts} />,
    calls: () => <ToolsPage part="calls" parts={parts} />,
    connect: () => <ConnectPage />,
    machines: () => <MachinesPage />,
    access: () => <AccessPage parts={parts} />,
    settings: () => (
      <SettingsPage
        asked={isPage(first) ? parts[0] : "setup"}
        sub={isPage(first) ? parts[1] : undefined}
        stepsError={stepsError}
      />
    ),
  };
  return (
    <>
      <div className="shell">
        <Rail place={placeOf(page)} d={d} lost={lost} />
        <main id="page">
          {!!lost && (
            <div className="nowbar bad" id="lost" role="status">
              <p className="nowtext">
                The broker does not answer. The page tries again. This data is from{" "}
                {clock(new Date(lost).toISOString())}.
              </p>
            </div>
          )}
          <VersionNote />
          {/* A new key at each address: the state of a page (a typed secret, an open form) goes with it.
              The page Tasks keeps its list, and has a key for each task. */}
          <FaultBox key={page === "tasks" ? page : hash}>
            <div className="body">{body[page]()}</div>
          </FaultBox>
        </main>
      </div>
      <Bottom place={placeOf(page)} d={d} />
      <NewTask />
    </>
  );
}
