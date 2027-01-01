// The answers of the broker API (docs/api.md). A time is an ISO text; the zero time
// of Go starts with "0001".

export interface Label {
  kind: string;
  platform?: string;
  issue?: string;
  title?: string;
  status?: string;
  url?: string;
  agent?: string;
  workspace?: string;
  workspace_id?: string;
  issue_id?: string;
  task?: string;
}

export interface Run {
  id: string;
  program: string;
  state: "starting" | "running" | "stopping";
  since: string;
  can_stop: boolean;
  /** The last step of the agent, for example "Runs npm test", and its time. */
  step?: string;
  step_at?: string;
}

export interface Sandbox {
  key_id: string;
  label: Label;
  state: string;
  last?: string;
  old: boolean;
  runs: Run[];
  can_delete: boolean;
}

export interface Job {
  id: string;
  label: Label;
  os?: string;
  host?: string;
  state: "running" | "queued" | "passed" | "failed" | "cancelled" | "lost";
  cmd: string;
  queued: string;
  started?: string;
  ended?: string;
  timeout_s: number;
  position?: number;
  attempt?: number;
  fault?: string;
  error?: string;
  exit_code?: number;
}

export interface MachineState {
  name: string;
  os?: string;
  online: boolean;
  busy: boolean;
  vm_on: boolean;
  /** How many jobs, and how many test plans, can run at the same time. */
  places: number;
  plans: number;
  jobs?: Job[];
  note?: {
    health?: { free_kb: number; procs: number; proc_limit: number; at: string };
    fault?: string;
    fault_at?: string;
    no_image?: boolean;
  };
  fault_text?: string;
  cool?: boolean;
  /** The machine started again with no token, and waits for the person. */
  asks?: MachineAsk[];
}
/** One start of a machine that asks. The log of the machine has the same code. */
export interface MachineAsk {
  id: string;
  code: string;
  since: string;
}

export interface Usage {
  plan?: string;
  windows: { group?: string; name: string; used_percent: number; resets: string }[] | null;
  limited?: boolean;
  checked: string;
  error?: string;
}

export interface Login {
  program: string;
  kind: string;
  state: string;
  last_refresh?: string;
  error?: string;
  since?: string;
  ends?: string;
  help?: string;
  can_sign_in: boolean;
  /** The install could not get the program: the sandbox does not have it. */
  missing?: boolean;
  signing_in: boolean;
  sign_in_error?: string;
  sign_in_code?: string;
  sign_in_link?: string;
  sign_in_paste?: boolean;
  device?: boolean;
  usage?: Usage;
}

export interface BackupResult {
  time: string;
  ok: boolean;
  error: string;
  bytes?: number;
  stale: boolean;
}

export interface Limits {
  blocks: { program: string; reason?: string; since: string; until: string; guess?: boolean }[];
  waits: {
    key_id: string;
    key: { platform: string; agent_id: string; kind: string; parent_id: string };
    program: string;
    since: string;
  }[];
}

export interface UpdateNote {
  result?: string;
  at?: string;
  runs: number;
  reason?: string;
  version?: string;
  agent?: string;
  agent_at?: string;
}

interface AudioUse {
  voice_chars: number;
  sounds: number;
  music: number;
}

/** GET api/state */
export interface Upgrades {
  programs: Record<string, { version: string; state?: string; check?: string; cause?: string; returned?: string }>;
  offers: Record<
    string,
    {
      version: string;
      note?: string;
      fixed?: string;
      wait?: string;
      manual_below?: string;
      decide_note?: string;
      unknown?: boolean;
    }
  > | null;
  can: boolean;
  command: string;
  automatic: boolean;
  gc_automatic?: boolean;
  busy?: string;
  gc_busy?: string;
  checking?: boolean;
  checked?: string;
  error?: string;
  failure?: string;
  log?: string;
  last_change?: string;
  by_self?: boolean;
  gc_last_change?: string;
  gc_by_self?: boolean;
  gc_last_runs?: number;
  gc_last_note?: string;
  gc_returned?: string;
  gc_returned_reason?: string;
  gc_returned_log?: string;
  gc_refused?: string;
  gc_refused_reason?: string;
  gc_refused_log?: string;
  gc_held?: string;
  gc_needs_decision?: boolean;
  gc_planned_at?: string;
  gc_waiting_runs?: number;
  gc_active_runs?: number;
}
export interface LockWait {
  key_id: string;
  program: string;
  label: Label;
  since: string;
}

