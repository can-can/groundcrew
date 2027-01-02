import { type ReactNode, useEffect, useRef, useState } from "react";
import { post } from "../api/client.ts";
import { useCodeAccounts } from "../api/queries.ts";
import type { Step } from "../api/types.ts";
import { act, useBusy, useError } from "../lib/actions.ts";
import { checksText, isOwnerName, tokenPage } from "../lib/code.ts";
import { cap, programName, seconds } from "../lib/format.ts";
import { endText, moreRepos, reposText } from "../lib/github.ts";
import { say } from "../lib/message.ts";
import { connected, firstPrograms } from "../lib/programs.ts";
import { isClosed, stepOf } from "../lib/steps.ts";
import { OutLink } from "../ui/basics.tsx";
import { Field } from "../ui/fields.tsx";
import { CommandBox, numbered, RunLog } from "../ui/output.tsx";
import { ProgramChoice } from "../ui/ProgramChoice.tsx";
import { firstProgram, isGood, nextStop, runPhase, signInPhase, stop } from "./flow.ts";
import {
  Big,
  BigAct,
  Choice,
  ErrorLine,
  go,
  Lamps,
  Lite,
  Marks,
  Note,
  PasteField,
  Progress,
  Screen,
  useCame,
  useFlow,
  useGo,
  useNext,
  Waits,
} from "./Screen.tsx";

// The screens from the welcome to the first task, and the one for a fault.

// A title does not break the line at the hyphen.
const signInWord = <span className="whole">sign-in</span>;
const colours: Record<string, string> = { claude: "#d9480f", codex: "#0f8a6a" };
const plans: Record<string, string> = {
  claude: "With your Claude subscription",
  codex: "With your ChatGPT subscription",
};

// After the download, the install puts the programs into the image of the sandbox.
const sandboxText = (percent: number) =>
  percent < 100 ? `The sandbox downloads: ${percent}%` : "The programs go into the sandbox";

export function Welcome() {
  const { d } = useFlow();
  const checks = d.steps.filter((st) => st.part === "core" && st.who !== "person");
  const text = checks.every((st) => st.state === "done")
    ? "This computer is ready."
    : d.download?.state === "running"
      ? `${sandboxText(d.download.percent)}. You can start now.`
      : checks.some((st) => st.state === "running")
        ? "Groundcrew checks the sandbox. You can start now."
        : checks.find((st) => !isClosed(st))?.detail;
  return (
    <Screen title="Let’s get your agent ready" view="welcome" shows={{ program: "" }}>
      <p>
        Two things need you: sign in an agent, and choose the repositories that it can use. Then it does its first task.
      </p>
      <Big id="onb-start" onClick={() => go(stop("program"))}>
        Start
      </Big>
      <Lamps />
      <Note>{text}</Note>
    </Screen>
  );
}

const signInID = (program: string) => `login-${program}`;
const startSignIn = (program: string) => act(signInID(program), () => post(`api/logins/${program}/connect`));

export function Program() {
  const { d, s } = useFlow();
  const ready = connected(s);
  const next = nextStop(d, s);
  return (
    <Screen title="Who does the work?" view="stand" shows={{ program: ready[0] || "" }}>
      <p>One is enough. You can add the other one at any time.</p>
      <div className="choices">
        {firstPrograms.map((p) => {
          const l = s.logins.find((x) => x.program === p);
          if (!l) return null;
          const good = isGood(l);
          return (
            <Choice
              key={p}
              id={`onb-pick-${p}`}
              icon={p}
              colour={colours[p]}
              name={programName(p)}
              text={
                l.missing
                  ? `Not in the sandbox. On the Docker host, run: ${d.commands.update}`
                  : good
                    ? "Signed in"
                    : l.can_sign_in
                      ? plans[p]
                      : "This installation has no sign-in for it here"
              }
              disabled={l.missing || (!good && !l.can_sign_in)}
              onClick={() => {
                // With no sandbox yet, the next screen starts it after the download.
                if (!good && !l.signing_in && !d.download) void startSignIn(p);
                go(stop("signin", p));
              }}
            />
          );
        })}
      </div>
      {ready.length > 0 && (
        <Big id="onb-continue" onClick={() => go(next)}>
          Continue
        </Big>
      )}
    </Screen>
  );
}

