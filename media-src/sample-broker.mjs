// Privacy-audited sample broker HTTP server for filming the real built
// Groundcrew v0.3.1 portal (dist/). Uses ONLY sample names (demo/export-app,
// mac-1, linux-1, Builder, Ada, Ivy, Zoe, owner@example.com). Never contains
// private hostnames, workspaces, emails, or real credentials.
import fs from "node:fs";
import http from "node:http";
import path from "node:path";

const MIME = {
  ".html": "text/html; charset=utf-8",
  ".js": "text/javascript; charset=utf-8",
  ".css": "text/css; charset=utf-8",
  ".woff2": "font/woff2",
  ".svg": "image/svg+xml",
  ".png": "image/png",
  ".jpg": "image/jpeg",
  ".mp4": "video/mp4",
  ".webm": "video/webm",
};

const NOW = new Date("2027-01-02T09:00:00Z");
const ago = (h) => new Date(NOW - h * 3600e3).toISOString();
const later = (h) => new Date(+NOW + h * 3600e3).toISOString();
const days = (n) => new Date(+NOW + n * 864e5).toISOString();

const WS_ID = "11111111-1111-4111-8111-111111111111";
const ISSUE_ID = "22222222-2222-4222-8222-222222222222";
const ISSUE_BASE = {
  kind: "issue",
  issue: "DEMO-12",
  title: "Add the export button",
  status: "in_progress",
  agent: "Ben",
  workspace: "demo",
  platform: "multica",
  workspace_id: WS_ID,
  issue_id: ISSUE_ID,
};

function makeMac(name, stage, extra = {}) {
  const zero = { cpu: 0, memory_mb: 0, disk_gb: 0, jobs: 0, plans: 0, lanes: 0 };
  const passed = "The sample test plan passed: 1 UI test and 1 flow, 1 min 32 s.";
  const ids = ["mac_added", "mac_agent", "mac_online", "mac_image", "mac_first_job", "mac_first_test"];
  const doers = ["person", "terminal", "groundcrew", "groundcrew", "groundcrew", "groundcrew"];
  const details = [
    `${name}. Agents that can send macOS jobs: Ben, Ada.`,
    "Joined.",
    `${name} is online.`,
    "The VM image is there.",
    "The job xcodebuild -version passed.",
    passed,
  ];
  return {
    name,
    env: false,
    saved: true,
    address: "192.0.2.20",
    agents: ["claude", "codex"],
    limits: { ...zero, plans: 2 },
    base: { ...zero, cpu: 6, memory_mb: 10240, disk_gb: 150, plans: 2 },
    film: stage === "done" ? ago(0.08) : null,
    old_agent: false,
    code_until: null,
    steps: ids.map((id, i) => ({ id, who: doers[i], state: "done", detail: details[i] })),
    ...extra,
  };
}

function makeLinux(name) {
  const zero = { cpu: 0, memory_mb: 0, disk_gb: 0, jobs: 0, plans: 0, lanes: 0 };
  return {
    name,
    os: "linux",
    env: false,
    saved: true,
    address: "192.0.2.20",
    agents: ["claude", "codex"],
    limits: { ...zero, jobs: 1 },
    base: { ...zero, jobs: 1 },
    film: null,
    old_agent: false,
    code_until: null,
    steps: [
      { id: "mac_added", who: "person", state: "done", detail: `${name}. Agents that can send Linux jobs: all.` },
      { id: "mac_agent", who: "terminal", state: "done", detail: "Joined." },
      { id: "mac_online", who: "groundcrew", state: "done", detail: `${name} is online.` },
      { id: "mac_first_job", who: "groundcrew", state: "done", detail: "The job docker version passed." },
    ],
  };
}