export interface LockState {
  locked: boolean;
  needs_setup?: boolean;
  mode: string;
  on_disk?: boolean;
  host_save?: boolean;
  since?: string;
  timed_out?: boolean;
  host_error?: string;
  host_error_detail?: string;
  can_type_secret: boolean;
  has_recovery?: boolean;
  recovery_at?: string;
  recovery_remind?: boolean;
  attempts_left?: number;
  retry_after_seconds?: number;
  command?: string;
  setup_command?: string;
  waits: LockWait[];
}

export interface BrokerState {
  upgrades?: Upgrades;
  now: string;
  started: string;
  version: string;
  backup?: { on: boolean; error: string; backup: BackupResult; restore_test: BackupResult };
  doctor?: { on: boolean; time: string; ok: boolean; problems: string[]; stale: boolean };
  faults: { id: string; at: string; label: Label; text: string }[];
  code_needs?: CodeNeed[];
  sandboxes: Sandbox[];
  platforms?: Record<string, string>;
  macs: MachineState[];
  queue: Job[];
  last_jobs: Job[];
  logins: Login[];
  page_url: string;
  audio_on: boolean;
  connectors_on?: boolean;
  audio_limit: AudioUse;
  audio: { label: Label; used: AudioUse }[];
  test_accounts: string[];
  mobbin: { state: "off" | "ok" | "none" | "ended"; error?: string; connected?: string; page_url?: string };
  limits?: Limits;
  lock?: LockState;
  clean_up: boolean;
  update?: UpdateNote;
  log: { at: string; text: string }[];
}

export type StepState = "ask" | "done" | "todo" | "running" | "failed" | "skipped" | "old";

export interface Step {
  id: string;
  part: string;
  who: "terminal" | "groundcrew" | "person";
  state: StepState;
  detail?: string;
  say?: string;
  do?: string;
  output?: string;
  source?: "page" | "file" | "";
  /** The action of the page that does the step: the setup helper adds an adapter. */
  act?: "add_adapter";
  /** The bytes of a download. */
  progress?: { done: number; total: number };
}

export interface FirstRun {
  task: string;
  program: string;
  prompt: string;
  state: string;
  seconds: number;
  exit_code: number | null;
  error?: string;
  output?: string[];
}

/** GET api/onboarding */
export interface Onboarding {
  version: string;
  engine: { name: string; tested: boolean } | null;
  next: string | null;
  steps: Step[];
  first_run: FirstRun | null;
  /** The task of the first run, for the time before it. */
  first_run_prompt: string;
  first_run_file: { name: string; bytes: number; text?: string } | null;
  client: { cli: string; skill: string; skill_current: string } | null;
  addresses?: string[];
  mac: { name: string; film?: boolean } | null;
  /** True while the onboarding (one step for each screen) is open. */
  flow?: boolean;
  /** What GitHub told about the shared GitHub token. null: no token, or no good answer of GitHub. */
  github?: GitHubToken | null;
  commands: Commands;
  /** The download of the sandbox image of a new installation. null: there is none. */
  download?: Download | null;
}

export interface Download {
  percent: number;
  state: "running" | "stopped";
}

/** The commands of the Docker host. A release has the command groundcrew, the repository has scripts. */
export interface Commands {
  install: string;
  update: string;
  open: string;
  /** Installs the command groundcrew. Empty: a release has it already. */
  cli: string;
  /** The commands run in the repository folder. */
  folder: boolean;
}