export function SignInScreen({ program }: { program: string }) {
  const { d, s } = useFlow();
  const l = s.logins.find((x) => x.program === program);
  const start = signInID(program);
  const send = `send-${program}`;
  const starts = useBusy(start);
  const sends = useBusy(send);
  const refused = useError(send);
  const notStarted = useError(start);
  const [opened, setOpened] = useState(false);
  const [sent, setSent] = useState(false);
  const good = isGood(l) && !l?.signing_in && !l?.sign_in_error;
  const came = useCame(good);
  const next = nextStop(d, s);
  useNext(came, next);
  const waits = !!d.download && !good;
  useAfter(waits, () => !good && !l?.signing_in && void startSignIn(program));
  if (!l) return null;
  const name = programName(program);
  const title = `Sign in to ${name}`;
  const phase = signInPhase(l, { starts, notStarted: !!notStarted, opened, sent: sends || (sent && !refused) });
  const error = cap(notStarted || l.sign_in_error || "").replace(/\.$/, "");
  const view = "fuel";
  const shows = { program, fuel: true };
  const again = () => {
    setSent(false);
    setOpened(false);
    void startSignIn(program);
  };
  const more = (
    <div className="acts">
      <Big id="onb-continue" onClick={() => go(next)}>
        Continue
      </Big>
      <Lite id="onb-sign-in-again" onClick={again}>
        Sign in again
      </Lite>
    </div>
  );
  const cancel = l.signing_in && (
    <Lite id="onb-cancel" onClick={() => void act("onb-cancel", () => post(`api/logins/${program}/cancel`))}>
      Cancel
    </Lite>
  );
  if (waits && d.download)
    return (
      <Screen key="download" title={title} view={view} shows={shows}>
        <Progress name="Download of the sandbox" percent={d.download.percent}>
          {sandboxText(d.download.percent)}
        </Progress>
        <p>
          {name} signs in inside a sandbox, so it needs this download.{" "}
          {d.download.percent === 100 && "On an old computer this takes some minutes. "}Then the sign-in starts by
          itself.
        </p>
        {!isClosed(stepOf(d, "github") as Step) && (
          <Lite id="onb-github-first" onClick={() => go(stop("github"))}>
            Choose the repositories now
          </Lite>
        )}
      </Screen>
    );
  switch (phase) {
    case "kept":
      return (
        <Screen key="kept" title={<>The last {signInWord} did not work</>} view={view} shows={{ ...shows, hose: true }}>
          <p>
            {error}. {name} works with the sign-in from before.
          </p>
          {more}
        </Screen>
      );
    case "done":
      return (
        <Screen key="done" title={`${name} is signed in`} look="good" view={view} shows={{ ...shows, hose: true }}>
          {!came && more}
        </Screen>
      );
    case "wait":
      return (
        <Screen key="wait" title={title} view={view} shows={shows}>
          <Waits>Groundcrew prepares a separate sandbox for the sign-in. This can take one minute.</Waits>
          {cancel}
        </Screen>
      );
    case "open":
      return (
        <Screen key="open" title={title} view={view} shows={shows}>
          <p>The sign-in page opens in a new tab. Sign in, then bring back the code that it shows.</p>
          <a
            id="onb-open"
            className="big"
            href={l.sign_in_link}
            target="_blank"
            rel="noopener noreferrer"
            onClick={() => setOpened(true)}
          >
            Open the {name === "Claude Code" ? "Claude" : name} sign-in page
          </a>
          <div className="acts">
            <Lite id="onb-have" onClick={() => setOpened(true)}>
              I have the code
            </Lite>
            {cancel}
          </div>
        </Screen>
      );
    case "code":
      return (
        <Screen key="code" title={title} view={view} shows={shows} first={`${send}-in`}>
          <PasteField
            id={send}
            label="Code from the sign-in page"
            help="It continues by itself after you paste."
            onSend={(code) => {
              setSent(true);
              void act(send, () => post(`api/logins/${program}/code`, { code }));
            }}
          />
          <div className="acts">
            <OutLink id="onb-open-again" className="lite" href={l.sign_in_link || ""}>
              Open the sign-in page again
            </OutLink>
            {cancel}
          </div>
        </Screen>
      );
    case "check":
      return (
        <Screen key="check" title={title} view={view} shows={shows}>
          <Waits>Groundcrew checks the code</Waits>
          {!sends && (
            <div className="acts">
              <Lite id="onb-code-again" onClick={() => setSent(false)}>
                Paste the code again
              </Lite>
              {cancel}
            </div>
          )}
        </Screen>
      );
    case "device":
      return (
        <Screen key="device" title={title} view={view} shows={shows}>
          <p>{l.sign_in_code ? "Type this code on the sign-in page." : "Sign in on the page of the service."}</p>
          {l.sign_in_code && <div className="code">{l.sign_in_code}</div>}
          <a
            id="onb-open"
            className={opened ? "lite" : "big"}
            href={l.sign_in_link}
            target="_blank"
            rel="noopener noreferrer"
            onClick={() => {
              setOpened(true);
              if (l.sign_in_code) void copy(l.sign_in_code);
            }}
          >
            {opened ? "Open the page again" : l.sign_in_code ? "Copy the code and open the page" : "Open the page"}
          </a>
          {opened && <Waits>Confirm on the sign-in page. Then this continues by itself.</Waits>}
          {cancel}
        </Screen>
      );
    default:
      if (l.missing)
        return (
          <Screen key="missing" title={title} view={view} shows={shows}>
            <p>The install could not get {name}. Run this command on the Docker host:</p>
            <CommandBox id="onb-copy" command={d.commands.update} />
            <Waits>This screen continues when the command ends.</Waits>
          </Screen>
        );
      return (
        <Screen key="start" title={error ? <>The {signInWord} did not work</> : title} view={view} shows={shows}>
          <p>
            {error
              ? `${error}. Nothing is changed: try it again.`
              : `Groundcrew opens a separate sandbox, and ${name} signs in there. Each task of ${name} uses this sign-in in its sandbox.`}
          </p>
          {l.can_sign_in ? (
            <BigAct id={start} onClick={again}>
              {error ? "Try again" : "Start the sign-in"}
            </BigAct>
          ) : (
            <Note>This installation has no sign-in for {name} on this page.</Note>
          )}
        </Screen>
      );
  }
}
/** useAfter does f one time when waits ends, while the screen is open. */
function useAfter(waits: boolean, f: () => void) {
  const before = useRef(waits);
  useEffect(() => {
    if (before.current && !waits) f();
    before.current = waits;
  });
}
async function copy(text: string) {
  try {
    await navigator.clipboard.writeText(text);
    say("The code is copied.");
  } catch {
    // A page with no HTTPS at a different name than localhost has no clipboard. The code is on the screen.
  }
}