function makeWorld(macFilmBuf) {
  const allAccess = { all: true, scopes: [], agents: [] };
  const someAccess = (scopes = [], agents = []) => ({
    all: false,
    scopes: scopes.map((scope) => ({ platform: "multica", scope })),
    agents: agents.map(([scope, agent]) => ({ platform: "multica", scope, agent })),
  });

  const w = {
    scenario: "now-four",
    version: "0.3.1",
    macFilmBuf,
    macFilmType: "video/mp4",
    signedIn: true,
    services: [
      {
        service: "gmail",
        name: "Gmail",
        categories: ["Communication"],
        auth_types: ["oauth2"],
        actions: 25,
        connected: true,
        account: "owner@example.com",
        way: "oauth_app",
        level: "read",
        access: someAccess([], [["ws-app", "app-builder"]]),
        homepage: "https://mail.google.com",
        auth: [{ type: "oauth2" }],
        oauth: { configured: true, client_id: "sample.apps.example", redirect_uri: "http://localhost:3200/oauth/callback", missing: [], scopes: ["gmail.readonly"] },
      },
      {
        service: "linear",
        name: "Linear",
        categories: ["Productivity", "Developer Tools"],
        auth_types: ["api_key"],
        actions: 34,
        connected: true,
        account: "Sample Team",
        way: "key",
        level: "write",
        access: someAccess(["ws-app"], [["ws-site", "site-zoe"]]),
        homepage: "https://linear.app",
        auth: [{ type: "api_key", label: "API key", placeholder: "lin_api_...", description: "Linear personal API key." }],
      },
      {
        service: "samplenotes",
        name: "Sample Notes",
        categories: [],
        auth_types: ["custom_credential"],
        actions: 6,
        connected: true,
        way: "key",
        level: "read",
        access: someAccess(),
        auth: [{ type: "custom_credential", fields: [{ key: "X-Api-Key", label: "X-Api-Key", inputType: "password", required: true, secret: true }] }],
        mcp: { url: "https://notes.example.com/mcp", auth: "key", header: "X-Api-Key", read_at: ago(2), fault: false },
      },
      {
        service: "hackernews",
        name: "Hacker News",
        categories: ["Social"],
        auth_types: ["no_auth"],
        actions: 14,
        connected: true,
        account: "Hacker News Public",
        way: "ready",
        level: "read",
        access: allAccess,
        homepage: "https://news.ycombinator.com",
        auth: [{ type: "no_auth" }],
      },
    ],
    calls: [
      { at: ago(0.05), key_id: "key-1", agent: "app-builder", action: "linear.create_issue", op: "write", status: 200, refused: false, millis: 312 },
      { at: ago(0.14), key_id: "key-1", agent: "app-builder", action: "gmail.send_message", op: "write", status: 403, refused: true, error: "the owner did not permit changes for this service", millis: 2 },
      { at: ago(0.25), key_id: "key-2", agent: "site-zoe", action: "hackernews.get_top_stories", op: "read", status: 200, refused: false, millis: 190 },
      { at: ago(0.4), key_id: "key-1", agent: "app-builder", action: "gmail.list_messages", op: "read", status: 200, refused: false, millis: 245 },
    ],
    codeAccounts: [
      {
        id: "app-1",
        platform: "github",
        way: "app",
        state: "ok",
        source: "page",
        owner: "demo",
        login: "demo",
        ends: null,
        ends_soon: false,
        added: ago(24 * 6),
        more_repos: false,
        repos_known: true,
        repo_count: 2,
        access: allAccess,
        repos: [
          { name: "demo/export-app", push: "yes", selected: true },
          { name: "demo/docs-site", push: "yes", selected: false },
        ],
        app: {
          name: "groundcrew-demo",
          manage: "https://github.com/settings/installations/100",
          settings: "https://github.com/settings/apps/groundcrew-demo",
        },
      },
    ],
    tasks: [
      {
        task: "3f9a1c22",
        program: "claude",
        agent: "claude",
        prompt: "Fix the export button layout and run the iOS UI test",
        repo: "demo/export-app",
        ref: "",
        from: "page",
        state: "done",
        stopping: false,
        started: ago(0.2),
        seconds: 142,
        exit_code: 0,
        error: "",
        runs: 1,
        lines: [
          "Cloning into 'export-app'...",
          "Reading sources and tests...",
          "Updated Sources/ExportButton.swift and UITests.",
          "Queued macOS test plan macos/sample/plan.yml on mac-1.",
          "PASS  CheckUITests/CheckUITests/testTapChangesTheText (11 s)",
          "PASS  macos/sample/maestro/check.yaml (18 s)",
          "Opened https://github.com/demo/export-app/pull/12 with screenshots.",
        ],
      },
    ],
    onb: {
      flow: false,
      programs: ["claude", "codex"],
      github: "done",
      first: {
        task: "aa918130580d",
        program: "claude",
        agent: "claude",
        prompt: "Write the file hello.txt in the current folder.",
        state: "done",
        started: ago(0.1),
        seconds: 28,
        exit_code: 0,
        error: "",
        output: ["I created hello.txt in the sandbox."],
      },
      said: "I am Claude Code, and I work in a sandbox.",
      token: {
        way: "app",
        login: "demo",
        ends: null,
        ends_soon: false,
        repos_known: true,
        repos: ["demo/export-app", "demo/docs-site"],
        repo_count: 2,
        more_repos: false,
      },
    },
    upgradesMode: "available", // available | busy | done
  };
  return w;
}

