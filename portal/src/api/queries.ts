import { keepPreviousData } from "@tanstack/react-query";
import { createContext, useContext } from "react";
import { keepCore } from "../lib/steps.ts";
import { ApiError, call, enc } from "./client.ts";
import { client, pollTime, useRead } from "./query.ts";
import type {
  Agents,
  Artifact,
  BrokerState,
  CodeAccounts,
  ConnectorCall,
  ConnectorDetail,
  ConnectorSummary,
  Job,
  Keys,
  Machines,
  Onboarding,
  OwnAgents,
  PageTask,
  PageTaskOutput,
  Platform,
  PlatformTask,
  Sessions,
  Settings,
  Skills,
  TaskRun,
  TranscriptStep,
} from "./types.ts";

// ---- The data of each page ----

let ahead = 0;
/** brokerTime is the time on the clock of the broker, between two states too. */
export const brokerTime = () => Date.now() + ahead;
export const useStateQuery = () =>
  useRead({
    queryKey: ["state"],
    queryFn: async () => {
      const s = await call<BrokerState>("api/state");
      ahead = +new Date(s.now) - Date.now();
      return s;
    },
    meta: { runs: (s: BrokerState) => !!s.lock?.locked },
    refetchInterval: pollTime,
  });

/** The state of the broker for all parts of the page. The frame of the portal gives it. */
export const StateContext = createContext<BrokerState | null>(null);
export function useBroker(): BrokerState {
  const s = useContext(StateContext);
  if (!s) throw new Error("no state of the broker");
  return s;
}

export type OnboardingData = Onboarding & {
  /** Groundcrew checks steps again that were complete (see keepCore). */
  checks?: boolean;
};
export const onboardingNow = () => client.getQueryData<OnboardingData>(["onboarding"]);
export const useOnboarding = () =>
  useRead({
    queryKey: ["onboarding"],
    queryFn: async () => keepCore(onboardingNow(), await call<Onboarding>("api/onboarding")),
    refetchInterval: pollTime,
    meta: { runs: (d: OnboardingData) => !!d.checks || d.steps.some((st) => st.state === "running") },
  });

/** The keys change at a sign-in or at an end time, so the page reads them each minute. */
export const useKeys = () =>
  useRead({ queryKey: ["keys"], queryFn: () => call<Keys>("api/keys"), refetchInterval: 60000 });

/** The code accounts. While GitHub did not answer all questions, the page reads them more often. */
export const useCodeAccounts = () =>
  useRead({
    queryKey: ["code-accounts"],
    queryFn: () => call<CodeAccounts>("api/code-accounts"),
    refetchInterval: pollTime,
    meta: {
      runs: (d: CodeAccounts) =>
        d.accounts.some(
          (a) => a.state === "checking" || a.state === "pending" || a.repos.some((r) => r.push === "unknown"),
        ),
    },
  });

/** The browsers and passkeys that are signed in. Polls while Add a device or a network change runs. */
export const useSessions = (poll = false) =>
  useRead({
    queryKey: ["sessions"],
    queryFn: () => call<Sessions>("api/sessions"),
    refetchInterval: (q) => (poll || q.state.data?.network?.work?.state === "running" ? 2000 : false),
  });

export const platformsNow = () => client.getQueryData<Platform[]>(["platforms"]);
export const usePlatforms = () =>
  useRead({
    queryKey: ["platforms"],
    queryFn: async () => {
      try {
        const list = await call<Platform[]>("api/platforms");
        // The broker gives no secret. If one came, it does not go into a field.
        for (const p of list)
          for (const c of p.page?.cards || []) for (const f of c.fields || []) if (f.secret) delete f.value;
        return list;
      } catch (e) {
        if (e instanceof ApiError && e.status === 404) return []; // no platforms in this broker
        throw e;
      }
    },
    refetchInterval: pollTime,
    meta: { runs: (l: Platform[]) => l.some((p) => p.connected && p.page?.cards?.some((c) => c.state === "running")) },
  });

export const machinesNow = () => client.getQueryData<Machines | false>(["macs"]);
/** The data is false when this broker has no machines. */
export const useMachines = () =>
  useRead({
    queryKey: ["macs"],
    queryFn: async (): Promise<Machines | false> => {
      try {
        return await call<Machines>("api/macs");
      } catch (e) {
        if (e instanceof ApiError && e.status === 404) return false;
        throw e;
      }
    },
    refetchInterval: pollTime,
  });

// ---- Tasks ----

export const useTaskList = () =>
  useRead({
    queryKey: ["tasks"],
    queryFn: async () => (await call<{ tasks: PageTask[] }>("api/tasks")).tasks,
    refetchInterval: pollTime,
  });

const isGone = (e: unknown) => e instanceof ApiError && e.status === 404;
/** A thing that the broker does not know does not come back: the page reads it one time. */
const pollUntilGone = (q: { state: { error: unknown } }) => (isGone(q.state.error) ? false : pollTime());

export interface OutputLine {
  n: number;
  text: string;
}
export interface TaskData {
  view: PageTask;
  /** The output lines, each one with its number. */
  rows: OutputLine[];
  /** The number of the last complete line. */
  last: number;
}
const outputKept = 2000; // as many lines as the broker keeps