export function GitHub() {
  const { d, s } = useFlow();
  const goOn = useGo();
  const st = stepOf(d, "github") as Step;
  const save = "onb-save";
  const saves = useBusy(save);
  const refused = useError(save);
  const [opened, setOpened] = useState(false);
  const [again, setAgain] = useState(false); // a new app in place of the one that is not finished
  const [org, setOrg] = useState<string | null>(null); // null: the repositories of the person
  const accounts = useCodeAccounts();
  const good = st.state === "done";
  const came = useCame(good);
  const next = nextStop(d, s);
  // What GitHub told about the token. With it, the screen waits for the person: the
  // repositories and the end date are there to read.
  const told = d.github && (d.github.repos_known || d.github.ends) ? d.github : null;
  useNext(came && !told, next);
  const title = "Which repositories can it use?";
  const view = "cargo";
  const shows = { fuel: true, hose: true, cargo: true };
  const failed = st.state === "failed";
  const app = d.github?.way === "app";
  if (good)
    return (
      <Screen
        key="done"
        title={app ? "GitHub is connected" : "GitHub accepts the token"}
        look="good"
        view={view}
        shows={{ ...shows, loads: came }}
      >
        {told && (
          <>
            <p id="onb-repos">{[reposText(told), endText(told)].filter(Boolean).join(" ")}</p>
            {told.repos.length > 0 && (
              <ul className="repos">
                {told.repos.map((name) => (
                  <li key={name}>{name}</li>
                ))}
                {(told.more_repos || moreRepos(told) > 0) && (
                  <li>and {told.more_repos ? "more" : `${moreRepos(told)} more`}</li>
                )}
              </ul>
            )}
            <Note>
              {app
                ? "The broker keeps the key of the app. The sandbox of a task cannot see it. You can change the repositories on GitHub at any time."
                : "The broker keeps the token. The sandbox of a task cannot see it. To change the repositories, make a new token on GitHub."}
            </Note>
          </>
        )}
        {(!came || told) && (
          <Big id="onb-continue" onClick={() => go(next)}>
            Continue
          </Big>
        )}
      </Screen>
    );
  if (saves || st.state === "running")
    return (
      <Screen key="check" title={title} view={view} shows={shows}>
        <Waits>Groundcrew asks GitHub</Waits>
      </Screen>
    );
  const skip = (
    <button
      type="button"
      id="onb-skip"
      className="lite"
      onClick={() => {
        if (st.state === "skipped") return go(next);
        void act("onb-skip", () => post("api/onboarding/github", { skip: true })).then(
          (ok) => ok && goOn(stop("task")),
        );
      }}
    >
      Skip for now
    </button>
  );
  // GitHub made the app, and the person did not select the repositories yet.
  const half = accounts.data?.accounts.find((a) => a.state === "pending" && a.app);
  if (half?.app && !opened && !refused && !again)
    return (
      <Screen key="half" title="Select the repositories" view={view} shows={{ ...shows, cargo: false }}>
        <p>GitHub made the app. Select the repositories there, then GitHub brings you back.</p>
        <div className="acts">
          <a id="onb-finish" className="big" href={half.app.manage}>
            Continue on GitHub
          </a>
          <Lite id="onb-again" onClick={() => setAgain(true)}>
            Start again
          </Lite>
          <Lite id="onb-have" onClick={() => setOpened(true)}>
            Use a token
          </Lite>
          {skip}
        </div>
        <ErrorLine id="onb-skip" />
      </Screen>
    );
  if (opened || refused || failed)
    return (
      <Screen key="field" title={title} view={view} shows={shows} first={`${save}-in`}>
        <PasteField
          id={save}
          label="GitHub token"
          secret
          help="The broker keeps the token. The sandbox of a task cannot see it."
          error={failed ? cap(st.detail || "The check of the token failed.") : ""}
          onSend={(token) => void act(save, () => post("api/onboarding/github", { token }))}
        />
        <div className="acts">
          <OutLink id="onb-open-again" className="lite" href={tokenPage(org || "")}>
            {failed || refused ? "Create a new token on GitHub" : "Open GitHub again"}
          </OutLink>
          {skip}
        </div>
        <ErrorLine id="onb-skip" />
      </Screen>
    );
  const start = "onb-app";
  return (
    <Screen key="open" title={title} view={view} shows={{ ...shows, cargo: false }}>
      <p>Select the repositories on GitHub. Then GitHub brings you back.</p>
      {org !== null && (
        <div className="paste">
          <label htmlFor="onb-org">Name of the organization</label>
          <Field id="onb-org" className="" placeholder="acme" spellCheck={false} value={org} onText={setOrg} />
        </div>
      )}
      <div className="acts">
        <BigAct
          id={start}
          onClick={() =>
            void act(
              start,
              () => {
                const name = (org || "").trim();
                if (org !== null && !isOwnerName(name)) throw new Error("Give the name of the organization.");
                return post<{ url: string }>("api/code-accounts/app", { org: name, from: "onboarding" });
              },
              { after: (r) => window.location.assign(r.url) },
            )
          }
        >
          Connect GitHub
        </BigAct>
        <Lite id="onb-org-on" onClick={() => setOrg(org === null ? "" : null)}>
          {org === null ? "For an organization" : "For my own repositories"}
        </Lite>
        <Lite id="onb-have" onClick={() => setOpened(true)}>
          Use a token
        </Lite>
        {skip}
      </div>
      <ErrorLine id={start} />
      <ErrorLine id="onb-skip" />
      {accounts.data?.problem && <p className="error">The last try did not succeed: {accounts.data.problem}</p>}
      <Note>{checksText}</Note>
      <Note>
        If you skip this step, it can read only public repositories, and it cannot push. You can connect GitHub later on
        the page Sign-ins and keys.
      </Note>
    </Screen>
  );
}