function buildState(w, origin) {
  const win = (name, used, h) => ({ name, used_percent: used, resets: later(h) });
  const isLimit = w.scenario === "now-limit";
  const isOnbStart = w.scenario.startsWith("onboarding-");
  const isSignInClaude = w.scenario === "onboarding-signin";

  const logins = [
    {
      program: "agy",
      kind: "agent",
      state: isOnbStart ? "missing" : "ok",
      since: ago(48),
      help: "9.1",
      can_sign_in: true,
      device: true,
      usage: isOnbStart
        ? undefined
        : {
            windows: [
              { group: "Gemini and Claude models", name: "5 hours", used_percent: 14, resets: later(3.2) },
              { group: "Gemini and Claude models", name: "7 days", used_percent: 28, resets: later(110) },
            ],
            checked: ago(0.02),
          },
    },
    {
      program: "claude",
      kind: "token",
      state: w.scenario === "onboarding-program" || isSignInClaude ? "missing" : "ok",
      since: ago(24 * 10),
      ends: days(355),
      help: "2.2",
      can_sign_in: true,
      signing_in: isSignInClaude,
      sign_in_paste: isSignInClaude,
      sign_in_link: isSignInClaude ? "https://claude.com/cai/oauth/authorize?code=true&state=sample" : undefined,
      device: true,
      usage:
        w.scenario === "onboarding-program" || isSignInClaude
          ? undefined
          : isLimit
            ? { limited: true, windows: [win("5 hours", 100, 1.4), win("7 days", 72, 98)], checked: ago(0.02) }
            : { windows: [win("5 hours", 26, 2.8), win("7 days", 41, 124)], checked: ago(0.02) },
    },
    {
      program: "codex",
      kind: "broker",
      state: isOnbStart ? "missing" : "ok",
      last_refresh: ago(2),
      help: "11",
      can_sign_in: true,
      device: true,
      usage: isOnbStart ? undefined : { plan: "plus", windows: [win("5 hours", 38, 3.1), win("7 days", 62, 74)], checked: ago(0.02) },
    },
    {
      program: "grok",
      kind: "broker",
      state: isOnbStart ? "missing" : "ok",
      last_refresh: ago(4),
      help: "11",
      can_sign_in: true,
      device: true,
      usage: isOnbStart ? undefined : { windows: [win("7 days", 19, 132)], checked: ago(0.02) },
    },
  ];

  const fourRuns = [
    { key: "k-1", program: "claude", issue: "DEMO-12", title: "Add the export button", agent: "Ben", step: "Runs macOS test plan macos/sample/plan.yml", since: ago(0.18) },
    { key: "k-2", program: "codex", issue: "DEMO-14", title: "Verify tap flow on iPhone", agent: "Ada", step: "Updates Maestro flow and snapshots", since: ago(0.24) },
    { key: "k-3", program: "agy", issue: "DEMO-20", title: "Fix CSV timezone offset", agent: "Ivy", step: "Runs unit tests in isolated sandbox", since: ago(0.12) },
    { key: "k-4", program: "grok", issue: "DEMO-21", title: "Review release notes", agent: "Zoe", step: "Checks changelog against v0.3.1", since: ago(0.07) },
  ];

  let sandboxes;
  if (w.scenario === "update-single") {
    sandboxes = [
      {
        key_id: "k-1",
        label: { ...ISSUE_BASE, issue: "DEMO-12", title: "Add the export button", agent: "Ben" },
        state: "running",
        old: false,
        can_delete: false,
        runs: [
          {
            id: "run-up-1",
            program: "claude",
            state: "running",
            since: ago(0.12),
            step: "Active in sandbox 75f2836cd509",
            step_at: ago(0.01),
            label: ISSUE_BASE,
            can_stop: true,
          },
        ],
      },
    ];
  } else if (isLimit) {
    sandboxes = fourRuns.map((r, i) => {
      const label = { ...ISSUE_BASE, issue: r.issue, issue_id: `issue-${i}`, title: r.title, agent: r.agent };
      return {
        key_id: r.key,
        label,
        state: i === 0 ? "idle" : "running",
        old: false,
        can_delete: false,
        runs:
          i === 0
            ? []
            : [{ id: `run-${i}`, program: r.program, state: "running", since: r.since, step: r.step, step_at: ago(0.01), label, can_stop: true }],
      };
    });
  } else {
    sandboxes = fourRuns.map((r, i) => {
      const label = { ...ISSUE_BASE, issue: r.issue, issue_id: i === 0 ? ISSUE_ID : `issue-${i}`, title: r.title, agent: r.agent };
      return {
        key_id: r.key,
        label,
        state: "running",
        old: false,
        can_delete: false,
        runs: [{ id: `run-${i}`, program: r.program, state: "running", since: r.since, step: r.step, step_at: ago(0.01), label, can_stop: true }],
      };
    });
  }

  const jobItem = (id, st, extra = {}) => ({
    id,
    state: st,
    repo: "demo/export-app",
    cmd: "macos-run test macos/sample/plan.yml",
    dir: `/results/${id}`,
    queued: ago(0.12),
    timeout_s: 1800,
    label: ISSUE_BASE,
    ...extra,
  });

  const macDone = w.scenario === "machines-done";
  const macs = [
    {
      name: "mac-1",
      online: true,
      busy: !macDone,
      vm_on: true,
      places: 2,
      film: true,
      steps: makeMac("mac-1", "done").steps.slice(3),
      jobs: macDone
        ? []
        : [
            jobItem("job-1", "running", { started: ago(0.04), cmd: "macos-run test macos/sample/plan.yml" }),
            jobItem("job-2", "running", {
              started: ago(0.02),
              cmd: "maestro test macos/sample/maestro/check.yaml",
              label: { ...ISSUE_BASE, issue: "DEMO-14", title: "Verify tap flow on iPhone", agent: "Ada" },
            }),
          ],
      note: { health: { free_kb: 112 * 1024 * 1024, procs: 219, proc_limit: 1333, at: ago(0.01) } },
    },
    {
      name: "linux-1",
      os: "linux",
      online: true,
      busy: false,
      vm_on: false,
      places: 1,
      film: false,
      jobs: [],
      note: { health: { free_kb: 48 * 1024 * 1024, procs: 94, proc_limit: 4096, at: ago(0.01) } },
    },
  ];

  const limits = isLimit
    ? {
        blocks: [{ program: "claude", reason: "5 hour limit reached", since: ago(0.25), until: later(1.4) }],
        waits: [
          {
            key_id: "k-1",
            key: { platform: "multica", workspace_id: WS_ID, agent_id: "app-builder", kind: "issue", parent_id: "DEMO-12" },
            program: "claude",
            since: ago(0.15),
          },
        ],
      }
    : { blocks: [], waits: [] };

  let upgrades;
  if (w.upgradesMode === "busy") {
    upgrades = {
      can: true,
      command: "groundcrew update",
      automatic: false,
      gc_automatic: false,
      checked: ago(0.02),
      busy: "Swapping broker — 1 run continues",
      gc_busy: "Checking Sigstore signature & updating to 0.3.1",
      gc_active_runs: 1,
      programs: {
        claude: { version: "2.1.354", state: "Works" },
        codex: { version: "0.179.0", state: "Works" },
        agy: { version: "1.6.1", state: "Works" },
        grok: { version: "1.0.116", state: "Works" },
      },
      offers: {
        groundcrew: { version: "0.3.1", note: "Adds Codex restore, commit identity per code account, and fast Grok run exit." },
      },
    };
  } else if (w.upgradesMode === "done") {
    upgrades = {
      can: true,
      command: "groundcrew update",
      automatic: false,
      gc_automatic: false,
      checked: ago(0.01),
      gc_last_change: ago(0.01),
      gc_by_self: false,
      gc_last_runs: 1,
      gc_last_note: "Updated 0.3.0 → 0.3.1. Sandbox 75f2836cd509 stayed running.",
      programs: {
        claude: { version: "2.1.354", state: "Works" },
        codex: { version: "0.179.0", state: "Works" },
        agy: { version: "1.6.1", state: "Works" },
        grok: { version: "1.0.116", state: "Works" },
      },
      offers: {},
    };
  } else {
    upgrades = {
      can: true,
      command: "groundcrew update",
      automatic: false,
      gc_automatic: false,
      checked: ago(0.05),
      programs: {
        claude: { version: "2.1.354", state: "Works" },
        codex: { version: "0.179.0", state: "Works" },
        agy: { version: "1.6.1", state: "Works" },
        grok: { version: "1.0.116", state: "Works" },
      },
      offers: {
        groundcrew: {
          version: "0.3.1",
          note: "Verified by Sigstore cosign. Active sandboxes continue during the update.",
        },
      },
    };
  }

  return {
    upgrades,
    now: NOW.toISOString(),
    started: ago(3),
    version: w.version,
    image: "ghcr.io/can-can/groundcrew:0.3.1",
    platforms: { multica: "Multica" },
    backup: {
      on: true,
      error: "",
      backup: { time: ago(0.4), ok: true, error: "", copy: "20270102T083600Z", bytes: 54210000, stale: false },
      restore_test: { time: ago(6), ok: true, error: "", copy: "20270102T030000Z", stale: false },
    },
    doctor: { on: true, time: ago(0.2), ok: true, problems: [], stale: false },
    faults: [],
    code_needs: [],
    sandboxes,
    macs,
    queue: [],
    last_jobs: [
      jobItem("job-0", "passed", { host: "mac-1", started: ago(0.18), ended: ago(0.15), exit_code: 0 }),
    ],
    logins,
    limits,
    page_url: origin,
    audio_on: false,
    audio_limit: { voice_chars: 10000, sounds: 20, music: 3 },
    audio: [],
    connectors_on: true,
    test_accounts: [],
    mobbin: { state: "missing", page_url: origin },
    clean_up: false,
    log: [
      { at: ago(0.02), text: "run run-0 active for DEMO-12 in sandbox 75f2836cd509" },
      { at: ago(0.08), text: "macOS test plan macos/sample/plan.yml passed on mac-1 (2 passed, 0 failed)" },
    ],
  };
}