/** GitHubToken is what GitHub told about the shared GitHub token. It has no token. */
export interface GitHubToken {
  /** app: a GitHub App. Not there: a token. */
  way?: "app";
  login?: string;
  /** The end time of the token. null: no end, or GitHub did not tell it. */
  ends: string | null;
  ends_soon: boolean;
  /** GitHub gave the list of the repositories. */
  repos_known: boolean;
  /** The first names (owner/name), 20 at most. */
  repos: string[];
  repo_count: number;
  more_repos: boolean;
}

/** One browser that is signed in. */
export interface BrowserSession {
  id: string;
  browser: string;
  method?: string;
  from?: string;
  address?: string;
  signed_in: string;
  last_use: string;
  /** The session of this browser. */
  current: boolean;
}
/** One registered WebAuthn passkey (public key metadata only). */
export interface PasskeyView {
  id: string;
  name: string;
  rp_id: string;
  added: string;
  last_use?: string;
}
/** Helper job state for the portal's home-network toggle. */
export interface NetworkWork {
  action: string;
  state: "running" | "failed";
  text: string;
  output?: string;
  done?: number;
  total?: number;
}
/** Home-network reachability and QR address settings. */
export interface NetworkInfo {
  open: boolean;
  one_container: boolean;
  helper: boolean;
  port: number;
  addresses: string[];
  qr_url_base: string;
  command: string;
  docker_run?: string;
  work?: NetworkWork | null;
}
/** GET api/sessions. open: the portal has --admin-open, so it has no sessions. */
export interface Sessions {
  open: boolean;
  sessions: BrowserSession[];
  passkeys?: PasskeyView[];
  passkey_eligible?: boolean;
  passkey_rpid?: string;
  network?: NetworkInfo;
}
/** GET api/sign-in/options */
export interface SignInOptions {
  open: boolean;
  passkey: boolean;
  passkey_eligible: boolean;
}
/** POST api/sign-in/request */
export interface PairRequest {
  code: string;
  secret: string;
  expires_in: number;
}
/** POST api/sign-in/poll */
export interface PairPoll {
  state: "waiting" | "refused" | "expired" | "signed_in";
}
/** POST api/sign-in/requests/check and permit */
export interface PairCheck {
  code?: string;
  browser: string;
  address: string;
}
/** POST api/link with qr: true */
export interface QRLink {
  url: string;
  address?: string;
  qr?: string;
  expires_in?: number;
}

/** One row of the page Keys. It has no value of a key. */
export interface KeyRow {
  id: string;
  title: string;
  /** Who can use it. */
  who: string;
  kept: "store" | "connector" | "adapter" | "machine" | "file";
  state: "ok" | "ending" | "ended" | "fault";
  ends: string | null;
  /** Why there is no end time. */
  ends_text?: string;
  since: string | null;
  /** A sentence for the bar at the top of each page. */
  warn?: string;
  /** The page of the portal where the owner changes the key, for example "connectors/linear". */
  page: string;
}
/** GET api/keys */
export interface Keys {
  store: {
    title: string;
    place: string;
    encrypted: boolean;
    count: number;
    error?: string;
    key_mode?: string;
    key_place?: string;
    key_tag?: string;
    has_recovery?: boolean;
    recovery_at?: string;
    recovery_remind?: boolean;
    can_type_secret?: boolean;
  };
  keys: KeyRow[];
  /** The files in secrets/ that the person can delete: the secret store has their secrets. */
  hand_files: string[];
  tools_error?: string;
}

export interface CardField {
  id: string;
  label: string;
  help?: string;
  secret?: boolean;
  check?: boolean;
  value?: string;
  placeholder?: string;
}

export interface CardAction {
  id: string;
  text: string;
  look?: "main" | "danger" | "";
  form?: boolean;
  confirm?: string;
  ends_runs?: boolean;
}

export interface CardTable {
  title?: string;
  heads?: string[] | null;
  rows?: { cells?: string[] | null; note?: string; bad?: boolean }[] | null;
}