/** useStand gives the vehicles that are at the plane when the sign-in and the repositories are done. */
function useStand() {
  const { d } = useFlow();
  return { fuel: true, hose: true, cargo: stepOf(d, "github")?.state === "done" };
}
const run = "onb-run";
function useStartRun() {
  const goOn = useGo();
  return (program: string) =>
    void act(run, () => post("api/onboarding/first-run", { program })).then((ok) => ok && goOn(stop("run")));
}
/** useProgram gives the program for the first task, and a list when more than one has a sign-in. */
function useProgram(): [string, ReactNode] {
  const { d, s } = useFlow();
  const [selected, select] = useState("");
  const ready = connected(s);
  const program = ready.includes(selected) ? selected : firstProgram(d, s);
  return [program, ready.length > 1 && <ProgramChoice id="onb-program" of={ready} value={program} onValue={select} />];
}

export function Task() {
  const { d } = useFlow();
  const startRun = useStartRun();
  const [program, choice] = useProgram();
  return (
    <Screen title="Give it the first task" view="task" shows={{ ...useStand(), program }}>
      <p className="tasktext">{d.first_run_prompt}</p>
      <div className="acts">
        <BigAct id={run} onClick={() => startRun(program)}>
          Start the task
        </BigAct>
        {choice}
      </div>
      <ErrorLine id={run} />
      <Note>
        {choice ? "" : `${programName(program)} does it in a new sandbox. `}This uses a small part of your subscription.
      </Note>
    </Screen>
  );
}