function buildOnboarding(w) {
  const o = w.onb;
  const host = (id) => ({ id, part: "core", who: "terminal", state: "done", detail: "The broker runs." });
  const step = (id, who, state, more = {}) => ({ id, part: "core", who, state, ...more });
  const hasProg = w.scenario !== "onboarding-program" && w.scenario !== "onboarding-signin";
  const githubState = w.scenario === "onboarding-github" ? "todo" : "done";
  const firstState = w.scenario === "onboarding-run" ? "running" : o.first ? o.first.state : "todo";
  const first =
    w.scenario === "onboarding-run"
      ? { ...o.first, state: "running", seconds: 12, exit_code: null, output: ["Cloning demo/export-app...", "Running tests in isolated sandbox..."] }
      : o.first;

  const steps = [
    host("engine"),
    host("settings"),
    host("images"),
    host("services"),
    step("sandbox_check", "groundcrew", "done"),
    hasProg ? step("sign_in", "person", "done") : step("sign_in", "person", "todo", { detail: "claude: missing; codex: missing" }),
    step("github", "person", githubState),
    step("first_run", "person", firstState),
  ];

  return {
    version: w.version,
    engine: { name: "Docker 29", tested: true },
    next: hasProg ? (githubState === "todo" ? "github" : "first_run") : "sign_in",
    steps,
    active_runs: w.scenario === "onboarding-run" ? 1 : 0,
    agent_seen: ago(0.1),
    addresses: ["192.0.2.20"],
    mac: { name: "mac-1", film: true },
    client: { cli: "0.3.1", skill: "0.3.1", skill_current: "0.3.1", seen: ago(0.5) },
    first_run: first,
    first_run_prompt: "Write the file hello.txt in the current folder.",
    first_run_file: firstState === "done" ? { name: "hello.txt", bytes: 42, text: o.said } : null,
    flow: w.scenario.startsWith("onboarding-"),
    github: githubState === "done" ? o.token : null,
    commands: { install: "groundcrew install", update: "groundcrew update", open: "groundcrew open", cli: "", folder: false },
    download: null,
  };
}

