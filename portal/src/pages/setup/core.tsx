import { useState } from "react";
import { post } from "../../api/client.ts";
import type { OnboardingData } from "../../api/queries.ts";
import { useBroker } from "../../api/queries.ts";
import type { Step } from "../../api/types.ts";
import { cap, programName, seconds } from "../../lib/format.ts";
import { endText, reposLine } from "../../lib/github.ts";
import { connected, firstPrograms } from "../../lib/programs.ts";
import { href } from "../../lib/route.ts";
import { stepDo } from "../../lib/step-action.ts";
import { partSteps, stepOf } from "../../lib/steps.ts";
import { ActButton } from "../../ui/actions.tsx";
import { CommandBox, numbered, RunLog } from "../../ui/output.tsx";
import { ProgramChoice } from "../../ui/ProgramChoice.tsx";
import { StepRow, stepLook } from "../../ui/StepRow.tsx";
import { LoginRow } from "../access/LoginRow.tsx";

// The five rows of the core part.

type Row = { d: OnboardingData };
const none: Step = { id: "", part: "core", who: "groundcrew", state: "todo" };
const step = (d: OnboardingData, id: string) => stepOf(d, id) || { ...none, id };

/** terminalStep is the first step on the Docker host that is not done. */
export const terminalStep = (d: OnboardingData) =>
  partSteps(d, "core").find((st) => st.who === "terminal" && st.state !== "done");

export const CoreRows = ({ d }: Row) => (
  <>
    <InstalledRow d={d} />
    <SandboxRow d={d} />
    <ConnectRow d={d} />
    <GitHubRow d={d} />
    <FirstRunRow d={d} />
  </>
);

function InstalledRow({ d }: Row) {
  const st = terminalStep(d);
  const engine = d.engine ? ` ${d.engine.name}. This engine was ${d.engine.tested ? "tested." : "not tested."}` : "";
  const row = { id: "installed", name: "Installed", doer: "Terminal" };
  if (!st) return <StepRow {...row} look={stepLook("done")} subs={[`Version ${d.version}.${engine}`]} />;
  return (
    <StepRow {...row} look={stepLook(st.state)} now subs={[st.detail, "On the Docker host:"]}>
      <CommandBox id="onb-copy" command={d.commands.install} />
    </StepRow>
  );
}

function SandboxRow({ d }: Row) {
  const loads = d.download?.state === "running" && step(d, "images");
  const st = loads ? { ...loads, id: "sandbox_check" } : step(d, "sandbox_check");
  const failed = st.state === "failed";
  const sub =
    st.state === "done"
      ? "A sandbox with no network started. Each program gave its version."
      : st.state === "running" && !loads
        ? "Each program starts in a sandbox. This can take one minute."
        : st.detail && cap(st.detail);
  return (
    <StepRow id={st.id} name="Sandbox check" doer="Groundcrew" look={stepLook(st.state)} now={failed} subs={[sub]}>
      {failed && (
        <p className="sub">
          Correct the cause. Then go to <a href="#settings/health">Versions and health</a> and select “Check now”.
        </p>
      )}
    </StepRow>
  );
}

function ConnectRow({ d }: Row) {
  const s = useBroker();
  const st = step(d, "sign_in");
  const open = d.next === st.id;
  const sub =
    st.state === "done"
      ? connected(s)
          .map((p) => `${programName(p)}: OK`)
          .join(", ")
      : "One program is sufficient. You can add the other one later.";
  return (
    <StepRow id={st.id} name="Connect a program" doer="You" look={stepLook(st.state, open)} now={open} subs={[sub]}>
      {open &&
        firstPrograms.map((p) => {
          const l = s.logins.find((x) => x.program === p);
          return l && <LoginRow key={p} login={l} name={programName(p)} />;
        })}
    </StepRow>
  );
}

