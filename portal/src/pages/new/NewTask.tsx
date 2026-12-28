import type { FormEvent, KeyboardEvent, ReactNode } from "react";
import { post } from "../../api/client.ts";
import { type OnboardingData, useBroker, useOnboarding } from "../../api/queries.ts";
import { load } from "../../api/query.ts";
import type { Login } from "../../api/types.ts";
import { act } from "../../lib/actions.ts";
import { programLabel, programName } from "../../lib/format.ts";
import { closeNewTask, newTask, noTask } from "../../lib/new-task.ts";
import { connected } from "../../lib/programs.ts";
import { href } from "../../lib/route.ts";
import { stepOf } from "../../lib/steps.ts";
import { useStore } from "../../lib/store.ts";
import { ActButton, byID, ErrorLine } from "../../ui/actions.tsx";
import type { TagKind } from "../../ui/basics.tsx";
import { Drawer } from "../../ui/Drawer.tsx";
import { Area, Field } from "../../ui/fields.tsx";
import { CommandBox } from "../../ui/output.tsx";

/** NewTask is the form for a task of the portal. It opens over each page. */
export function NewTask() {
  const { open } = useStore(newTask);
  return (
    <Drawer open={open} title="New task" onClose={closeNewTask}>
      <TaskForm />
      <OtherWays />
    </Drawer>
  );
}

/** noGitHubToken: there is no token. A token that GitHub refused is there: the page Now shows its fault. */
function noGitHubToken(d: OnboardingData | undefined) {
  const st = d && stepOf(d, "github");
  return !!st && ["todo", "skipped"].includes(st.state) && !st.source;
}
/** useText tells when a program used most of a limit: the person can select a different one. */
function useText(l: Login | undefined): string {
  const w = l?.usage?.windows?.toSorted((a, b) => b.used_percent - a.used_percent)[0];
  if (!l || !w || w.used_percent < 80) return "";
  return `${programLabel(l.program)} used ${Math.round(w.used_percent)}% of its ${w.name}.`;
}

function TaskForm() {
  const s = useBroker();
  const { data: d } = useOnboarding();
  const { text, program: selected, repo, ref } = useStore(newTask);
  const ready = connected(s);
  const program = ready.includes(selected) ? selected : ready[0] || "";
  const set = (k: keyof typeof noTask) => (t: string) => newTask.set((n) => ({ ...n, [k]: t }));
  const run = () =>
    act("task-run", () => post("api/tasks", { program, prompt: text.trim(), repo: repo.trim(), ref: ref.trim() }), {
      done: "The task starts.",
      after: async () => {
        // A person who closed the form before the answer stays on the page.
        if (newTask.get().open) window.location.hash = href("now");
        newTask.set({ ...noTask, open: false });
        await load();
      },
      // After a good start the form is gone: the button that opens it has the focus.
      focus: () =>
        newTask.get().open
          ? byID("task-run")
          : [...document.querySelectorAll<HTMLElement>("button.new-task")].find((e) => e.offsetParent),
    });
  const send = (ev: FormEvent | KeyboardEvent) => {
    ev.preventDefault();
    if (program) void run();
  };
  const used = useText(s.logins.find((l) => l.program === program));
  return (
    <form className="stack task" onSubmit={send}>
      <div className="set">
        <label htmlFor="task-prompt">What must the agent do?</label>
        <Area
          id="task-prompt"
          rows={5}
          placeholder="Fix the failing test and open a pull request"
          value={text}
          onText={set("text")}
          onKeyDown={(ev) => ev.key === "Enter" && (ev.metaKey || ev.ctrlKey) && send(ev)}
        />
      </div>
      {program ? (
        <fieldset className="set">
          <legend>Agent program</legend>
          <div className="opts">
            {ready.map((p) => (
              <button
                key={p}
                type="button"
                id={`task-program:${p}`}
                data-program={p}
                aria-pressed={p === program}
                onClick={() => set("program")(p)}
              >
                <i className="fin" />
                {programName(p)}
              </button>
            ))}
          </div>
          {used && <p className="sub">{used}</p>}
        </fieldset>
      ) : (
        <p>
          Connect Claude or Codex in{" "}
          <a id="start-setup" href={href("settings", "setup")}>
            Setup
          </a>{" "}
          first.
        </p>
      )}
      <Text id="task-repo" label="Repository (optional)" placeholder="owner/name" value={repo} onText={set("repo")}>
        The sandbox clones it from GitHub. Changes that you did not push are not there.
        {noGitHubToken(d) && " There is no GitHub token: only public repositories, and no push or pull request."}
      </Text>
      <Text
        id="task-ref"
        label="Branch, tag or commit (optional)"
        placeholder="The default branch"
        value={ref}
        onText={set("ref")}
      />
      <div className="bar">
        <ActButton id="task-run" className="main" disabled={!program} submit>
          Run
        </ActButton>
        <button type="button" onClick={closeNewTask}>
          Cancel
        </button>
      </div>
      <ErrorLine id="task-run" />
    </form>
  );
}

interface TextProps {
  id: string;
  label: string;
  placeholder: string;
  value: string;
  onText: (t: string) => void;
  children?: ReactNode;
}
const Text = ({ id, label, children, ...more }: TextProps) => (
  <div className="set">
    <label htmlFor={id}>{label}</label>
    <Field id={id} type="text" spellCheck={false} aria-describedby={children ? `${id}-help` : undefined} {...more} />
    {children && (
      <p className="sub" id={`${id}-help`}>
        {children}
      </p>
    )}
  </div>
);

const installed: [TagKind, string] = ["run", "Installed"];
const notInstalled: [TagKind, string] = ["", "Not installed"];
const notKnown: [TagKind, string] = ["", "Not known"];

/** Way is a way to give a task that needs an installation. */
const Way = ({
  title,
  state: [kind, word],
  children,
}: {
  title: string;
  state: [TagKind, string];
  children: ReactNode;
}) => (
  <div className="set way">
    <h3>
      {title} <span className={`tag ${kind}`}>{word}</span>
    </h3>
    {children}
  </div>
);
function OtherWays() {
  const { data: d } = useOnboarding();
  const cli = !d ? notKnown : d.client?.cli ? installed : notInstalled;
  const skill: [TagKind, string] = !d
    ? notKnown
    : !d.client?.skill
      ? notInstalled
      : d.client.skill === d.client.skill_current
        ? installed
        : ["wait", "Old"];
  return (
    <details className="ways">
      <summary>From a terminal, or from your coding agent</summary>
      <Way title="From a terminal" state={cli}>
        {cli === notInstalled && d?.commands.cli && (
          <>
            <CommandBox id="copy-cli" command={d.commands.cli} />
            <p className="sub">
              Run it one time on the Docker host{d.commands.folder && ", in the Groundcrew folder"}. It installs the
              command groundcrew.
            </p>
          </>
        )}
        <CommandBox id="copy-run" command='groundcrew run "Fix the failing test and open a pull request"' />
        <p className="sub">
          Run it in the folder of a GitHub repository. The same command with <code>--task</code> continues a task.
        </p>
      </Way>
      <Way title="From your coding agent" state={skill}>
        <CommandBox id="copy-skill" command="groundcrew skill install" />
        <p className="sub">
          It installs the skill groundcrew for Claude Code and Codex on this computer. Then say to your agent: "Give
          this task to Groundcrew."
        </p>
      </Way>
    </details>
  );
}