function buildAgents() {
  const few = ["usage", "web-fetch", "connector"];
  const group = (platform, title, scope, name, list) => ({
    platform,
    title,
    scope,
    name,
    whole: true,
    agents: list.map(([agent, n, skills]) => ({ agent, name: n, ref: agent, skills })),
  });
  return {
    groups: [
      group("multica", "Multica", "ws-app", "Sample App", [
        ["app-builder", "Ben", [...few, "macos-run", "linux-run", "artifacts"]],
        ["app-ada", "Ada", [...few, "macos-run"]],
        ["app-ivy", "Ivy", few],
      ]),
      group("multica", "Multica", "ws-site", "Docs Site", [
        ["site-zoe", "Zoe", [...few, "artifacts"]],
      ]),
      group("local", "This computer", "local", "This computer", [
        ["claude", "Claude Code", few],
        ["codex", "Codex", few],
      ]),
    ],
    away: [],
  };
}

function buildKeys() {
  const row = (id, title, who, kept, page, more = {}) => ({
    id,
    title,
    who,
    kept,
    state: "ok",
    ends: null,
    since: ago(24 * 10),
    page,
    ...more,
  });
  return {
    store: { title: "built-in", place: "On this computer, encrypted.", encrypted: true, count: 6 },
    hand_files: [],
    keys: [
      row("signin-claude", "Claude sign-in", "Each task of Claude, in its sandbox. A task can read it.", "store", "access", { ends: days(355) }),
      row("signin-codex", "Codex sign-in", "Each task of Codex, in its sandbox, with no refresh token.", "store", "access", { ends_text: "Renewed by Groundcrew" }),
      row("github-proxy-ca", "Certificate key of the GitHub proxy", "The broker only. Groundcrew made it.", "store", "settings/health", { ends_text: "Renewed by Groundcrew" }),
      row("connector:linear", "Linear key", "Sample App & Zoe, through the broker: read and write. No sandbox has it.", "connector", "tools/linear", { ends_text: "No end that Groundcrew knows", since: null }),
      row("connector:gmail", "Gmail OAuth app", "Ben, through the broker: read only. No sandbox has it.", "connector", "tools/gmail", { ends_text: "No end that Groundcrew knows", since: null }),
      row("machine:mac-1", "Mac “mac-1”", "That machine, to take macOS jobs. The broker keeps only a SHA-256 of its token.", "machine", "machines", { ends_text: "No end", since: null }),
    ],
  };
}