export interface CardLine {
  text: string;
  kind?: string;
  url?: string;
}

export interface Card {
  id: string;
  title: string;
  who: string;
  state: StepState;
  tag?: string;
  rev?: string;
  lines?: CardLine[];
  tables?: CardTable[];
  fields?: CardField[];
  actions?: CardAction[];
}

/** One entry of GET api/platforms */
export interface Platform {
  name: string;
  title: string;
  connected: boolean;
  away_since?: string;
  runs: number;
  page?: { cards?: Card[] };
  /** The job of the setup helper for the adapter of this platform. */
  adapter?: { action: "add" | "remove"; state: "running" | "failed"; text: string; done?: number; total?: number };
  /** The setup helper can remove the adapter. */
  can_remove?: boolean;
  /** old: the name that a list from before has for the agent. */
  agents?: { ref: string; old?: string; name: string; scope?: string }[];
}

export type LimitName = "cpu" | "memory_mb" | "disk_gb" | "jobs" | "plans" | "lanes";

export interface Machine {
  name: string;
  os?: string;
  env?: boolean;
  saved?: boolean;
  address?: string;
  agents?: string[];
  limits?: Partial<Record<LimitName, number>>;
  base?: Partial<Record<LimitName, number>>;
  steps?: Step[];
  film?: string | null;
  old_agent?: boolean;
  /** The host agent has its token in a file. A new join command moves it. */
  token_on_disk?: boolean;
  code_until?: string | null;
}

/** GET api/macs */
export interface Machines {
  env_agents?: string[];
  macs?: Machine[];
}

export interface PageTask {
  task: string;
  program: string;
  prompt: string;
  repo: string;
  ref: string;
  state: string;
  started: string;
  ended?: string;
  seconds: number;
  exit_code: number | null;
  error: string;
  runs: number;
  stopping: boolean;
}

export interface PageTaskOutput extends PageTask {
  output: string[];
  first_line: number;
  lines: number;
}

export interface TaskRun {
  id: string;
  agent?: string;
  status: string;
  from: string;
  text?: string;
  error?: string;
  queued: string;
  started?: string;
  ended?: string;
}

export interface TranscriptStep {
  n: number;
  at?: string;
  kind: string;
  tool?: string;
  text: string;
}

/** GET api/platforms/{name}/tasks/{scope}/{task} */
export interface PlatformTask {
  label: Label;
  runs: TaskRun[];
  jobs: Job[];
  error?: string;
}

export interface Artifact {
  id: string;
  title: string;
  type: string;
  url: string;
  working: boolean;
  waiting: number;
  changed: string;
  label?: Label;
}

export type ConnectorWay = "ready" | "key" | "oauth_app";
export type ConnectorLevel = "read" | "write" | "all";

/** Who can use a service: all agents, or those of the scopes and of the list. */
export interface Access {
  all: boolean;
  scopes: { platform: string; scope: string }[];
  agents: { platform: string; scope?: string; agent: string }[];
}

/** A repository of a code account. push: can the account push to it. unknown: GitHub did not answer yet. */
export interface CodeRepo {
  name: string;
  push: "yes" | "no" | "unknown";
  /** The owner selected this account for the repository. */
  selected: boolean;
}
/** One code account (GET api/code-accounts): an account of GitHub with the repositories that it reaches. */
export interface CodeAccount {
  id: string;
  platform: string;
  way: "token" | "app";
  /** The user or the organization whose repositories it reaches. */
  owner: string;
  login?: string;
  /** pending: a GitHub App with no repositories yet. */
  state: "ok" | "pending" | "checking" | "ended" | "fault";
  detail?: string;
  /** page: the secret store. file: the token file secrets/gh_pat. agents: the token files of single agents. */
  source: "page" | "file" | "agents";
  agents?: string[];
  ends: string | null;
  ends_soon: boolean;
  added: string | null;
  /** The first ones, 20 at most. */
  repos: CodeRepo[];
  repo_count: number;
  more_repos: boolean;
  repos_known: boolean;
  access: Access;
  app?: { name: string; manage: string; settings: string };
}
export interface CodeAccounts {
  accounts: CodeAccount[];
  /** Why the last connection of a GitHub App failed. */
  problem?: string;
}
/** A repository to which an agent could not push. account: it can push there, but the agent cannot use it. */
export interface CodeNeed {
  id: string;
  repo: string;
  owner: string;
  agent: string;
  at: string;
  account?: string;
}