export function Run() {
  const { d, s } = useFlow();
  const st = stepOf(d, "first_run") as Step;
  const now = d.first_run;
  const shows = useStand();
  const startRun = useStartRun();
  const [program, choice] = useProgram();
  useNext(st.state === "done", stop("done"), 900);
  if (!now) return null;
  const name = programName(now.program);
  const lines = now.output || [];
  if (st.state === "failed")
    return (
      <Screen
        key="fault"
        title="The first task did not end well"
        view="task"
        shows={{ ...shows, program: now.program }}
      >
        <p>{cap(st.detail || "The run failed").replace(/\.$/, "")}. You can start it again.</p>
        {lines.length > 0 && <RunLog id="onb-log" label="Output of the first task" lines={numbered(lines)} />}
        <div className="acts">
          <BigAct id={run} onClick={() => startRun(program)}>
            Run it again
          </BigAct>
          {choice}
        </div>
        <ErrorLine id={run} />
      </Screen>
    );
  const phase = runPhase(d, s);
  const ends = ["", "", ""];
  if (phase < 3) ends[phase] = seconds(now.seconds);
  return (
    <Screen key="run" title={`${name} works`} view="work" shows={{ ...shows, program: now.program }}>
      <Marks
        of={["The sandbox starts", "The agent writes its answer", "The result comes back"]}
        done={phase}
        ends={ends}
      />
      {lines.length > 0 && <p className="lastline">{lines[lines.length - 1]}</p>}
    </Screen>
  );
}

export function Done({ leave }: { leave: (to: string) => void }) {
  const { d } = useFlow();
  const now = d.first_run;
  const name = programName(now?.program || "");
  const said = d.first_run_file?.text;
  return (
    <Screen title={said || "Your first task is done"} look={said ? "said" : undefined} view="depart">
      <p>
        {said
          ? `These are the first words of ${name}. They are in hello.txt. Your first task is done.`
          : `${name} wrote the file hello.txt in a sandbox.`}
        {now && ` It took ${seconds(now.seconds)}.`}
      </p>
      <div className="acts">
        <Big id="onb-next-task" onClick={() => leave("#now/new")}>
          Give the next task
        </Big>
        <Lite id="onb-more" onClick={() => leave("#onboarding/more")}>
          Connect more
        </Lite>
      </div>
    </Screen>
  );
}

const faultTitles: Record<string, string> = {
  engine: "Docker is not ready",
  settings: "The settings are not complete",
  images: "The images are not ready",
  services: "A service does not run",
  sandbox_check: "The sandbox did not start",
};
/** FaultScreen is there while a check of this computer failed. It goes away when the check is good. */
export function FaultScreen({ step: st }: { step: Step }) {
  const { s, d } = useFlow();
  const again = "onb-check";
  const own = st.id === "sandbox_check";
  return (
    <Screen
      title={d.download ? "The download stopped" : faultTitles[st.id] || "A check of this computer failed"}
      view="fault"
      shows={{ program: connected(s)[0] || "" }}
    >
      <p>
        {cap(st.detail || "The check gave no reason").replace(/\.$/, "")}. Run the install command again on the Docker
        host{d.commands.folder && ", in the Groundcrew folder"}.{" "}
        {d.download ? "It continues where it stopped." : "It repairs only what is not complete."}
      </p>
      <CommandBox id="onb-copy" command={d.commands.install} />
      {own ? (
        <BigAct id={again} onClick={() => void act(again, () => post("api/settings/check"))}>
          Check again
        </BigAct>
      ) : (
        <Waits>This screen continues when the command {d.download ? "runs" : "ends"}.</Waits>
      )}
      <ErrorLine id={again} />
      <Lamps />
    </Screen>
  );
}