function buildIssueDetail() {
  const at = (s) => new Date(+NOW - s * 1000).toISOString();
  const runs = [
    {
      id: "run-2",
      agent: "Ben",
      status: "completed",
      from: "macos",
      text: "macOS jobs finished (1 job(s)): 2 passed, 0 failed. Open pull request with screenshots.",
      queued: at(220),
      started: at(218),
      ended: at(170),
    },
    {
      id: "run-1",
      agent: "Ben",
      status: "completed",
      from: "comment",
      text: "Fix the export button layout and verify on iPhone Simulator.",
      queued: at(480),
      started: at(478),
      ended: at(340),
    },
  ];
  const steps = {
    "run-2": [
      { n: 1, at: at(210), kind: "tool", tool: "Read", text: "artifacts/test/results.json (2 passed, 0 failed)" },
      { n: 2, at: at(195), kind: "tool", tool: "Bash", text: "gh pr create --title 'Add the export button'" },
      {
        n: 3,
        at: at(172),
        kind: "say",
        text: "## Result\nTests passed on `mac-1` (iPhone 17 Simulator, 132 background services off): XCUITest (11 s) and Maestro flow `macos/sample/maestro/check.yaml` (18 s).\n\nPull request opened with screenshot and test video: https://github.com/demo/export-app/pull/12",
      },
    ],
    "run-1": [
      { n: 1, at: at(450), kind: "tool", tool: "Bash", text: "macos-run test macos/sample/plan.yml" },
      { n: 2, at: at(345), kind: "say", text: "Updated `Sources/ExportButton.swift` and queued the iOS test plan on `mac-1`." },
    ],
  };
  return {
    label: { ...ISSUE_BASE, url: "https://github.com/demo/export-app/pull/12", agent: undefined },
    runs,
    steps,
    jobs: [
      {
        id: "job-0",
        state: "passed",
        host: "mac-1",
        repo: "demo/export-app",
        cmd: "macos-run test macos/sample/plan.yml",
        dir: "/results/job-0",
        queued: at(335),
        started: at(330),
        ended: at(238),
        exit_code: 0,
        timeout_s: 1800,
        label: ISSUE_BASE,
      },
    ],
  };
}

function sendRangeVideo(req, res, buf, contentType) {
  const m = (req.headers.range || "").match(/^bytes=(\d+)-(\d*)$/);
  const start = m ? Number(m[1]) : 0;
  const end = m && m[2] ? Number(m[2]) : buf.length - 1;
  res.statusCode = m ? 206 : 200;
  if (m) res.setHeader("content-range", `bytes ${start}-${end}/${buf.length}`);
  res.setHeader("accept-ranges", "bytes");
  res.setHeader("content-type", contentType);
  res.setHeader("content-length", end - start + 1);
  res.end(buf.subarray(start, end + 1));
}