export interface ConnectorSummary {
  service: string;
  name: string;
  categories?: string[];
  auth_types?: string[];
  actions: number;
  connected: boolean;
  account?: string;
  way: ConnectorWay;
  level: ConnectorLevel;
  access: Access;
  /** The service is an MCP server that the owner added. */
  mcp?: { url: string; auth: "none" | "key" | "oauth"; header?: string; read_at?: string; fault: boolean };
}

/** One agent of a group. ref is its name for a machine; old is a name from before that still matches. */
export interface Agent {
  agent: string;
  name: string;
  ref: string;
  old?: string;
  /** The skills of the tools that its next run gets. */
  skills: string[];
}
/** The agents of a workspace, of a repository, or of this computer. */
export interface AgentGroup {
  platform: string;
  /** The title of the platform. */
  title: string;
  scope: string;
  name: string;
  /** The owner can select the group: then its later agents are in it too. */
  whole: boolean;
  agents: Agent[];
}
/** What the owner turns on for an own agent. The services have their own lists. */
export interface OwnRights {
  macos: boolean;
  linux: boolean;
  artifacts: boolean;
}
/** A coding agent that runs on the computer of the owner and uses the API of Groundcrew. */
export interface OwnAgent extends OwnRights {
  id: string;
  name: string;
  created: string;
  last_use: string;
  services: string[];
}
/** GET api/own-agents. requests: the agents that wait for the owner. */
export interface OwnAgents {
  requests: { code: string; name: string; expires: string }[];
  agents: OwnAgent[];
  macs: number;
  linux_machines: number;
  artifacts_on: boolean;
}

/** GET api/agents. away: the platforms that do not answer now. */
export interface Agents {
  groups: AgentGroup[];
  away: string[];
}

export interface ConnectorField {
  key: string;
  label?: string;
  description?: string;
  placeholder?: string;
  inputType?: string;
  secret?: boolean;
  required?: boolean;
  defaultValue?: string;
}

export interface ConnectorAuth {
  type: string;
  label?: string;
  description?: string;
  placeholder?: string;
  fields?: ConnectorField[];
}

export interface ConnectorDetail extends ConnectorSummary {
  homepage?: string;
  auth?: ConnectorAuth[];
  oauth?: {
    configured: boolean;
    client_id?: string;
    redirect_uri: string;
    needs_secret?: boolean;
    fields?: ConnectorField[];
    extra?: Record<string, string>;
    setup?: { docsUrl?: string; steps?: string[] };
  };
  action_list?: { id: string; name: string; description?: string; operationType?: string }[];
}

export interface ConnectorCall {
  at: string;
  /** The sandbox that the call came from. */
  key_id: string;
  agent: string;
  action: string;
  op: string;
  status: number;
  refused: boolean;
  millis: number;
  error?: string;
}

/** GET api/settings */
export interface Settings {
  fixed_hosts: Record<string, string[]>;
  extra_hosts: string[];
  versions: { part: string; version?: string; ok: boolean; error?: string }[];
  program_check?: {
    at: string;
    running: boolean;
    error?: string;
    programs?: { program: string; ok: boolean; version?: string; error?: string }[];
    /** The programs that the install could not get. They are not in programs. */
    missing?: string[];
  };
}

/** GET api/skills */
export interface Skills {
  downloaded?: string | null;
  skills: { name: string; on: boolean; agents: string[]; why?: string }[];
}