/** GitHubRow opens the page of the code accounts: one place connects, changes and removes them. */
function GitHubRow({ d }: Row) {
  const st = step(d, "github");
  const open = d.next === st.id && st.state !== "running";
  const row = { id: st.id, name: "GitHub", doer: "You", look: stepLook(st.state, open) };
  if (st.state === "running") return <StepRow {...row} subs={[st.detail]} />;
  const connect = (main: boolean, text = "Connect GitHub") => (
    <a className={main ? "btn main" : "btn"} id="onb-github" href={href("access", "connect")}>
      {text}
    </a>
  );
  if (st.state === "skipped")
    return (
      <StepRow {...row} subs={["The agents cannot clone private repositories and cannot push."]}>
        <div className="bar">{connect(false)}</div>
      </StepRow>
    );
  if (st.state === "done")
    return (
      <StepRow
        {...row}
        subs={[
          st.detail || (d.github?.way ? "The GitHub App works." : "GitHub accepts the token."),
          reposLine(d.github),
          st.detail ? "" : endText(d.github),
        ]}
      >
        <div className="bar">
          <a className="btn small" id="onb-github" href={href("access")}>
            Open the accounts
          </a>
        </div>
      </StepRow>
    );
  const failed = st.state === "failed";
  return (
    <StepRow
      {...row}
      now={open}
      subs={[
        st.detail ? (
          <span key="detail" className={failed ? "error" : ""}>
            {cap(st.detail)}
          </span>
        ) : (
          !open && "You can skip this step."
        ),
      ]}
      errors={open || failed ? ["onb-skip"] : []}
    >
      {(open || failed) && (
        <>
          <p className="sub">
            With an account, the agents can clone and push your repositories. You select the repositories on GitHub.
          </p>
          <div className="bar">
            {failed || st.detail ? (
              <a className="btn main" id="onb-github" href={href("access")}>
                Open the account
              </a>
            ) : (
              connect(true)
            )}
            <ActButton
              id="onb-skip"
              onClick={() =>
                void stepDo("onb-skip", () => post("api/onboarding/github", { skip: true }), "The step is skipped.")
              }
            >
              Skip
            </ActButton>
          </div>
        </>
      )}
    </StepRow>
  );
}

function FirstRunRow({ d }: Row) {
  const s = useBroker();
  const [selected, select] = useState("");
  const st = step(d, "first_run");
  const { first_run: run, first_run_file: file } = d;
  const open = d.next === st.id;
  const running = st.state === "running";
  const ready = connected(s);
  const last = run?.program || "";
  const first = ready.includes(last) ? last : ready[0] || last;
  const program = ready.includes(selected) ? selected : first;
  const result =
    run &&
    [programName(run.program), seconds(run.seconds), run.exit_code !== null && `exit code ${run.exit_code}`]
      .filter(Boolean)
      .join(", ");
  return (
    <StepRow
      id={st.id}
      name="First run"
      doer="You"
      look={stepLook(st.state, open)}
      now={open && !running}
      subs={[st.state === "failed" && <span className="error">{cap(st.detail || "The run failed.")}</span>, result]}
      errors={open || run ? ["onb-run"] : []}
    >
      {(open || run) && (
        <>
          <p className="prompt">{run ? run.prompt : d.first_run_prompt}</p>
          {run &&
            (run.output?.length ? (
              <RunLog id="onb-log" label="Output of the first run" lines={numbered(run.output)} />
            ) : (
              <p className="sub">
                {running ? "The sandbox starts. The output comes here." : "The run gave no output."}
              </p>
            ))}
          {st.state === "done" && file && (
            <p className="made">
              {file.name} is in the work folder ({file.bytes} bytes)
            </p>
          )}
          {!running && (
            <div className="bar">
              {ready.length > 1 && <ProgramChoice id="onb-program" of={ready} value={program} onValue={select} />}
              <ActButton
                id="onb-run"
                className={st.state === "done" ? "" : "main"}
                onClick={() =>
                  void stepDo("onb-run", () => post("api/onboarding/first-run", { program }), "The first run starts.")
                }
              >
                {run ? "Run it again" : "Run"}
              </ActButton>
            </div>
          )}
        </>
      )}
    </StepRow>
  );
}

/**
 * CoreRow is the core part in one row when it is complete. Its button shows the rows of the
 * steps: to run the first run again, or to open the GitHub accounts.
 */
export function CoreRow({ d, number, rows, onRows }: Row & { number: string; rows: boolean; onRows: () => void }) {
  const run = d.first_run;
  const wrote = run && `First run: ${programName(run.program)} wrote the file in a sandbox in ${seconds(run.seconds)}.`;
  return (
    <StepRow id="core" name="Core is complete" look={stepLook("done")} subs={[wrote, number]}>
      <div className="bar">
        <button type="button" id="onb-steps" className="small" aria-expanded={rows} onClick={onRows}>
          {rows ? "Hide the steps" : "Show the steps"}
        </button>
      </div>
    </StepRow>
  );
}