export async function startSampleBroker({ portalDir, macVideoPath }) {
  const macFilmBuf = macVideoPath && fs.existsSync(macVideoPath) ? fs.readFileSync(macVideoPath) : null;
  const w = makeWorld(macFilmBuf);
  const issueDetail = buildIssueDetail();

  const srv = http.createServer((req, res) => {
    const u = new URL(req.url, "http://127.0.0.1");
    let body = "";
    req.on("data", (d) => {
      body += d;
    });
    req.on("end", () => {
      const json = () => {
        try {
          return JSON.parse(body || "{}");
        } catch {
          return {};
        }
      };
      const sendJSON = (obj, status = 200) => {
        res.statusCode = status;
        res.setHeader("cache-control", "no-store");
        res.setHeader("content-type", "application/json; charset=utf-8");
        res.end(JSON.stringify(obj));
      };

      // Demo control endpoint (loopback only)
      if (u.pathname === "/__demo/state" && req.method === "POST") {
        const q = json();
        if (q.scenario) w.scenario = q.scenario;
        if (q.version) w.version = q.version;
        if (q.upgradesMode) w.upgradesMode = q.upgradesMode;
        return sendJSON({ ok: true, scenario: w.scenario, version: w.version, upgradesMode: w.upgradesMode });
      }

      const origin = `http://${req.headers.host}`;
      const p = u.pathname;
      if (p.startsWith("/api/")) {
        if (p === "/api/sign-in/options") return sendJSON({ open: false, passkey: false, passkey_eligible: true });
        if (p === "/api/state") return sendJSON(buildState(w, origin));
        if (p === "/api/onboarding") return sendJSON(buildOnboarding(w));
        if (p === "/api/onboarding/flow") {
          w.onb.flow = !!json().open;
          return sendJSON({});
        }
        if (p === "/api/keys") return sendJSON(buildKeys());
        if (p === "/api/agents") return sendJSON(buildAgents());
        if (p === "/api/code-accounts") return sendJSON({ accounts: w.codeAccounts });
        if (p === "/api/sessions") {
          return sendJSON({
            open: false,
            sessions: [{ id: "s1", browser: "Chrome on Linux", method: "link", from: "terminal", signed_in: ago(1), last_use: ago(0), current: true }],
            passkeys: [],
            passkey_eligible: false,
            passkey_rpid: "127.0.0.1",
            network: { open: false, one_container: false, helper: true, port: 3200, addresses: ["192.0.2.20"], qr_url_base: "", command: "groundcrew network open", work: null },
          });
        }
        if (p === "/api/artifacts") {
          return sendJSON({
            on: true,
            artifacts: [
              {
                id: "art_1",
                title: "PR #12 — Export button screenshots",
                type: "page",
                url: `${origin}/#tasks/multica/${WS_ID}/${ISSUE_ID}`,
                changed: ago(0.05),
                working: false,
                waiting: 0,
                kind: "issue",
                label: ISSUE_BASE,
              },
            ],
          });
        }
        if (p === "/api/tasks" && req.method === "GET") {
          return sendJSON({ tasks: w.tasks.map(({ lines, ...t }) => ({ ...t, output: [], first_line: 1, lines: lines.length })) });
        }
        if (p === "/api/tasks" && req.method === "POST") {
          const q = json();
          const created = {
            task: "77aa00bb11cc",
            program: q.program || "claude",
            agent: q.program || "claude",
            prompt: q.prompt || "Fix the export button layout and run the iOS UI test",
            repo: q.repo || "demo/export-app",
            ref: q.ref || "",
            from: "page",
            state: "running",
            stopping: false,
            started: NOW.toISOString(),
            seconds: 4,
            exit_code: null,
            error: "",
            runs: 1,
            lines: ["Cloning into 'export-app'...", "Reading tests in isolated Docker sandbox..."],
          };
          w.tasks.unshift(created);
          return sendJSON({ ...created, output: created.lines, first_line: 1, lines: created.lines.length }, 201);
        }
        const tm = p.match(/^\/api\/tasks\/([^/]+)(\/jobs)?$/);
        if (tm) {
          if (tm[2] === "/jobs") return sendJSON({ jobs: issueDetail.jobs });
          const t = w.tasks.find((x) => x.task === tm[1]) || w.tasks[0];
          return sendJSON({ ...t, output: t.lines, first_line: 1, lines: t.lines.length });
        }
        if (p === `/api/platforms/multica/tasks/${WS_ID}/${ISSUE_ID}`) {
          return sendJSON({ label: issueDetail.label, runs: issueDetail.runs, jobs: issueDetail.jobs });
        }
        if (p.startsWith(`/api/platforms/multica/tasks/${WS_ID}/${ISSUE_ID}/runs/`)) {
          const id = p.split("/runs/")[1];
          const all = issueDetail.steps[id] || [];
          const after = Number(u.searchParams.get("after") || 0);
          return sendJSON({ last: all.length ? all[all.length - 1].n : after, steps: all.filter((s) => s.n > after) });
        }
        if (p === "/api/platforms") {
          return sendJSON([{ name: "multica", title: "Multica", connected: true, runs: 1, page: { cards: [] } }]);
        }
        if (p === "/api/connectors/log") return sendJSON({ calls: w.calls });
        if (p === "/api/connectors") {
          const on = u.searchParams.get("connected") === "1";
          const items = w.services.filter((s) => !on || s.connected || s.mcp);
          return sendJSON({ total: on ? items.length : 1700, items });
        }
        const cm = p.match(/^\/api\/connectors\/([a-z0-9_-]+)(?:\/([a-z-]+))?$/);
        if (cm) {
          const svc = w.services.find((s) => s.service === cm[1]);
          if (!svc) return sendJSON({ error: "not found" }, 404);
          if (!cm[2]) {
            const action_list = [
              { id: `${svc.service}.list_items`, name: "list_items", description: "List items in the workspace.", operationType: "read" },
              { id: `${svc.service}.create_issue`, name: "create_issue", description: "Create a new issue.", operationType: "write" },
              { id: `${svc.service}.delete_item`, name: "delete_item", description: "Delete an item permanently.", operationType: "destructive" },
            ];
            return sendJSON({ ...svc, action_list });
          }
          if (cm[2] === "/level") {
            svc.level = json().level;
            return sendJSON({});
          }
          return sendJSON({});
        }
        if (p === "/api/macs") return sendJSON({ env_agents: [], macs: [makeMac("mac-1", "done"), makeLinux("linux-1")] });
        if (p === "/api/macs/mac-1/film") {
          if (w.macFilmBuf) return sendRangeVideo(req, res, w.macFilmBuf, w.macFilmType);
          return sendJSON({ error: "no film" }, 404);
        }
        if (p === "/api/settings") {
          return sendJSON({
            program_check: {
              at: ago(0.2),
              running: false,
              programs: [
                { program: "claude", ok: true, version: "2.1.354 (Claude Code)" },
                { program: "codex", ok: true, version: "codex-cli 0.179.0" },
                { program: "agy", ok: true, version: "1.6.1" },
                { program: "grok", ok: true, version: "grok 1.0.116" },
              ],
            },
            fixed_hosts: {
              claude: ["api.anthropic.com"],
              codex: ["api.openai.com", "chatgpt.com"],
              agy: ["cloudcode-pa.googleapis.com", "oauth2.googleapis.com"],
              grok: ["api.x.ai"],
              github: ["github.com", "api.github.com", "objects.githubusercontent.com"],
              packages: ["registry.npmjs.org"],
            },
            extra_hosts: ["pypi.org"],
            versions: [
              { part: "broker", version: w.version, ok: true },
              { part: "opensandbox", version: "0.9.2", ok: true },
              { part: "openconnector", version: "1.4.0", ok: true },
            ],
          });
        }
        if (p === "/api/skills") {
          return sendJSON({
            version: w.version,
            downloaded: null,
            skills: [
              { name: "usage", description: "Check subscription usage.", on: true, agents: ["all"], why: "" },
              { name: "web-fetch", description: "Fetch public web pages.", on: true, agents: ["all"], why: "" },
              { name: "connector", description: "Call connected tools via broker.", on: true, agents: ["all"], why: "" },
              { name: "macos-run", description: "Run Xcode and Simulator test plans on a Mac.", on: true, agents: ["Builder", "Ada"], why: "" },
              { name: "linux-run", description: "Run Docker jobs on a Linux machine.", on: true, agents: ["Builder"], why: "" },
              { name: "artifacts", description: "Create live HTML artifacts.", on: true, agents: ["all"], why: "" },
            ],
          });
        }
        if (p.startsWith("/api/updates/")) {
          if (p === "/api/updates/groundcrew" || p === "/api/updates/all") {
            w.upgradesMode = "busy";
          }
          return sendJSON({});
        }
        if (p.startsWith("/api/logins/")) {
          return sendJSON({}, 202);
        }
        return sendJSON({});
      }

      // Serve built portal static assets
      const cleanPath = p === "/" ? "/index.html" : p;
      const fullPath = path.join(portalDir, cleanPath);
      if (!fullPath.startsWith(portalDir) || !fs.existsSync(fullPath)) {
        res.statusCode = 404;
        res.end("Not found");
        return;
      }
      res.setHeader("content-type", MIME[path.extname(fullPath)] || "application/octet-stream");
      // Intentionally omit frame-ancestors on this loopback-only demo server so
      // record.mjs can stage the live portal inside a framed 1920x1080 canvas.
      res.end(fs.readFileSync(fullPath));
    });
  });

  await new Promise((resolve) => srv.listen(0, "127.0.0.1", resolve));
  const port = srv.address().port;
  return {
    port,
    origin: `http://127.0.0.1:${port}`,
    wsId: WS_ID,
    issueId: ISSUE_ID,
    close: () => new Promise((resolve) => srv.close(resolve)),
  };
}