/** readTask adds the new output lines to old. A line with no end yet has a number after last: the next answer replaces it. */
async function readTask(id: string, old: TaskData | undefined): Promise<TaskData> {
  const read = (n: number) => call<PageTaskOutput>(`api/tasks/${enc(id)}?after=${n}`);
  let after = old?.last ?? 0;
  let answer = await read(after);
  if (answer.lines < after) {
    // The broker started again and lost the last lines.
    after = 0;
    answer = await read(after);
  }
  const { output, first_line, lines, ...view } = answer;
  const kept = (old?.rows || []).filter((r) => r.n <= after);
  return {
    view,
    last: lines,
    rows: [...kept, ...output.map((text, i) => ({ n: first_line + i, text }))].slice(-outputKept),
  };
}
export function useTask(id: string) {
  const task = useRead({
    queryKey: ["task", id],
    queryFn: () => readTask(id, client.getQueryData<TaskData>(["task", id])),
    refetchInterval: pollUntilGone,
    meta: { runs: (t: TaskData) => t.view.state === "running" },
  });
  const gone = isGone(task.error);
  const jobs = useRead({
    queryKey: ["task-jobs", id],
    queryFn: async () => (await call<{ jobs: Job[] }>(`api/tasks/${enc(id)}/jobs`)).jobs,
    refetchInterval: pollUntilGone,
    enabled: !gone && !!task.data,
  });
  return {
    task: task.data,
    gone,
    error: gone ? null : task.error || (isGone(jobs.error) ? null : jobs.error),
    jobs: jobs.data,
  };
}

export interface IssueRef {
  platform: string;
  scope: string;
  id: string;
}
const issuePath = (t: IssueRef) => `api/platforms/${enc(t.platform)}/tasks/${enc(t.scope)}/${enc(t.id)}`;
const issueKey = (t: IssueRef) => [t.platform, t.scope, t.id];
export const runEnded = (r: TaskRun) => ["completed", "failed", "cancelled"].includes(r.status);

export function useIssue(t: IssueRef) {
  const q = useRead({
    queryKey: ["issue", ...issueKey(t)],
    queryFn: () => call<PlatformTask>(issuePath(t)),
    refetchInterval: pollUntilGone,
    meta: { runs: (d: PlatformTask) => d.runs.some((r) => !runEnded(r)) },
  });
  return { data: q.data, gone: isGone(q.error), error: isGone(q.error) ? null : q.error };
}

interface Transcript {
  steps: TranscriptStep[];
  last: number;
  /** The run ended before this read: there are no more steps. */
  all: boolean;
}
/** useTranscript reads the new steps of an open run. A run that ended is read one more time. */
export const useTranscript = (t: IssueRef, r: TaskRun, open: boolean) =>
  useRead({
    queryKey: ["transcript", ...issueKey(t), r.id],
    queryFn: async (): Promise<Transcript> => {
      const old = client.getQueryData<Transcript>(["transcript", ...issueKey(t), r.id]);
      if (old?.all) return old;
      const d = await call<{ steps: TranscriptStep[]; last: number }>(
        `${issuePath(t)}/runs/${enc(r.id)}?after=${old?.last ?? 0}`,
      );
      return { steps: [...(old?.steps || []), ...d.steps], last: d.last, all: runEnded(r) };
    },
    enabled: open,
    refetchInterval: (q) => (q.state.data?.all ? false : pollTime()),
  });

// ---- Artifacts, connectors, settings ----

export const useArtifacts = () =>
  useRead({
    queryKey: ["artifacts"],
    queryFn: () => call<{ on: boolean; artifacts: Artifact[] | null }>("api/artifacts"),
    refetchInterval: 5000,
  });

export function useConnectors(q: string, way: string, enabled = true) {
  // The connected services also have those that need no account: the list must not end before the last one.
  const p = new URLSearchParams({ limit: way === "connected" ? "200" : "60" });
  if (q) p.set("q", q);
  if (way === "connected") p.set("connected", "1");
  else if (way) p.set("way", way);
  return useRead({
    queryKey: ["connectors", String(p)],
    queryFn: () => call<{ total: number; items: ConnectorSummary[] }>(`api/connectors?${p}`),
    placeholderData: keepPreviousData,
    enabled,
    meta: { own: true },
  });
}
/** poll: the page shows each new call at once. */
export const useConnectorCalls = (poll = false) =>
  useRead({
    queryKey: ["connector-calls"],
    queryFn: async () => (await call<{ calls: ConnectorCall[] | null }>("api/connectors/log")).calls || [],
    refetchInterval: poll ? pollTime : false,
    meta: { own: true },
  });
/** The agents that Groundcrew knows, by workspace. */
export const useAgents = () =>
  useRead({ queryKey: ["agents"], queryFn: () => call<Agents>("api/agents"), refetchInterval: 30000 });
/** The own agents. The data is null when this broker has no API for them. */
export const useOwnAgents = (poll = false) =>
  useRead({
    queryKey: ["own-agents"],
    queryFn: async (): Promise<OwnAgents | null> => {
      try {
        return await call<OwnAgents>("api/own-agents");
      } catch (e) {
        if (isGone(e)) return null;
        throw e;
      }
    },
    refetchInterval: poll ? 2000 : pollTime,
  });
export const useConnector = (service: string) =>
  useRead({
    queryKey: ["connector", service],
    queryFn: () => call<ConnectorDetail>(`api/connectors/${enc(service)}`),
    meta: { own: true },
  });

/** checkRuns tells that a check runs: then the page reads again after 2 seconds. */
export const useSettings = (checkRuns: (s: Settings | undefined) => boolean = () => false) =>
  useRead({
    queryKey: ["settings"],
    queryFn: () => call<Settings>("api/settings"),
    refetchInterval: (q) => (checkRuns(q.state.data) ? 2000 : false),
    meta: { own: true },
  });
/** The data is false when this broker has no tool skills. */
export const useSkills = () =>
  useRead({
    queryKey: ["skills"],
    queryFn: async (): Promise<Skills | false> => {
      try {
        return await call<Skills>("api/skills");
      } catch (e) {
        if (isGone(e)) return false;
        throw e;
      }
    },
    meta: { own: true },
  });
