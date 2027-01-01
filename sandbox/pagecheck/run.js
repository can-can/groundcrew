// Browser check of the portal (make -C sandbox page-check). It serves the
// page files (page/dist, made by "make portal") with a sample state, clicks the controls, and saves screenshots
// to pagecheck/shots for the owner. It runs in the sandbox or the Playwright
// container and does not connect to the broker.
//
// With PORTAL_URL it does a second job: it opens the portal of a real broker
// and only reads (see real() at the end of the file).
const http = require("http"), fs = require("fs"), path = require("path");
// Docker copies this file to /tmp and mounts the other checks at /check.
// In a checkout, use the sandbox browser and build the portal once for all parts.
const local = !process.env.PORTAL_URL && fs.existsSync(path.resolve(__dirname, "../../portal/package.json"));
const CHECK = local ? __dirname : "/check";
const PAGE = local ? path.resolve(__dirname, "../internal/broker/page/dist") : "/page";
const OUT = local ? path.join(__dirname, "shots") : "/out";

function sandboxChrome() {
  for (const name of ["chromium", "google-chrome", "chromium-browser", "google-chrome-stable"]) {
    for (const dir of (process.env.PATH || "").split(path.delimiter)) {
      const file = path.resolve(dir, name);
      try { fs.accessSync(file, fs.constants.X_OK); return file; } catch {}
    }
  }
  console.error("Page checks need Chrome or Chromium on PATH.");
  process.exit(1);
}
const executablePath = local ? sandboxChrome() : undefined;
if (local) process.env.PLAYWRIGHT_BROWSERS_PATH ||= "/opt/playwright";
// The sandbox installs playwright-core next to npm, also when NODE_PATH is empty.
const { chromium } = local
  ? require(require.resolve("playwright-core", { paths: [path.resolve(process.execPath, "../../lib")] }))
  : require("playwright");

if (local && !process.env.PART) {
  const cwd = path.resolve(__dirname, "../../portal");
  for (const args of [["ci", "--ignore-scripts", "--no-audit", "--no-fund"], ["run", "build"]]) {
    const result = require("child_process").spawnSync("npm", args, { cwd, stdio: "inherit" });
    if (result.error) throw result.error;
    if (result.status !== 0) process.exit(result.status || 1);
  }
  fs.mkdirSync(OUT, { recursive: true });
  console.log("Screenshots: " + OUT);
}

// The checks of Multica and of the Macs, and the fake answers for them (not for a real portal).
const multica = process.env.PORTAL_URL ? null : require(CHECK + "/multica.js");
const mac = process.env.PORTAL_URL ? null : require(CHECK + "/mac.js");
const tools = process.env.PORTAL_URL ? null : require(CHECK + "/tools.js");
const own = process.env.PORTAL_URL ? null : require(CHECK + "/own.js");
const code = process.env.PORTAL_URL ? null : require(CHECK + "/code.js");
const taskPages = process.env.PORTAL_URL ? null : require(CHECK + "/tasks.js");
const cards = process.env.PORTAL_URL ? null : require(CHECK + "/cards.js");
const onboardingScreens = process.env.PORTAL_URL ? null : require(CHECK + "/onboarding.js");
const lockScreens = process.env.PORTAL_URL ? null : require(CHECK + "/lock.js");
// Chromium says "request failed, ERR_ABORTED" for a fetch that got the answer
// 204 (no content). That is not a failure: the page got the answer.
const gave204 = async r => { const a = await r.response().catch(() => null); return !!a && a.status() === 204; };

// real opens the pages of a real portal and saves screenshots. It signs
// in with the one-time link in PORTAL_LINK and then only reads: it
// does not press a button that changes something. With PORTAL_PAGE (a folder
// with the page files) the browser gets the page files from that folder and
// the data from the broker: this checks page files that the broker does not
// have yet.
async function real(base) {
  // A page file from the folder has no network address, so Chromium would
  // refuse its requests to the broker (a local address). The flag stops that check.
  const b = await chromium.launch({ args: ["--disable-features=BlockInsecurePrivateNetworkRequests,PrivateNetworkAccessSendPreflights,LocalNetworkAccessChecks"] });
  const problems = [];
  process.on("exit", () => console.log(problems.length ? "PROBLEMS\n" + [...new Set(problems)].join("\n") : "NO CONSOLE ERROR, NO FAILED REQUEST"));
  const local = process.env.PORTAL_PAGE;
  const types = { ".html": "text/html", ".js": "text/javascript", ".css": "text/css", ".woff2": "font/woff2" };
  const newPage = async o => {
    const q = await b.newPage(o);
    // The headers (also the content security policy) are those of the broker.
    if (local) await q.route(u => u.origin === base && !u.pathname.startsWith("/api/") && !u.pathname.startsWith("/oauth/"), async r => {
      const f = path.join(local, new URL(r.request().url()).pathname.replace(/^\/$/, "/index.html"));
      if (!f.startsWith(local) || !fs.existsSync(f)) return r.fulfill({ status: 404, body: "" });
      r.fulfill({ response: await r.fetch(), status: 200, contentType: types[path.extname(f)] || "text/plain", body: fs.readFileSync(f) });
    });
    return q;
  };
  console.log(local ? "page files: from the folder " + local : "page files: from the broker");
  const p = await newPage({ viewport: { width: 1280, height: 900 } });
  p.on("pageerror", e => problems.push("page error: " + e.message));
  p.on("console", m => { if (m.type() === "error" || m.type() === "warning") problems.push("console " + m.type() + ": " + m.text()); });
  p.on("requestfailed", async r => (await gave204(r)) || problems.push("request failed: " + r.method() + " " + r.url().replace(base, "") + " " + (r.failure() || {}).errorText));
  p.on("response", r => { if (r.status() >= 400) problems.push("status " + r.status() + ": " + r.request().method() + " " + r.url().replace(base, "")); });
  const posts = [];
  p.on("request", r => { if (r.method() !== "GET") posts.push(r.method() + " " + r.url().replace(base, "")); });
  const shot = name => p.screenshot({ path: `${OUT}/${name}.png` });
  await p.goto(base + "/");
  await p.waitForSelector("#signin-form");
  await shot("real-sign-in");
  if (!process.env.PORTAL_LINK) throw new Error("set PORTAL_LINK to a one-time link (groundcrew open)");
  await p.goto(process.env.PORTAL_LINK);
  // A new installation opens the onboarding.
  await p.waitForFunction(() => location.hash.startsWith("#onboarding") || document.querySelector("nav[aria-label=Pages]"));
  if (p.url().includes("#onboarding")) await p.goto(base + "/#now");
  await p.waitForSelector("nav[aria-label=Pages]:visible");
  const text = async () => (await p.locator("#page").innerText()).replace(/\s+/g, " ");
  const note = async name => console.log(name + ": " + (await text()).slice(0, 700));
  for (const id of ["now", "tasks", "tools", "machines", "access", "settings"]) {
    await p.click(`nav[aria-label=Pages] a[href="#${id}"]:visible`);
    await p.waitForTimeout(id === "settings" || id === "tools" ? 2500 : 500);
    await shot("real-" + id);
    await note(id);
  }
  for (const id of ["agents", "calls", "settings/skills", "settings/health"]) {
    await p.goto(base + "/#" + id);
    await p.waitForTimeout(1500);
    await shot("real-" + id.replace("/", "-"));
    await note(id);
  }
  await p.goto(base + "/#services");
  await p.waitForSelector("#conn-q");
  await p.fill("#conn-q", "linear");
  await p.waitForTimeout(6500); // longer than one reload of the state
  console.log("search text after 6.5 s: " + await p.inputValue("#conn-q") + ", focus: " + await p.evaluate(() => document.activeElement.id));
  await shot("real-tools-search-linear");
  await note("search linear");
  for (const s of ["github", "hackernews"]) {
    const [resp] = await Promise.all([p.waitForResponse(r => r.url().endsWith("/api/connectors/" + s)), p.goto(base + "/#tools/" + s)]);
    const d = await resp.json().catch(() => ({}));
    console.log(s + " data: " + JSON.stringify({ ...d, action_list: (d.action_list || []).slice(0, 2), actions_in_list: (d.action_list || []).length }).slice(0, 1800));
    await p.waitForTimeout(800);
    await shot("real-tool-" + s);
    await note(s);
  }
  for (const [name, w] of [["now", 390], ["access", 390], ["tools", 390], ["settings", 390]]) {
    const q = await newPage({ viewport: { width: w, height: 844 }, colorScheme: "dark", storageState: await p.context().storageState() });
    q.on("pageerror", e => problems.push(name + " at 390 px: page error: " + e.message));
    await q.goto(base + "/#" + name);
    await q.waitForSelector("nav[aria-label=Pages]:visible");
    await q.waitForTimeout(2500);
    await q.screenshot({ path: `${OUT}/real-${name}-phone-dark.png` });
    if (await q.evaluate(() => document.documentElement.scrollWidth > innerWidth)) problems.push(name + " at 390 px: the page is wider than the screen");
    await q.close();
  }
  await b.close();
  console.log("requests that are not GET: " + (posts.join(", ") || "none"));
}


// ---- The sample data ----
// The checks run in some parts at the same time (see the end of the file). Each part has its own port.
const PART = Number(process.env.PART || 0);
const PARTS = Number(process.env.PARTS || (local ? Math.min(6, require("os").availableParallelism()) : 6));
const now = new Date("2026-12-09T08:00:00Z");
const ago = h => new Date(now - h * 3600e3).toISOString();
const later = h => new Date(+now + h * 3600e3).toISOString();
const issue = { kind: "issue", issue: "DEMO-12", title: "Add the export button", status: "in_progress", agent: "Builder", workspace: "demo", platform: "multica", workspace_id: taskPages ? taskPages.WS : "", issue_id: taskPages ? taskPages.ISSUE : "" };
const job = (id, st, more) => Object.assign({ id, state: st, repo: "demo/app", cmd: "xcodebuild test -scheme App", dir: "/results/" + id, queued: ago(0.4), timeout_s: 1800, label: issue }, more);

function state(origin, w) {
  const variant = w.variant;
  const logins = [
    { program: "agy", kind: "agent", state: "ok", since: ago(130), help: "9.1", can_sign_in: true, device: true, signing_in: variant === "agy-paste",
      sign_in_paste: variant === "agy-paste", sign_in_link: variant === "agy-paste" ? "https://accounts.google.com/o/oauth2/auth?client_id=sample&state=sample" : undefined },
    { program: "claude", kind: "token", state: "ok", since: ago(24 * 12), ends: new Date(+now + 353 * 864e5).toISOString(), help: "2.2", can_sign_in: true, signing_in: variant === "paste" || variant === "starting", device: true,
      sign_in_paste: variant === "paste", sign_in_link: variant === "paste" ? "https://claude.com/cai/oauth/authorize?code=true&state=sample" : undefined },
    { program: "codex", kind: "broker", state: "ok", last_refresh: ago(3), help: "11", can_sign_in: true, signing_in: variant === "open" || variant === "device", device: true,
      sign_in_code: variant === "device" ? "ABCD-12345" : undefined, sign_in_link: variant === "device" ? "https://auth.openai.com/codex/device" : undefined },
    { program: "grok", kind: "broker", state: "ended", error: "http 400 invalid_grant", help: "11", can_sign_in: true, signing_in: false, device: true,
      sign_in_error: variant === "error" ? "the program ended with exit code 1: access_denied" : undefined },
  ];
  for (const l of logins) Object.assign(l, (w.logins || {})[l.program]);
  const win = (name, used, h) => ({ name, used_percent: used, resets: later(h) });
  logins[1].usage = variant === "usage-error" ? { windows: [], checked: ago(0.1), error: "the Claude program did not answer" }
    : variant === "usage-wait" ? undefined : { windows: [win("5 hours", 24, 2.5), win("7 days", 43, 124)], checked: ago(0.05) };
  logins[2].usage = variant === "usage-limit" ? { plan: "plus", limited: true, windows: [win("5 hours", 100, 1.2), win("7 days", 97, 30)], checked: ago(0.02) }
    : { plan: "plus", windows: [win("5 hours", 47, 3.47), win("7 days", 84, 10)], checked: ago(0.02) };
  logins[0].usage = variant === "usage-error" ? { windows: [], checked: ago(0.1), error: "there is no Antigravity sign-in to ask with" }
    : { windows: [{ group: "Claude and GPT models", name: "5 hours", used_percent: 0, resets: "0001-01-01T00:00:00Z" }, { group: "Claude and GPT models", name: "7 days", used_percent: 25, resets: "0001-01-01T00:00:00Z" }], checked: ago(0.02) };
  // usage-limit: the Grok period was reset a short time ago, nothing is used.
  logins[3].usage = { windows: [variant === "usage-limit" ? win("7 days", 0, 168) : win("7 days", 5, 0.6)], checked: ago(0.02) };
  if (w.nullUsage) logins[2].usage = { windows: null, checked: ago(0.1), error: "Codex gave no usage data" };
  if (variant === "missing") logins[1] = { program: "claude", kind: "token", state: "missing", help: "2.2", can_sign_in: true, signing_in: false, device: true };
  if (w.onb.programs) for (const i of [1, 2]) if (!w.onb.programs.includes(logins[i].program)) Object.assign(logins[i], { state: "missing", usage: undefined });
  const backup = variant === "backup-late"
    ? { on: true, error: "", backup: { time: ago(3), ok: false, error: "pg_dump: error: connection to server at \"postgres\" failed", copy: "20261209T050000Z", stale: true },
      restore_test: { time: ago(30), ok: true, error: "", copy: "20261208T100000Z", stale: true } }
    : variant === "backup-none" ? { on: true, error: "No backup status", backup: {}, restore_test: {} }
    : { on: true, error: "", backup: { time: ago(0.4), ok: true, error: "", copy: "20261209T070000Z", bytes: 61234567, stale: false },
      restore_test: { time: ago(6), ok: true, error: "", copy: "20261209T020000Z", stale: false } };
  const macs = w.macs ? mac.stateMacs(w) : variant === "no-macs" ? [] : variant === "mac-off" ? [{ name: "mac-1", online: false, busy: false, vm_on: false, places: 1, jobs: [] }]
    : variant === "jobs" ? [{ name: "mac-1", online: true, busy: true, vm_on: true, places: 2, jobs: [job("job-1", "running", { started: ago(0.2), attempt: 2, fault: "disk-full" }),
      job("job-4", "running", { started: ago(0.1), cmd: "maestro test flows", label: Object.assign({}, issue, { issue: "DEMO-14", title: "Show the list of exports" }) })],
      note: { health: { free_kb: 9437184, procs: 2301, proc_limit: 2666, at: ago(0.05) }, fault: "disk-full", fault_at: ago(0.3) }, fault_text: "the disk of the build VM was full" }]
    : [{ name: "mac-1", online: true, busy: false, vm_on: true, places: 1, jobs: [], note: { health: { free_kb: 141557760, procs: 214, proc_limit: 2666, at: ago(0.1) } } }];
  const doctor = variant === "backup-late" ? { on: true, time: ago(0.5), ok: false, problems: ["image missing: groundcrew-sandbox:0.1.0", "backup: the status file is old"], stale: false }
    : variant === "backup-none" ? { on: true, time: "0001-01-01T00:00:00Z", ok: false, problems: [], stale: true }
    : variant === "mac-off" ? { on: true, time: ago(5), ok: true, problems: [], stale: true }
    : { on: true, time: ago(0.2), ok: true, problems: [], stale: false };
  const local = id => ({ kind: "task", task: id });
  const sandboxes = variant === "task-sandboxes" ? [
    { key_id: "key-1", label: local("77aa00bb11cc"), state: "running", old: false, can_delete: false, runs: [{ id: "run-1", program: "claude", state: "running", since: ago(0.3), label: local("77aa00bb11cc"), can_stop: true }] },
    { key_id: "key-2", label: local("3f9a1c22"), state: "idle", old: false, can_delete: true, runs: [] },
    { key_id: "key-3", label: local("0ld0ld0ld0ld"), state: "paused", old: false, can_delete: true, runs: [] },
    { key_id: "key-4", label: { kind: "task", agent: "Helper", workspace: "demo" }, state: "paused", old: false, can_delete: true, runs: [] },
  ] : w.manyRuns ? Array.from({ length: w.manyRuns }, (x, i) => {
    const label = { ...issue, issue: "DEMO-" + (20 + i), issue_id: "issue-" + i, title: ["Add the export button", "The list of the invoices is slow when a customer has more than one thousand of them", "Correct the text of the sign-in page"][i % 3], agent: ["Leo", "Ivy", "Release Manager", "Zoe"][i % 4] };
    return { key_id: "key-" + i, label, state: "running", old: false, can_delete: false, runs: [{ id: "run-" + i, program: ["claude", "codex", "agy", "grok"][i % 4], state: "running", since: ago(0.13 * (i + 1)), step: i % 2 ? "Runs the tests of the package invoices and reads the report" : "", step_at: ago(0.01), label, can_stop: true }] };
  }) : variant === "no-sandboxes" ? [] : [
    { key_id: "key-1", label: issue, state: "running", old: false, can_delete: false, runs: w.stopped ? [] : [{ id: "run-1", program: "claude", state: "running", since: ago(0.3), label: issue, can_stop: true }] },
    { key_id: "key-2", label: { kind: "chat", agent: "Helper", workspace: "demo" }, state: "paused", last: ago(5), old: true, can_delete: true, runs: [] },
  ];
  const limits = variant === "limit" && !w.released ? {
    blocks: [{ program: "claude", reason: "5 hour limit reached", since: ago(0.5), until: later(2) }],
    waits: [{ key_id: "key-1", key: { platform: "multica", workspace_id: "ws-1", agent_id: "agent-1", kind: "issue", parent_id: "DEMO-12" }, program: "claude", since: ago(0.4) },
      { key_id: "key-2", key: { platform: "multica", workspace_id: "ws-1", agent_id: "agent-2", kind: "chat", parent_id: "chat-7" }, program: "claude", since: ago(0.2) }],
  } : variant.startsWith("limit-no-waits") && !w.released ? { blocks: [{ program: "claude", reason: "5 hour limit reached", since: ago(0.5), until: later(2), ...(variant.endsWith("guess") ? { guess: true } : {}) }], waits: [] } : { blocks: [], waits: [] };
  const faults = variant === "fault" && !w.hidden ? [{ id: "f1", at: ago(0.1), label: issue, text: "the sandbox did not start: image missing" }] : [];
  const audio = [{ label: { kind: "issue", issue: "DEMO-2", title: "New game: Puffer Breath" }, used: { voice_chars: 941, sounds: 10, music: 2 } }];
  return { upgrades: w.upgrades, now: w.now || now, started: w.started || ago(2), version: w.version || "abc1234", image: "img", platforms: { multica: "Multica", ...w.titles }, backup, doctor, faults, code_needs: w.codeNeeds, sandboxes: [...sandboxes, ...(w.moreSandboxes || [])], macs,
    queue: w.queued ? w.queued : variant === "jobs" ? [job("job-2", "queued", { position: 1 })] : [],
    last_jobs: w.lastJobs ? w.lastJobs : variant === "jobs" ? [job("job-0", "passed", { started: ago(3), ended: ago(2.5), exit_code: 0 }), job("job-00", "failed", { started: ago(5), ended: ago(4.5), exit_code: 65 }),
      job("job-000", "failed", { started: ago(7), ended: ago(6.5), exit_code: 1, error: "this job filled the disk of the build VM: 38.2 GiB free at the start, 0.0 GiB at the lowest. The broker does not run it again. Use less disk space, then send the job again. The log can also show failures of the code" })] : [],
    logins, limits, lock: w.lock, page_url: variant === "lan" ? "http://localhost:3200" : origin, audio_on: true, connectors_on: !w.noConnectors, audio_limit: { voice_chars: 10000, sounds: 20, music: 3 }, audio,
    test_accounts: [], mobbin: { state: "ok", connected: ago(6), page_url: origin }, clean_up: !!w.cleaning, update: w.update,
    log: [{ at: ago(0.1), text: "run run-1 started for DEMO-12" }, { at: ago(0.3), text: "sandbox key-2 paused" }] };
}

// The daily check. After "Check now" the first answer is the old result (the
// broker starts the check after its answer), then the check runs, then the new result is there.
const checkResult = (at, agyOK) => ({ at, running: false, programs: [{ program: "claude", ok: true, version: "2.1.4 (Claude Code)" }, { program: "codex", ok: true, version: "codex-cli 0.98.0" },
  agyOK ? { program: "agy", ok: true, version: "1.20.6" } : { program: "agy", ok: false, error: "agy: command not found" }, { program: "grok", ok: true }] });
function programCheck(w) {
  if (w.checkStep) w.checkStep++;
  if (w.checkStep === 3) w.check.running = true;
  if (w.checkStep > 4) { w.check = checkResult(now.toISOString(), true); w.checkStep = 0; }
  return w.check;
}
const settingsData = w => ({
  program_check: w.check ? programCheck(w) : undefined,
  fixed_hosts: { claude: ["api.anthropic.com"], codex: ["api.openai.com", "chatgpt.com"], agy: ["cloudcode-pa.googleapis.com", "oauth2.googleapis.com"], grok: ["api.x.ai"],
    github: ["github.com", "api.github.com", "codeload.github.com", "objects.githubusercontent.com", ...Array.from({ length: 12 }, (x, i) => "results" + i + ".blob.example.net")], packages: ["registry.npmjs.org", "proxy.golang.org", "sum.golang.org"] },
  extra_hosts: w.hosts,
  versions: [{ part: "broker", version: "abc1234", ok: true }, { part: "opensandbox", version: "0.9.2", ok: true }, { part: "openconnector", ok: false, error: "HTTP 503" }],
});

// The tool skills (GET /api/skills). w.downloaded is the time of the last download.
const skillRow = (name, agents, why) => ({ name, description: "What the skill " + name + " is for.", on: !why, agents, why: why || "" });
const skillsData = w => ({ version: "abc1234", downloaded: w.downloaded, skills: [
  skillRow("usage", ["all"]), skillRow("web-fetch", w.manyAgents || ["all"]), skillRow("connector", ["app-leo", "web-zoe", "8f1c2a9e-4b7d-4c31-9a55-0d6e2f8b41c7"]),
  skillRow("macos-run", [], "No agent can send macOS jobs."), skillRow("linux-run", [], "There is no Linux machine that joined."), skillRow("audio", [], "Audio has no key."), skillRow("mobbin", [], "Mobbin is not signed in.")] });

// The page Keys (GET /api/keys). w.keysEnding: the GitHub token ends in 12 days.
const keyRow = (id, title, who, kept, page, more) => Object.assign({ id, title, who, kept, state: "ok", ends: null, since: ago(24 * 12), page }, more);
const keysData = w => ({
  store: w.storePlain ? { title: "built-in", place: "On this computer, not encrypted: the key file of the store is not there.", encrypted: false, count: 5, ...(w.storeExtra || {}) }
    : { title: "built-in", place: "On this computer, encrypted.", encrypted: true, count: 5, ...(w.storeExtra || {}) },
  hand_files: w.handFiles || [],
  tools_error: w.toolsDown ? "OpenConnector does not answer, so the keys of the tools are not in this list." : undefined,
  keys: [
    keyRow("signin-claude", "Claude sign-in", "Each task of Claude, in its sandbox. A task can read it.", "store", "access", { ends: new Date(+now + 353 * 864e5).toISOString() }),
    keyRow("signin-codex", "Codex sign-in", "Each task of Codex, in its sandbox, with no renew key. A task can read it.", "store", "access", { ends_text: "Renewed by Groundcrew" }),
    keyRow("github-token", "GitHub token", "Each task, through the GitHub proxy. No sandbox has it. A macOS job gets it. 2 repositories.", "store", "access/github",
      w.keysEnding ? { state: "ending", ends: new Date(+now + 12 * 864e5).toISOString(), warn: "The GitHub token ends in 12 days. After that, your agents cannot push." } : { ends: new Date(+now + 78 * 864e5).toISOString() }),
    keyRow("github-proxy-ca", "Certificate key of the GitHub proxy", "The broker only. Groundcrew made it.", "store", "settings/health", { ends_text: "Renewed by Groundcrew" }),
    ...(w.toolsDown ? [] : [keyRow("connector:linear", "Linear key", "All agents, through the broker: read actions only. No sandbox has it.", "connector", "tools/linear", { ends_text: "No end that Groundcrew knows", since: null })]),
    keyRow("adapter:multica", "Multica tokens", "The adapter for Multica. Not the broker, not a sandbox.", "adapter", "settings/platform", { ends_text: "No end that Groundcrew knows", since: null }),
    keyRow("machine:studio", "Mac “studio”", "That machine, to take macOS jobs. The broker keeps only a SHA-256 of its token.", "machine", "machines", { ends_text: "No end", since: null }),
  ],
});
// The browsers that are signed in (GET /api/sessions).
const SAMPLE_QR_PNG = "data:image/png;base64,iVBORw0KGgoAAAANSUhEUgAAAKUAAAClCAAAAAAYQGIGAAABwUlEQVR42u3bS3LDIBBFUW/B+19sMkxVCjr3oY9p5TJylSzpaNDQNPD66tBeKlWqVKnymcr33230hJ8Loz/Xt9G3qVTZQTkNs19X33EbfRJ9m0qVbZT0+aM76k9a7BpUqnyccgocBXD9PJUq/5mSJo/Td6hU+ThlNAkDc7fae00WrFLl7crFGdbirwsrMCpV3qmkLfqGOpQvrP6rVHmnMh8DwdW6tkHHWZUqOygjW33vNI2khRCVKtsowbgIqul5lnrmOK5S5QeVdFijq1JRhzDlq1S5uRIsuoK6Op2TRdVClSrbKOv1Wzoxo0tTC1mwSpWbKWnKGKWHdRTTDkGlyg5KYIs2hoNaIgh5lSo3Vy4OdVFCmW9NUqmylxIMa/V4l59MWt0zqFJlAyXNOesL4GsOxbhKlZ9W5rlk1BdQuUqVDZV5vfzwDtaaqlLl5sojeyOi4giNdpUq2yijkw2LHQKIe5JfqlS5ozKP7GiHd159VKmylxKsHdXRSYuHZ572UKmylTK6je4nOj3GVarcTElPK0UzsdNHSJUqb1dGNXTw4sXSiUqVvZQg9wP7Ual8YS+rSpU7KjduKlWqVKnyScpvnRbRJFwGU2AAAAAASUVORK5CYII=";
const sessions = () => [
  { id: "a1b2c3d4e5f6", browser: "Chrome on macOS", method: "link", from: "terminal", signed_in: ago(24 * 8), last_use: ago(0), current: true },
  { id: "0f9e8d7c6b5a", browser: "Safari on iPhone", method: "scan", from: "Chrome on macOS", signed_in: ago(24 * 8), last_use: ago(72), current: false },
];
const defaultPasskeys = () => [
  { id: "pk1122334455", name: "Passkey on macOS", rp_id: "localhost", added: ago(24 * 5), last_use: ago(2) },
];
const defaultNetwork = () => ({ open: false, one_container: false, helper: true, port: 3200, addresses: ["192.0.2.10"], qr_url_base: "", command: "groundcrew network open", work: null });

// The onboarding (GET /api/onboarding). w.onb is what the fake broker knows:
// the state of each step comes from it, as in the real broker.
const PROMPT = "Write the file hello.txt in the current folder. It must have only one short sentence: say which program you are and that you work in a sandbox.";
const firstRun = more => Object.assign({ task: "aa918130580d", program: "claude", agent: "claude", prompt: PROMPT, state: "done", started: ago(0.1), seconds: 38, exit_code: 0, error: "",
  output: ["I make the file hello.txt.", "I wrote hello.txt with one line."] }, more);
const onbSamples = {
  connect: () => ({ programs: [], github: "todo", first: null }),
  github: () => ({ programs: ["claude"], github: "todo", first: null }),
  "first-run-done": () => ({ programs: ["claude"], github: "done", first: firstRun() }),
  old: () => ({ programs: ["claude"], github: "done", first: firstRun(), images: "old" }),
};
// The commands of the Docker host: those of the repository, or those of a release.
const commandsOf = prefix => prefix ? { install: prefix + " install", update: prefix + " update", open: prefix + " open", cli: prefix.startsWith("docker exec ") ? "curl -fsSL https://ez2.dev/groundcrew/install.sh | sh" : "", folder: false }
  : { install: "sh scripts/onboard.sh install", update: "sh scripts/onboard.sh update", open: "sh scripts/onboard.sh portal-link", cli: "sh scripts/onboard.sh cli", folder: true };
// onb gives a sample to the fake broker, with changes.
const onb = (name, more) => x => { x.onb = Object.assign(onbSamples[name](), more); };
function onboarding(o) {
  const host = id => ({ id, part: "core", who: "terminal", state: "done", detail: "The broker runs." });
  const step = (id, who, state, more) => Object.assign({ id, part: "core", who, state }, more);
  const f = o.first;
  const steps = [host("engine"), host("settings"),
    o.download && o.download.state === "running" ? step("images", "groundcrew", "running", { detail: `The sandbox downloads: ${o.download.percent}%.` })
    : o.download ? Object.assign(host("images"), { state: "failed", detail: `The download of the sandbox stopped at ${o.download.percent}%.`, do: commandsOf(o.prefix).install, where: "the Docker host" })
    : o.images ? Object.assign(host("images"), { state: o.images, detail: { old: "The images are from the commit 85e5dc0. The repository folder is at the commit 33b2147.", failed: "The build of the images failed.", todo: "The script gave no check of this step." }[o.images], do: "sh scripts/onboard.sh install", where: "the Docker host" }) : host("images"),
    host("services"),
    o.download ? step("sandbox_check", "groundcrew", "todo", { detail: "This check starts after the download of the sandbox." }) : step("sandbox_check", "groundcrew", o.check || "done", { detail: { failed: "codex: no answer", todo: "The daily check is off." }[o.check] }),
    !o.programs || o.programs.length ? step("sign_in", "person", "done") : step("sign_in", "person", "todo", { detail: "claude: missing; codex: missing", say: "Open the portal. It shows your step: connect Claude or Codex." }),
    step("github", "person", o.github, { source: o.source, detail: o.detail || { failed: "GitHub refused the token (HTTP 401).", running: "Groundcrew checks the token with GitHub." }[o.github] }),
    step("first_run", "person", f ? f.state : "todo", f && f.state === "failed" ? { detail: f.error || "exit code " + f.exit_code } : {})];
  // The optional parts, as in the real broker. o.parts: the choices. o.files:
  // the parts that files set up. o.more: the other steps of each part.
  const coreDone = steps.every(x => x.state === "done" || x.state === "skipped");
  for (const id of o.partList || ["multica", "macos"]) {
    // o.adds: the adapters that are not installed, with their text. With the setup helper, a click adds them.
    const adds = (o.adds || {})[id] && { detail: o.adds[id], ...(o.noHelper ? {} : { act: "add_adapter" }) };
    const choice = (o.parts || {})[id], file = (o.files || []).includes(id), q = (state, more) => ({ id, part: id, who: "person", state, ...(file ? {} : adds), ...more });
    if ((o.removes || {})[id]) {
      steps.push({ id, part: id, who: "groundcrew", state: "running", detail: o.removes[id] });
      continue;
    }
    if ((o.away || []).includes(id) && (file || choice === "yes")) {
      steps.push({ id, part: id, who: "groundcrew", state: "failed", detail: "The adapter of " + id + " does not answer." });
      continue;
    }
    if (file) steps.push(q("done", { source: "file", detail: "The files of this installation set up this part." }));
    else if (choice === "yes") steps.push(q("done", { source: "page" }));
    else if (choice === "no") steps.push(q("skipped"));
    else if (coreDone) steps.push(q("ask", { say: "This part can wait." }));
    if (file || choice === "yes") steps.push(...((o.more || {})[id] || []).map(x => ({ part: id, who: "person", ...x })));
  }
  // A question comes only when no other step is open.
  const openSteps = steps.filter(x => x.state !== "done" && x.state !== "skipped"), next = openSteps.find(x => x.state !== "ask") || openSteps[0];
  return { version: "85e5dc0", engine: o.engine === null ? null : { name: "Docker 29", tested: true }, next: next ? next.id : null, steps, active_runs: 0, agent_seen: ago(0.2), addresses: o.addresses || [], mac: o.mac || null,
    client: o.client || null, first_run: f, first_run_prompt: PROMPT, first_run_file: f && f.state === "done" && !o.noFile ? { name: "hello.txt", bytes: 61, text: o.said } : null, flow: !!o.flow, github: o.token || null, commands: commandsOf(o.prefix), download: o.download || null };
}

// The tasks (GET /api/tasks). lines are the complete lines, open is the line
// with no end yet. later: the lines that come at each read after the first one.
const PR_LINE = "I opened https://github.com/demo/app/pull/12.";
const task = more => Object.assign({ task: "3f9a1c22", program: "claude", agent: "claude", prompt: "Fix the failing test and open a pull request", repo: "demo/app", ref: "", from: "page",
  state: "done", stopping: false, started: ago(0.2), seconds: 252, exit_code: 0, error: "", runs: 1, dropped: 0, lines: [], open: "", later: [], reads: 0 }, more);
const twelveLines = ["Cloning into 'app'...", "I read the failing test first.", "The test failed because the date had no time zone.", "I corrected the date in src/export.js.", "I ran the tests again.",
  "PASS  export: makes a file", "PASS  export: has the date in UTC", "PASS  export: refuses an empty list", "12 tests passed.", "The old pull request is https://github.com/demo/app/pull/9.", PR_LINE, "The task is complete."];
const running = more => task(Object.assign({ state: "running", seconds: 14, exit_code: null, lines: ["Cloning into 'app'...", "I read the failing test first."], later: [["The test failed because the date had no time zone.", "I corrected it."]] }, more));
const newClient = { cli: "85e5dc0", skill: "85e5dc0", skill_current: "85e5dc0", seen: ago(1) };
const useSamples = {
  "start-new": x => { x.onb.programs = ["claude"]; },
  "start-ready": x => { x.onb.programs = ["claude", "codex"]; x.onb.client = newClient; },
  "task-done": x => { x.tasks = [task({ lines: twelveLines })]; },
  "task-running": x => { x.tasks = [running()]; },
};
function taskView(t, after) {
  const { lines, open, later, reads, dropped, ...v } = t, last = dropped + lines.length, from = Math.max(after, dropped);
  return { ...v, output: [...lines.slice(from - dropped), ...(open ? [open] : [])], first_line: from + 1, lines: last };
}
function tasksAPI(p, u, method, json, fail) {
  if (p === "/api/tasks" && method === "GET") return w.tasksDown ? fail(500, "the tasks are not readable") : { body: { tasks: w.tasks.map(t => ({ ...taskView(t, 0), output: [] })) } };
  if (p === "/api/tasks") {
    const q = json(), old = w.tasks.find(t => t.task === q.task);
    if (!q.prompt) return fail(400, "the prompt is empty");
    if (q.continue && old.state === "running") return fail(409, "This task runs now.");
    if (q.repo && !/^[A-Za-z0-9][A-Za-z0-9_.-]*\/[A-Za-z0-9_.-]+$/.test(q.repo)) return fail(400, "The repository must have the form owner/name.");
    if (q.continue) Object.assign(old, { state: "running", exit_code: null, error: "", prompt: q.prompt, seconds: 0, runs: old.runs + 1, lines: [...old.lines, "--- " + q.prompt + " ---"] });
    else w.tasks.unshift(running({ task: "77aa00bb11cc", program: q.program, prompt: q.prompt, repo: q.repo || "", ref: q.ref || "" }));
    return { status: 201, body: taskView(q.continue ? old : w.tasks[0], 0) };
  }
  const [, id, part] = p.match(/^\/api\/tasks\/([^/]*)(\/stop|\/jobs)?$/) || [], t = w.tasks.find(x => x.task === id), stop = part === "/stop";
  if (part === "/jobs") return { body: { jobs: w.taskJobs || [] } };
  if (!t) return fail(404, "there is no task with this ID");
  if (stop) { t.stopping = true; return {}; }
  if (t.reads++ && t.later.length) { t.lines = [...t.lines, ...t.later.shift()]; t.open = ""; }
  return { body: taskView(t, Number(u.searchParams.get("after") || 0)) };
}

// ---- The sample server. w is the world of one check: what the fake broker knows. ----
let w;
function reset(variant) {
  w = { variant, signedIn: true, calls: [], gets: [], services: tools.services(), code: code.accounts(), codeNeeds: [], hosts: ["*.pythonhosted.org", "pypi.org"], down: false, settingsDown: false, downloaded: null, check: checkResult(ago(5), false), checkStep: 0, tasks: [], sessions: sessions(), passkeys: defaultPasskeys(), network: defaultNetwork(), pairPollState: "waiting", onb: onbSamples["first-run-done"]() };
  w.onb.programs = null; // the sign-ins of the state
}
if (!process.env.PORTAL_URL) reset("base");
const CSP = "default-src 'none'; script-src 'self'; style-src 'self'; connect-src 'self'; img-src data:; media-src 'self'; font-src 'self'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'";
function api(u, body, origin, method) {
  const p = u.pathname, json = () => { try { return JSON.parse(body || "{}"); } catch (e) { return {}; } };
  const fail = (status, error) => ({ status, body: { error } });
  const hostName = (() => { try { return new URL(origin).hostname; } catch { return ""; } })();
  const pkEligible = hostName === "localhost" || origin.startsWith("https://");
  if (p === "/api/sign-in/options") return { body: { open: !!w.adminOpen, passkey: !w.adminOpen && !!w.hasPasskey && pkEligible, passkey_eligible: pkEligible } };
  if (p === "/api/sign-in/request") {
    if (w.adminOpen) return fail(409, "This portal needs no sign-in.");
    if (w.pairFull) return fail(429, "Too many devices wait for a sign-in. Try again in 5 minutes.");
    return { body: { code: "K4T 9MX", secret: "sample-pair-secret", expires_in: 300 } };
  }
  if (p === "/api/sign-in/poll") {
    const st = w.pairPollState || "waiting";
    if (st === "signed_in") w.signedIn = true;
    return { body: { state: st } };
  }
  if (p === "/api/sign-in/passkey/begin") return { body: { ceremony_id: "c-login", publicKey: { challenge: "AQID", rpId: hostName || "localhost", userVerification: "required" } } };
  if (p === "/api/sign-in/passkey/finish") { w.signedIn = true; return {}; }
  if (p === "/api/sign-in/link") { if (json().code !== "good-code") return fail(401, "This link was used, or it is too old."); w.signedIn = true; return {}; }
  if (!w.signedIn) return fail(401, "Sign in first.");
  if (p === "/api/sign-out") { w.signedIn = false; return {}; }
  if (p === "/api/state") return w.stateDown ? fail(502, "the broker starts") : { body: state(origin, w) };
  if (p === "/api/keys") return w.keysDown ? fail(502, "the keys are not readable") : { body: keysData(w) };
  if (p.startsWith("/api/unlock")) { const r = lockScreens.api(w, p, method, json, fail); if (r) return r; }
  if (p === "/api/sessions") return { body: { open: !!w.adminOpen, sessions: w.adminOpen ? [] : w.sessions, passkeys: w.adminOpen ? [] : w.passkeys, passkey_eligible: pkEligible, passkey_rpid: hostName, network: w.network } };
  if (p === "/api/sessions/sign-out-all") { w.sessions = []; w.passkeys = []; w.hasPasskey = false; w.signedIn = false; return {}; }
  if (/^\/api\/sessions\/[a-z0-9]+\/sign-out$/.test(p)) { const id = p.split("/")[3]; if (!w.sessions.some(x => x.id === id)) return fail(404, "This browser is not in the list. It signed out already, or its session ended."); w.sessions = w.sessions.filter(x => x.id !== id); return {}; }
  if (p === "/api/passkeys/register/begin") return { body: { ceremony_id: "c-reg", publicKey: { challenge: "AQID", rp: { id: hostName || "localhost", name: "Groundcrew" }, user: { id: "BAUG", name: "owner@localhost", displayName: "Groundcrew owner" }, pubKeyCredParams: [{ type: "public-key", alg: -7 }] } } };
  if (p === "/api/passkeys/register/finish") { const pk = { id: "pk-new-1", name: "Passkey on macOS", rp_id: hostName || "localhost", added: ago(0) }; w.passkeys = [pk, ...w.passkeys]; w.hasPasskey = true; return { body: { passkey: pk } }; }
  if (/^\/api\/passkeys\/[^/]+$/.test(p) && method === "DELETE") { const id = p.split("/")[3]; if (!w.passkeys.some(x => x.id === id)) return fail(404, "This passkey is not in the list."); w.passkeys = w.passkeys.filter(x => x.id !== id); return {}; }
  if (p === "/api/sign-in/requests/check") {
    const code = (json().code || "").toUpperCase().replace(/[^A-Z0-9]/g, "");
    if (code === "LOCKED") return fail(429, "Too many incorrect codes. Wait 1 minute, then try again.");
    if (code !== "K4T9MX") return fail(404, "There is no device with this code. Look at its page again: a code is good for 5 minutes.");
    return { body: { code: "K4T 9MX", browser: "Edge on Windows", address: "http://192.0.2.10:3200" } };
  }
  if (p === "/api/sign-in/requests/permit") {
    w.sessions = [w.sessions[0], { id: "edge11223344", browser: "Edge on Windows", method: "code", from: "Chrome on macOS", address: "http://192.0.2.10:3200", signed_in: ago(0), last_use: ago(0), current: false }, ...w.sessions.slice(1)];
    return { body: { code: "K4T 9MX", browser: "Edge on Windows", address: "http://192.0.2.10:3200" } };
  }
  if (p === "/api/sign-in/requests/refuse") return {};
  if (p === "/api/network") {
    const open = !!json().open;
    w.network = { ...w.network, open, qr_url_base: open ? "http://192.0.2.10:3200" : "", command: open ? "groundcrew network close" : "groundcrew network open" };
    return { status: 202 };
  }
  if (p === "/api/link") {
    if (json().qr) {
      if (!w.network.qr_url_base) return fail(409, "This portal opens only on this computer.");
      return { body: { url: w.network.qr_url_base + "/#link=good-code", address: w.network.qr_url_base, qr: SAMPLE_QR_PNG, expires_in: 300 } };
    }
    return { body: { url: origin + "/#link=good-code" } };
  }
  if (p === "/api/onboarding") return w.onbDown ? fail(502, "the state is not readable") : { body: onboarding(mac.onb(w)) };
  if (p === "/api/onboarding/flow") { w.onb.flow = json().open; return {}; }
  if (p === "/api/onboarding/parts") {
    const { part, choice } = json();
    if (w.onb.partFault) return fail(409, w.onb.partFault);
    w.onb.parts = { ...w.onb.parts, [part]: choice };
    return {};
  }
  if (p === "/api/onboarding/github") {
    if (method === "DELETE") { w.onb.github = "todo"; delete w.onb.source; return {}; }
    const { token, skip } = json();
    if (token === undefined) { w.onb.github = skip ? "skipped" : "todo"; return {}; }
    if (!token) return fail(400, "The token must be one line with no space in it.");
    if (token !== "sample-token-good") return fail(400, "GitHub refused the token (HTTP 401).");
    w.onb.github = w.onb.slow ? "running" : "done";
    return {};
  }
  if (p === "/api/onboarding/first-run") {
    if (w.onb.busy) return fail(409, "a first run is active");
    w.onb.first = firstRun({ program: json().program, state: "running", seconds: 2, exit_code: null, output: [] });
    return { status: 202 };
  }
  if (p === "/api/platforms" && method === "GET") return w.platforms ? cards.api(w, p, method, json, fail) : w.multicaDown ? fail(w.multicaDown, "the settings are not readable") : { body: [multica.platform(w)] };
  if (p === "/api/platforms/multica/act" && method === "POST") return multica.act(w, json, fail);
  if (/^\/api\/platforms\/[^/]+\/(act|adapter)$/.test(p)) return cards.api(w, p, method, json, fail);
  if (p.startsWith("/api/platforms/own/")) return own.task();
  if (p.startsWith("/api/platforms/")) return taskPages.api(w, p, u, fail);
  if (p === "/api/artifacts") return w.artifactsDown ? fail(502, "The artifact service does not answer.") : { body: { on: w.artifactsOn !== false, artifacts: w.artifacts || [] } };
  if (p.startsWith("/api/tasks")) return tasksAPI(p, u, method, json, fail);
  if (p === "/api/runs/run-1/stop") { w.stopped = true; return {}; }
  if (p === "/api/clean-up") { w.cleaning = true; return {}; }
  if (p === "/api/limits/claude/release") { w.released = true; return {}; }
  if (p === "/api/faults/f1/hide") { w.hidden = true; return {}; }
  if (/^\/api\/macs(\/|$)/.test(p)) return mac.api(w, p, method, json, fail);
  if (p === "/api/skills") return w.skillsDown ? fail(w.skillsDown, "the skills are not readable") : { body: skillsData(w) };
  if (p === "/api/settings") return w.settingsDown ? fail(502, "the settings file is not readable") : { body: settingsData(w) };
  if (method === "POST" && w.upgrades && p.startsWith("/api/updates/")) {
    if (p === "/api/updates/manual") w.upgrades.automatic = false;
    else if (p === "/api/updates/automatic") w.upgrades.automatic = true;
    else if (p === "/api/updates/gc-manual") { w.upgrades.gc_automatic = false; delete w.upgrades.gc_planned_at; }
    else if (p === "/api/updates/gc-automatic") { w.upgrades.gc_automatic = true; w.upgrades.gc_planned_at = "2026-12-10T08:00:00Z"; }
    else if (p === "/api/updates/groundcrew") { w.upgrades.busy = "Checking the signature"; w.upgrades.gc_busy = "Checking the signature"; }
    else if (p === "/api/updates/all") w.upgrades.busy = "Getting Groundcrew";
    else if (p === "/api/updates/check") {
      w.upgrades.checked = w.now || now;
      if (w.checkClearsError) delete w.upgrades.error;
      if (w.checkStarted) w.checkStarted();
      return { status: 202, wait: w.checkHold };
    }
    else return fail(400,"Unexpected action");
    return {};
  }
  if (p === "/api/settings/check") { if (w.check.running || w.checkStep) return fail(409, "a check runs now"); w.checkStep = 1; return {}; }
  if (p === "/api/settings/hosts") {
    const bad = json().hosts.find(h => /^[0-9.]+$/.test(h));
    if (bad) return fail(400, JSON.stringify(bad) + " is not a host name: use a name such as pypi.org or *.pythonhosted.org (no address, no port, no path)");
    w.hosts = json().hosts.slice().sort();
    return {};
  }
  if (p.startsWith("/api/own-agents")) return own.api(w, p, json, fail);
  if (p.startsWith("/api/code-accounts")) return code.api(w, p, method, json, fail);
  if (p === "/api/agents" || /^\/api\/connectors(\/|$)/.test(p)) return tools.api(w, p, u, method, json, fail, origin);
  if (w.signIns && p.startsWith("/api/logins/")) return onboardingScreens.signIn(w, p, json, fail);
  if (/^\/api\/(logins|sandboxes|jobs|mobbin)\//.test(p)) return {};
  return fail(404, "no such path");
}
// sendFilm answers as http.ServeContent: also one part of the film.
function sendFilm(q, r, film) {
  const [, from, to] = (q.headers.range || "").match(/^bytes=(\d+)-(\d*)$/) || [], a = Number(from || 0), z = to ? Number(to) : film.length - 1;
  r.statusCode = from === undefined ? 200 : 206;
  if (from !== undefined) r.setHeader("content-range", "bytes " + a + "-" + z + "/" + film.length);
  r.setHeader("accept-ranges", "bytes");
  r.setHeader("content-type", "video/webm");
  r.setHeader("content-length", z - a + 1);
  r.end(film.subarray(a, z + 1));
}
const srv = http.createServer((q, r) => {
  const u = new URL(q.url, "http://x"), world = w;
  let body = "";
  q.on("data", d => { body += d; });
  q.on("end", async () => {
    if (u.pathname === "/oauth-start") return r.end("sign-in page of the service " + u.search);
    r.setHeader("Content-Security-Policy", CSP);
    if (u.pathname === "/api/skills.zip") {
      world.downloaded = now.toISOString();
      r.setHeader("content-type", "application/zip");
      r.setHeader("content-disposition", 'attachment; filename="groundcrew-skills.zip"');
      return r.end("PK");
    }
    if (u.pathname.startsWith("/api/")) {
      if (q.method === "POST") world.calls.push(u.pathname + " " + body);
      else if (q.method === "DELETE") world.calls.push("DELETE " + u.pathname + " " + (q.headers["x-broker-page"] || "no header"));
      else world.gets.push(u.pathname + u.search);
      const a = api(u, body, "http://" + q.headers.host, q.method);
      if (u.pathname === "/api/state") await world.hold; // a slow answer with the state of now
      if (a.wait) await a.wait;
      if (a.film) return sendFilm(q, r, a.film);
      if (!a.body) { r.statusCode = a.status || 204; return r.end(); }
      r.statusCode = a.status || 200;
      r.setHeader("content-type", "application/json");
      return r.end(JSON.stringify(a.body));
    }
    const f = path.join(PAGE, u.pathname === "/" ? "index.html" : u.pathname);
    if (!f.startsWith(PAGE) || !fs.existsSync(f)) { r.statusCode = 404; return r.end(); }
    r.setHeader("content-type", { ".html": "text/html", ".js": "text/javascript", ".css": "text/css", ".woff2": "font/woff2" }[path.extname(f)] || "text/plain");
    if (f.endsWith("index.html")) return r.end(fs.readFileSync(f, "utf8").replace('<div id="root"', '<div id="root" data-open="' + commandsOf(world.onb.prefix).open + '"')); // as in the real broker
    r.end(fs.readFileSync(f));
  });
});

// ---- The checks ----
async function sample() {
  const PORT = srv.address().port;
  const BASE = "http://localhost:" + PORT;
  // Match the Docker browser. Chromium 156 otherwise keeps focus on a button
  // that the form disables and enables again in the same validation step.
  const b = await chromium.launch(local ? {
    executablePath,
    // Use full font hinting so that the same long names fit at phone width.
    env: { ...process.env, FONTCONFIG_FILE: path.join(__dirname, "fonts.conf") },
    args: ["--disable-blink-features=AvoidSynchronousBlurOnDisabledAttributeChange"],
  } : {});
  // A failure shows at once: a run of all checks takes some minutes.
  const fails = { all: [], push(m) { this.all.push(m); console.log("FAIL " + m); } };
  const expect = (c, m) => { if (!c) fails.push(m); };
  const wide = p => p.evaluate(() => document.documentElement.scrollWidth > innerWidth);
  const reload = async p => { await p.evaluate(() => portal.load()); await p.waitForTimeout(150); }; // the reload that the page does each 5 seconds
  // holdRead starts a read of the page that has no answer until the call of its result.
  const holdRead = async p => {
    let release;
    w.hold = new Promise(done => { release = done; });
    const asked = p.waitForRequest(r => r.url().endsWith("/api/state"));
    await p.evaluate(() => { portal.load(); });
    await asked;
    await p.waitForTimeout(100);
    w.hold = null;
    return release;
  };
  // focusSet ends after the page gave the focus to its new place. An action does that in the
  // second timer after it is done (painted), and a slow computer needs longer than a fixed time.
  const focusSet = p => p.evaluate(() => new Promise(done => { setTimeout(() => setTimeout(done)); }));
  const focusId = p => p.evaluate(() => document.activeElement && document.activeElement.id);
  const posts = () => w.calls.join(" | ");
  // lowContrast gives the texts of the page that are hard to read (ratio below 4.5).
  const lowContrast = p => p.evaluate(() => {
    // The canvas gives the numbers of each form of a color, also of oklab() and color().
    const one = Object.assign(document.createElement("canvas"), { width: 1, height: 1 }).getContext("2d", { willReadFrequently: true }), known = {};
    const rgb = c => known[c] || (known[c] = (() => { one.clearRect(0, 0, 1, 1); one.fillStyle = c; one.fillRect(0, 0, 1, 1); const d = one.getImageData(0, 0, 1, 1).data; return [d[0], d[1], d[2], d[3] / 255]; })());
    const lum = ([r, g, b]) => [r, g, b].map(v => { v /= 255; return v <= 0.03928 ? v / 12.92 : ((v + 0.055) / 1.055) ** 2.4; }).reduce((s, v, i) => s + v * [0.2126, 0.7152, 0.0722][i], 0);
    const out = [];
    for (const e of document.querySelectorAll("#page *, .rail *, .bottom *, dialog[open] *, #signin *, #message, #onboarding .sheet *")) {
      const own = [...e.childNodes].some(n => n.nodeType === 3 && n.textContent.trim());
      if (!own || e.disabled || !e.getClientRects().length) continue;
      let bg = null;
      for (let x = e; x && !bg; x = x.parentElement) { const c = rgb(getComputedStyle(x).backgroundColor); if (c[3] > 0.99) bg = c; }
      const a = lum(rgb(getComputedStyle(e).color)), z = lum(bg || [255, 255, 255]), ratio = (Math.max(a, z) + 0.05) / (Math.min(a, z) + 0.05);
      if (ratio < 4.5) out.push(e.tagName.toLowerCase() + "." + e.className + " “" + e.textContent.trim().slice(0, 30) + "” " + ratio.toFixed(2));
    }
    return [...new Set(out)];
  });
  // still waits for the end of the movements: a picture and the colors are those of the end.
  const still = p => p.evaluate(() => Promise.all(document.getAnimations().filter(a => a.effect.getComputedTiming().endTime !== Infinity).map(a => a.finished.catch(() => {}))));
  // open gives a browser page on one page of the portal.
  const open = async (name, hash, o = {}) => {
    reset(o.variant || "base");
    if (o.prep) o.prep(w);
    const p = await b.newPage({ viewport: { width: o.width || 1280, height: o.height || 900 }, colorScheme: o.scheme || "light", reducedMotion: o.calm ? "reduce" : undefined });
    p.setDefaultTimeout(Number(process.env.WAIT || 8000));
    // The clock of the page stands still. A computer with much work needs more than 1 second
    // for a check, and the checks compare the times on the page.
    await p.clock.setFixedTime(now);
    p.on("pageerror", e => fails.push(name + ": page error: " + e.message));
    p.on("console", m => { if (m.type() === "error" && !/status of 4\d\d|status of 502/.test(m.text()) && !(o.gives500 && /status of 500/.test(m.text())) && !o.faulty) fails.push(name + ": console: " + m.text()); });
    // Chromium stops the request of a film when it has the part that it needs.
    p.on("requestfailed", async r => { if (!o.leaves && !/\/film\?/.test(r.url()) && !(await gave204(r))) fails.push(name + ": request failed: " + r.method() + " " + r.url() + " " + (r.failure() || {}).errorText); });
    await p.goto(BASE + "/" + hash);
    await p.waitForSelector(o.signedOut ? "#signin-form" : o.onboarding ? "#onboarding h1" : "nav[aria-label=Pages]:visible");
    // The page draws its first answers. A sample can hold an answer: the check starts after 1 second then.
    if (!o.signedOut) await p.waitForFunction(() => portal.settled(), null, { timeout: 1000 }).catch(() => {});
    await p.evaluate(() => new Promise(done => requestAnimationFrame(() => requestAnimationFrame(done)))).catch(() => {});
    return p;
  };
  // check runs one check. A check that stops with an error is a failure, and the next check runs.
  // With ONLY (a regular expression), only the checks with such a name run.
  const only = new RegExp(process.env.ONLY || "");
  let count = 0;
  const check = async (name, hash, o, f) => {
    if (!only.test(name) || count++ % PARTS !== PART) return;
    let p;
    try {
      p = await open(name, hash, o);
      await f(p, name);
      if (!o.leaves) {
        expect(!(await wide(p)), name + ": the page is wider than the screen");
        await still(p);
        const low = await lowContrast(p);
        expect(!low.length, name + ": text with low contrast: " + low.join("; "));
      }
    } catch (e) { fails.push(name + ": " + e.message.split("\n")[0]); }
    if (p) await p.close();
  };
  // full makes a picture of the complete page. The window gets the height of the page, so that the
  // navigation is at its place.
  const full = async (p, name) => {
    const size = p.viewportSize(), height = await p.evaluate(() => document.documentElement.scrollHeight);
    if (height > size.height) await p.setViewportSize({ width: size.width, height });
    await still(p);
    await p.screenshot({ path: `${OUT}/${name}.png`, fullPage: true });
    if (height > size.height) await p.setViewportSize(size);
  };
  const sizes = [["computer-light", { width: 1280, scheme: "light" }], ["phone-dark", { width: 390, scheme: "dark" }], ["computer-dark", { width: 1280, scheme: "dark" }], ["phone-light", { width: 390, scheme: "light" }]];
  const sec = (p, text) => p.locator("section", { hasText: text });

  // -- The one-time link --
  for (const [name, code] of [["link-good", "good-code"], ["link-used", "used-code"]]) {
    const good = code === "good-code";
    await check(name, "#link=" + code, { prep: x => { x.signedIn = false; }, signedOut: !good }, async p => {
      await p.waitForSelector(good ? "nav[aria-label=Pages]:visible" : "#signin-error:not(:empty)");
      expect(w.calls.includes('/api/sign-in/link {"code":"' + code + '"}'), name + ": the code was sent: " + posts());
      expect(await p.evaluate(() => location.hash) === "", name + ": the code stays in the address bar");
      if (good) await p.waitForSelector("text=Needs you");
      if (!good) {
        expect(await p.innerText("#signin-error") === "This link was used, or it is too old.", name + ": the error text: " + await p.innerText("#signin-error"));
        await p.waitForSelector("#signin-code");
        expect(await p.innerText("#signin-code") === "K4T 9MX", name + ": a new 6-character code is shown after a used link");
      }
    });
  }
  // A link that goes into a tab with the portal changes only the hash.
  await check("link-open-tab", "", { prep: x => { x.signedIn = false; }, signedOut: true }, async (p, name) => {
    await p.waitForSelector("#signin-code");
    await p.evaluate(() => { location.hash = "#link=good-code"; });
    await p.waitForSelector("nav[aria-label=Pages]:visible");
    expect(await p.evaluate(() => location.hash) === "", name + ": the code stays in the address bar");
    // The same in a tab that shows another page: the page Now comes with its data, and the text of an input goes.
    await p.goto(BASE + "/#services");
    await p.fill("#conn-q", "sample-text");
    await p.evaluate(() => { location.hash = "#link=good-code"; });
    await p.waitForSelector("text=Needs you");
    expect(await p.evaluate(() => location.hash) === "" && await p.locator("#conn-q").count() === 0, name + ": the portal goes to the page Now");
  });

  // A used link in a browser with a good session shows the page and a notice.
  await check("link-used-signed-in", "#link=used-code", {}, async (p, name) => {
    await p.waitForSelector("#message:visible");
    expect(await p.innerText("#message") === "This link was used, or it is too old. You are signed in already.", name + ": the notice: " + await p.innerText("#message"));
    expect(await p.locator("#signin").isHidden() && await p.evaluate(() => location.hash) === "", name + ": the page, not the sign-in form");
  });

  // -- Setup --
  // cutBoxes gives the elements that are cut or that scroll sideways. The output lines, the command boxes, the parts of Settings,
  // the picture of the apron and the bars can.
  const cutBoxes = p => p.evaluate(async () => {
    await Promise.all([...document.querySelectorAll("dialog.drawer[open]")].flatMap(d => d.getAnimations().map(a => a.finished.catch(() => {}))));
    return [...document.querySelectorAll("#page *")].filter(e => !e.closest("dialog:not([open]), .runlog, .cmd, .heard, .log, .settings > nav, .apron, .track") && !["OPTION", "TEXTAREA"].includes(e.tagName) && getComputedStyle(e).display !== "inline" && (e.scrollWidth > e.clientWidth + 1 || e.getBoundingClientRect().right > innerWidth)).map(e => e.tagName + "." + e.className);
  });
  const row = (p, name) => p.locator(".step", { has: p.locator(".name", { hasText: new RegExp("^" + name + "$") }) });
  // The place Settings has the number of the setup steps that wait for the person.
  const setupTab = p => p.locator('nav[aria-label=Pages] a[href="#settings"]:visible');
  const flat = async l => (await l.innerText()).replace(/\s+/g, " ").trim();
  const setupSizes = [["1280-light", { width: 1280, scheme: "light" }], ["1280-dark", { width: 1280, scheme: "dark" }], ["400-light", { width: 400, scheme: "light" }], ["400-dark", { width: 400, scheme: "dark" }]];
  const setupText = {
    connect: ["Your step", "Connect Claude or Codex.", "2 of 5 steps are done", "Version 85e5dc0. Docker 29. This engine was tested.", "One program is sufficient."],
    github: ["Connect GitHub, or skip this step.", "3 of 5 steps are done", "Claude Code: OK", "You select the repositories on GitHub.", "Skip"],
    "first-run-done": ["Core is complete", "Claude Code, 38 s, exit code 0", "I wrote hello.txt with one line.", "hello.txt is in the work folder (61 bytes)", "Run it again"],
    old: ["Run one command on the Docker host.", "4 of 5 steps are done", "Old", "The images are from the commit 85e5dc0.", "sh scripts/onboard.sh install", "Copy"],
  };
  const setupCount = { connect: "Settings 3", github: "Settings 2", "first-run-done": "Settings", old: "Settings" };
  for (const s of Object.keys(setupText)) for (const [size, o] of setupSizes) await check("setup-" + s + "-" + size, "#settings/setup", { ...o, prep: onb(s) }, async (p, name) => {
    if (s === "first-run-done") await p.click("#onb-steps");
    const t = await p.locator("#page").innerText();
    for (const want of setupText[s]) expect(t.includes(want), name + ": no text '" + want + "' in: " + t);
    expect(await flat(setupTab(p)) === setupCount[s] && await setupTab(p).getAttribute("aria-current") === "page", name + ": the place Settings: " + await flat(setupTab(p)));
    expect(!(await cutBoxes(p)).length, name + ": cut or wider than its box: " + (await cutBoxes(p)).join(", "));
    await full(p, name);
  });
  // The place of the navigation, and the part of Settings, that the page shows.
  const currentPlace = async p => (await flat(p.locator("nav[aria-label=Pages] a[aria-current=page]:visible"))).replace(/ \d+$/, "");
  const currentPart = p => flat(p.locator(".settings > nav a[aria-current=page]"));
  await check("setup-default-open", "", { prep: onb("connect") }, async (p, name) => {
    expect(await currentPart(p) === "Setup", name + ": Setup is the default page while a step is open: " + await currentPart(p));
    // The page does not change under the person when the last step ends.
    onb("first-run-done")(w);
    await reload(p);
    expect((await p.locator(".nowbar").innerText()).includes("Two questions about the optional parts.") && await p.locator("#onb-run").count() === 1, name + ": the page stays Setup, with its rows, when the last step ends");
    await p.goto(BASE + "/#nothing");
    expect(await currentPlace(p) === "Now", name + ": the default page after the last step: " + await currentPlace(p));
  });
  await check("setup-connect", "#settings/setup", { prep: onb("connect") }, async (p, name) => {
    const r = row(p, "Connect a program");
    expect((await r.innerText()).includes("Claude Code") && (await r.innerText()).includes("Codex") && !(await r.innerText()).includes("Limits:"), name + ": the two programs: " + await r.innerText());
    for (const x of ["GitHub", "First run"]) expect((await row(p, x).innerText()).includes("Waits") && await row(p, x).locator("input, button").count() === 0, name + ": " + x + " waits");
    await r.locator("#login-codex").focus();
    await p.keyboard.press("Enter");
    await p.waitForTimeout(300);
    expect(w.calls.includes("/api/logins/codex/connect {}"), name + ": Connect with the keyboard: " + posts());
    // The top line stays the same element, so a screen reader says its change.
    await p.evaluate(() => { document.querySelector(".nowbar").mark = 1; });
    w.onb.programs = ["claude", "codex"];
    await reload(p);
    expect(await p.evaluate(() => { const e = document.querySelector(".nowbar"); return e.mark === 1 && e.getAttribute("role") === "status" && e.textContent.includes("Connect GitHub"); }), name + ": the top line is a status region that stays");
    expect((await r.innerText()).includes("Claude Code: OK, Codex: OK"), name + ": both programs are OK: " + await r.innerText());
  });
  for (const v of ["device", "paste"]) await check("setup-connect-" + v, "#settings/setup", { width: 400, variant: v, prep: onb("connect") }, async (p, name) => {
    const t = await row(p, "Connect a program").innerText();
    expect(t.includes(v === "device" ? "type this code: ABCD-12345" : "Copy the code that the page shows.") && t.includes("Signing in"), name + ": the sign-in is in the row: " + t);
    if (v === "paste") {
      await p.fill("#code-claude", "sample-code");
      await reload(p);
      expect(await p.inputValue("#code-claude") === "sample-code", name + ": the code stays through a reload");
    }
    await full(p, name);
  });
  await check("setup-github-connect", "#settings/setup", { prep: onb("github") }, async (p, name) => {
    await p.click("#onb-github");
    await p.waitForSelector("dialog.drawer[open]");
    expect(await p.evaluate(() => location.hash) === "#access/connect", name + ": the form that connects an account opens");
  });
  await check("setup-github-skip", "#settings/setup", { prep: onb("github") }, async (p, name) => {
    await p.click("#onb-skip");
    await p.waitForSelector("#onb-run");
    expect(w.calls.join() === '/api/onboarding/github {"skip":true}', name + ": Skip was sent: " + posts());
    const r = row(p, "GitHub");
    expect((await r.innerText()).includes("Skipped") && await flat(setupTab(p)) === "Settings 1", name + ": the step is skipped");
    expect((await p.locator("#page").innerText()).includes("3 of 5 steps are done, 1 skipped") && await focusId(p) === "onb-run", name + ": the number of the steps, and the focus: " + await focusId(p));
    expect(await r.locator("a").getAttribute("href") === "#access/connect", name + ": the way back");
    await full(p, name);
  });
  await check("setup-github-failed", "#settings/setup", { width: 400, prep: x => { onb("github")(x); x.onb.github = "failed"; } }, async (p, name) => {
    const t = await row(p, "GitHub").innerText();
    expect(t.includes("Failed") && t.includes("GitHub refused the token (HTTP 401).") && t.includes("Open the account") && await p.locator("#onb-skip").count() === 1, name + ": the cause, the account and Skip: " + t);
    expect((await p.locator(".nowbar").innerText()).includes("Look at the step GitHub."), name + ": the top line");
    await full(p, name);
  });
  // What GitHub told about the token: its repositories and its end date.
  const told = more => Object.assign({ login: "ada", ends: new Date(+now + 78 * 864e5).toISOString(), ends_soon: false, repos_known: true, repos: ["ada/shop-app", "ada/shop-api"], repo_count: 2, more_repos: false }, more);
  await check("setup-github-done-repos", "#settings/setup", { prep: onb("first-run-done", { source: "page", token: told() }) }, async (p, name) => {
    await p.click("#onb-steps");
    const t = (await p.locator("#step-github").innerText()).replace(/\s+/g, " ");
    expect(t.includes("GitHub accepts the token.") && t.includes("Groundcrew can use 2 repositories: ada/shop-app, ada/shop-api.") && t.includes("The token ends on"), name + ": the row names the repositories and the end date: " + t);
    await p.locator("#step-github").screenshot({ path: `${OUT}/${name}.png` });
  });
  await check("setup-github-done-ends-soon", "#settings/setup", { width: 390, prep: onb("first-run-done", { source: "page", detail: "The GitHub token ends on 21 December 2026. After that, the agents cannot push.", token: told({ ends: new Date(+now + 12 * 864e5).toISOString(), ends_soon: true }) }) }, async (p, name) => {
    await p.click("#onb-steps");
    const t = (await p.locator("#step-github").innerText()).replace(/\s+/g, " ");
    expect(t.includes("The GitHub token ends on 21 December 2026.") && !t.includes("The token ends on"), name + ": one sentence about the end, from the broker: " + t);
  });
  // A read that stops with an error does not stay as the next read.
  await check("read-after-a-fault", "#settings/setup", {}, async (p, name) => {
    w.stateDown = true;
    await p.evaluate(() => Promise.all([portal.load(), portal.load()]));
    expect((await p.locator(".railfoot").innerText()).includes("The broker does not answer") && (await p.locator("#lost").innerText()).includes("The page tries again.") && (await p.locator("#page").innerText()).includes("Core is complete"), name + ": the page tells the fault and keeps its data: " + await p.locator(".railfoot").innerText());
    w.stateDown = false;
    await p.evaluate(() => Promise.all([portal.load(), portal.load()]));
    expect((await p.locator(".railfoot").innerText()).includes("The broker works") && await p.locator("#lost").count() === 0, name + ": the next read is good: " + await p.locator(".railfoot").innerText());
  });
  await check("setup-github-check", "#settings/setup", { width: 400, prep: x => { onb("github")(x); x.onb.github = "running"; } }, async (p, name) => {
    const r = row(p, "GitHub"), t = await r.innerText();
    expect(t.includes("Runs") && t.includes("Groundcrew checks the token with GitHub.") && await r.locator("input, button, a").count() === 0, name + ": the row: " + t);
    expect((await p.locator(".nowbar").innerText()).replace(/\s+/g, " ") === "Runs Groundcrew checks GitHub.", name + ": the top line: " + await p.locator(".nowbar").innerText());
    await full(p, name);
    w.onb.github = "done";
    await p.waitForSelector("#onb-run", { timeout: 3500 }); // the page reads again after 2 s
  });
  // An action during an active read: the button waits for a read that starts after the action.
  await check("setup-github-active-read", "#settings/setup", { prep: onb("github") }, async (p, name) => {
    const release = await holdRead(p);
    await p.click("#onb-skip");
    await p.waitForTimeout(500);
    expect(posts().includes('{"skip":true}') && await p.locator("#onb-skip:enabled").count() === 0, name + ": the old step has an active button");
    release();
    await p.waitForSelector("#onb-run");
    await p.waitForTimeout(100);
    expect(await focusId(p) === "onb-run", name + ": the focus: " + await focusId(p));
  });
  await check("setup-skipped-complete", "#settings/setup", { width: 400, prep: onb("first-run-done", { github: "skipped" }) }, async (p, name) => {
    const t = await p.locator("#page").innerText();
    expect(t.includes("4 of 5 steps are done, 1 skipped") && t.includes("Core is complete"), name + ": the number of the steps: " + t);
    await full(p, name);
  });
  await check("setup-no-engine", "#settings/setup", { prep: onb("connect", { engine: null }) }, async (p, name) => {
    const t = await p.locator("#page").innerText();
    expect((await row(p, "Installed").locator(".sub").innerText()) === "Version 85e5dc0." && !/undefined|null/.test(t), name + ": the version with no engine: " + t);
    await full(p, name);
  });
  for (const [state, tagText, detail] of [["failed", "Failed", "The build of the images failed."], ["todo", "Waits", "The script gave no check of this step."]]) {
    await check("setup-installed-" + state, "#settings/setup", { width: 400, prep: onb("connect", { images: state }) }, async (p, name) => {
      const r = row(p, "Installed"), t = await r.innerText();
      expect(await r.locator(".tag").innerText() === tagText && t.includes(detail) && t.includes("sh scripts/onboard.sh install") && await r.locator("#onb-copy").count() === 1, name + ": the row: " + t);
      await full(p, name);
    });
  }
  await check("setup-installed-release", "#settings/setup", { width: 400, prep: onb("connect", { images: "failed", prefix: "groundcrew" }) }, async (p, name) => {
    const t = await row(p, "Installed").innerText();
    expect(t.includes("groundcrew install") && !t.includes("onboard.sh"), name + ": a release shows its command: " + t);
    await full(p, name);
  });
  await check("setup-download", "#settings/setup", { width: 400, prep: onb("connect", { download: { percent: 62, state: "running" }, prefix: "groundcrew" }) }, async (p, name) => {
    const t = await row(p, "Installed").innerText(), s = await row(p, "Sandbox check").innerText();
    expect(t.includes("Version 85e5dc0.") && !t.includes("groundcrew install"), name + ": there is no command while it downloads: " + t);
    expect(s.includes("The sandbox downloads: 62%.") && await row(p, "Sandbox check").locator(".tag").innerText() === "Runs", name + ": the download is in the row of the sandbox: " + s);
    expect((await p.locator(".nowbar").innerText()).replace(/\s+/g, " ").includes("The sandbox downloads: 62%. There is no step for you."), name + ": the top line: " + await p.locator(".nowbar").innerText());
    await full(p, name);
  });
  await check("setup-download-stopped", "#settings/setup", { width: 400, prep: onb("connect", { download: { percent: 40, state: "stopped" }, prefix: "groundcrew" }) }, async (p, name) => {
    const t = await row(p, "Installed").innerText();
    expect(t.includes("The download of the sandbox stopped at 40%.") && t.includes("groundcrew install"), name + ": the command that continues: " + t);
    await full(p, name);
  });
  await check("setup-sandbox-check-off", "#settings/setup", { prep: onb("connect", { check: "todo" }) }, async (p, name) => {
    const r = row(p, "Sandbox check"), t = await r.innerText();
    expect(await r.locator(".tag").innerText() === "Waits" && t.includes("The daily check is off.") && await r.locator(".turn").count() === 0, name + ": the row: " + t);
    expect((await p.locator(".nowbar").innerText()).replace(/\s+/g, " ") === "Waits The sandbox check is off. Look at the step Sandbox check.", name + ": the top line: " + await p.locator(".nowbar").innerText());
    await full(p, name);
  });
  await check("setup-first-run", "#settings/setup", { prep: x => { onb("github")(x); x.onb.github = "done"; x.onb.programs = ["claude", "codex"]; } }, async (p, name) => {
    const r = row(p, "First run");
    expect((await r.innerText()).includes(PROMPT), name + ": the prompt");
    await full(p, "setup-first-run-open-1280-light");
    await p.selectOption("#onb-program", "codex");
    await p.click("#onb-run");
    await p.waitForSelector(".step .turn");
    expect(w.calls.includes('/api/onboarding/first-run {"program":"codex"}'), name + ": Run was sent: " + posts());
    await p.waitForTimeout(100);
    expect(await focusId(p) === "step-first_run", name + ": the focus goes to the row that runs: " + await focusId(p));
    const bar = await p.locator(".nowbar").innerText();
    expect(await p.locator(".step.now").count() === 0 && bar.includes("Runs") && !bar.includes("Your step") && await r.locator("button").count() === 0, name + ": no step while it runs: " + bar);
    // The page reads again after 2 s, not after 5 s, and follows the last output line.
    w.onb.first.output = Array.from({ length: 60 }, (x, i) => "line " + i + (i === 59 ? " " + "long ".repeat(60) : ""));
    await p.waitForFunction(() => (document.querySelector(".runlog") || { textContent: "" }).textContent.includes("line 59"), null, { timeout: 3500 });
    const at = () => p.evaluate(() => { const e = document.querySelector(".runlog"); return [e.scrollTop, e.scrollTop + e.clientHeight >= e.scrollHeight - 2]; });
    expect((await at())[1], name + ": the output is at its last line");
    await full(p, "setup-first-run-runs-1280-light");
    await p.evaluate(() => { document.querySelector(".runlog").scrollTop = 40; });
    await reload(p);
    expect((await at())[0] === 40, name + ": the output keeps the position of the person: " + await at());
    expect(await p.locator(".turn").evaluate(e => getComputedStyle(e).animationName) !== "none", name + ": the ring turns");
    await p.emulateMedia({ reducedMotion: "reduce" });
    expect(await p.locator(".turn").evaluate(e => getComputedStyle(e).animationName) === "none", name + ": the ring does not turn with reduced motion");
    w.onb.first = firstRun({ program: "codex" });
    await p.waitForSelector(".step .made", { timeout: 3500 });
    expect((await r.innerText()).includes("Codex, 38 s, exit code 0"), name + ": the result line");
    expect(await p.inputValue("#onb-program") === "codex", name + ": the program stays selected");
  });
  await check("setup-first-run-failed", "#settings/setup", { width: 400, scheme: "dark", prep: x => { onb("first-run-done")(x); x.onb.first = firstRun({ state: "failed", exit_code: 1, seconds: 192, output: ["The service refused the request."] }); x.onb.busy = true; } }, async (p, name) => {
    const r = row(p, "First run");
    expect((await r.innerText()).includes("Failed") && (await r.innerText()).includes("Claude Code, 3 min 12 s, exit code 1") && await r.locator(".made").count() === 0, name + ": the result: " + await r.innerText());
    await p.click("#onb-run");
    await p.waitForSelector(".step p.error");
    expect((await r.innerText()).includes("Not done: a first run is active") && await focusId(p) === "onb-run", name + ": the error of the broker is in the row, and the button has the focus: " + await focusId(p));
    await full(p, name);
  });
  await check("setup-sandbox-check", "#settings/setup", { prep: x => { onb("connect")(x); x.onb.check = "running"; } }, async (p, name) => {
    expect((await p.locator(".nowbar").innerText()).includes("Groundcrew checks the sandbox. There is no step for you."), name + ": the top line");
    expect((await row(p, "Connect a program").innerText()).includes("Waits"), name + ": the step of the person waits");
    await full(p, name);
    await p.click('nav[aria-label=Pages] a[href="#now"]:visible');
    expect(await p.locator("text=Open Setup").count() === 0, name + ": no note while Groundcrew does the step");
    w.onb.check = "failed";
    await p.click('nav[aria-label=Pages] a[href="#settings"]:visible');
    await reload(p);
    expect((await p.locator(".nowbar").innerText()).includes("The sandbox check failed.") && (await row(p, "Sandbox check").innerText()).includes("Codex: no answer"), name + ": the failure: " + await row(p, "Sandbox check").innerText());
    await full(p, name + "-failed");
  });
  await check("setup-copy", "#settings/setup", { prep: onb("old") }, async (p, name) => {
    await p.evaluate(() => { Object.defineProperty(navigator, "clipboard", { value: { writeText: async t => { window.copied = t; } }, configurable: true }); });
    await p.click("#onb-copy");
    await p.waitForSelector("#message:visible");
    expect(await p.evaluate(() => window.copied) === "sh scripts/onboard.sh install", name + ": the command is copied");
    await p.evaluate(() => { Object.defineProperty(navigator, "clipboard", { value: { writeText: async () => { throw new Error("refused"); } }, configurable: true }); });
    await p.click("#onb-copy");
    await p.waitForSelector(".step .error");
    expect((await row(p, "Installed").innerText()).includes("Copy the command by hand."), name + ": the text after a refusal");
  });
  // One line of the box "Needs you" on the page Now.
  const need = (p, id) => p.locator('[data-need="' + id + '"]');
  for (const [size, o] of setupSizes.slice(1, 3)) await check("setup-note-" + size, "#now", { ...o, prep: onb("github") }, async (p, name) => {
    expect(await flat(need(p, "setup")) === "Setup: 2 steps wait for you Open Setup" && (await p.locator("h1").innerText()).endsWith("1 thing needs you."), name + ": the note: " + await flat(need(p, "setup")));
    await full(p, name);
    await p.click("text=Open Setup");
    await p.waitForSelector("#onb-github");
  });
  await check("setup-no-answer", "#settings/setup", { prep: x => { x.onbDown = true; } }, async (p, name) => {
    expect((await p.locator("#page").innerText()).includes("The broker cannot read the steps: the state is not readable"), name + ": the error");
    w.onbDown = false;
    await reload(p);
    expect((await p.locator("#page").innerText()).includes("Core is complete"), name + ": the page comes back");
  });

  // -- The optional parts (Figures 4 and 10) --
  const card = (p, part) => p.locator("#step-" + part);
  const partSizes = [["1200-light", { width: 1200, scheme: "light" }], ["1200-dark", { width: 1200, scheme: "dark" }], ["400-light", { width: 400, scheme: "light" }], ["400-dark", { width: 400, scheme: "dark" }]];
  const partSent = (part, choice) => '/api/onboarding/parts {"part":"' + part + '","choice":"' + choice + '"}';
  const waiting = { multica: [{ id: "multica_tokens", state: "todo" }, { id: "multica_runtime", who: "groundcrew", state: "failed" }] };
  const withParts = more => onb("first-run-done", more);
  for (const [size, o] of partSizes) await check("setup-parts-ask-" + size, "#settings/setup", { ...o, prep: withParts() }, async (p, name) => {
    expect(await flat(p.locator(".nowbar")) === "Your step Two questions about the optional parts. You can use Groundcrew now. These parts can wait.", name + ": the top line: " + await flat(p.locator(".nowbar")));
    expect((await flat(p.locator("#step-core"))).startsWith("✓ Core is complete First run: Claude Code wrote the file in a sandbox in 38 s.") && await p.locator("#step-core .tag").innerText() === "Done" && await p.locator(".step").count() === 1, name + ": the core part is one row: " + await flat(p.locator("#step-core")));
    expect(await flat(card(p, "multica")) === "Multica Connect Multica so its tasks run in Groundcrew sandboxes. Connect Multica Not now", name + ": the card of Multica: " + await flat(card(p, "multica")));
    expect(await flat(card(p, "macos")) === "A Mac for iOS tests An agent sends a test plan and gets a report with films. You need an Apple silicon Mac with Tart and 150 GB of free disk space. The first build takes an hour or more. Add a Mac Not now", name + ": the card of the Mac: " + await flat(card(p, "macos")));
    expect(await flat(setupTab(p)) === "Settings", name + ": a question does not count on the tab: " + await flat(setupTab(p)));
    expect(!(await cutBoxes(p)).length, name + ": cut or wider than its box: " + (await cutBoxes(p)).join(", "));
    await full(p, name);
  });
  for (const [size, o] of partSizes) await check("setup-parts-skipped-" + size, "#settings/setup", { ...o, prep: withParts({ parts: { multica: "no", macos: "no" } }) }, async (p, name) => {
    expect(await flat(p.locator(".nowbar")) === "Done Setup is complete. After an update, this page shows what is old. How to give a task", name + ": the top line: " + await flat(p.locator(".nowbar")));
    for (const [part, title] of [["multica", "Multica"], ["macos", "A Mac for iOS tests"]]) expect(await flat(card(p, part)) === title + " Skipped. You said not now. Start this part", name + ": the row: " + await flat(card(p, part)));
    expect(await flat(setupTab(p)) === "Settings", name + ": the tab");
    expect(!(await cutBoxes(p)).length, name + ": cut or wider than its box: " + (await cutBoxes(p)).join(", "));
    await full(p, name);
  });
  // The full way with the keyboard. The focus goes to the part, not to the page.
  await check("setup-parts-keyboard", "#settings/setup", { width: 1200, prep: withParts() }, async (p, name) => {
    await p.locator("#onb-no-multica").focus();
    await reload(p);
    expect(await focusId(p) === "onb-no-multica", name + ": the button keeps the focus through a reload: " + await focusId(p));
    await p.keyboard.press("Enter");
    await p.waitForSelector("#onb-yes-multica:text('Start this part')");
    await p.waitForTimeout(100);
    expect(w.calls.join() === partSent("multica", "no") && await focusId(p) === "step-multica", name + ": Not now: " + posts() + " " + await focusId(p));
    expect(await flat(p.locator(".nowbar")) === "Your step One question about the optional parts. You can use Groundcrew now. This part can wait.", name + ": one question: " + await flat(p.locator(".nowbar")));
    await full(p, name + "-one-question");
    await p.keyboard.press("Tab");
    expect(await focusId(p) === "onb-yes-multica", name + ": the next Tab goes to Start this part: " + await focusId(p));
    await p.keyboard.press("Enter");
    await p.waitForSelector("#onb-no-multica");
    await p.waitForTimeout(100);
    expect(w.calls[1] === partSent("multica", "yes") && await focusId(p) === "step-multica", name + ": Start this part: " + posts() + " " + await focusId(p));
    expect((await flat(card(p, "multica"))).endsWith("Open Task platforms to connect Multica. Not now"), name + ": a part that the person started: " + await flat(card(p, "multica")));
    await p.click("#onb-no-macos");
    await p.waitForSelector("#onb-yes-macos");
    await p.click("#onb-yes-macos");
    await p.waitForSelector("#onb-no-macos");
    expect((await flat(card(p, "macos"))).endsWith("Add a Mac: see docs/macos.md. Not now"), name + ": Start this part of the Mac: " + await flat(card(p, "macos")));
    await full(p, name + "-started");
  });
  await check("setup-parts-connect", "#settings/setup", { width: 400, prep: withParts() }, async (p, name) => {
    await p.click("#onb-yes-multica");
    await p.waitForSelector("#onb-yes-multica", { state: "detached" });
    expect(w.calls.join() === partSent("multica", "yes"), name + ": Connect Multica: " + posts());
  });
  for (const [size, o] of [["1200-light", partSizes[0][1]], ["400-dark", partSizes[3][1]]]) await check("setup-parts-error-" + size, "#settings/setup", { ...o, prep: withParts({ partFault: "This part is complete.", parts: { macos: "no" } }) }, async (p, name) => {
    for (const [part, id] of [["multica", "onb-no-multica"], ["macos", "onb-yes-macos"]]) {
      await p.click("#" + id);
      await card(p, part).locator(".error").waitFor();
      await p.waitForTimeout(100);
      await reload(p);
      expect((await flat(card(p, part))).includes("Not done: This part is complete.") && await focusId(p) === id, name + ": the error is in the part, and the button has the focus: " + await flat(card(p, part)) + " " + await focusId(p));
    }
    await full(p, name);
  });
  await check("setup-parts-files", "#settings/setup", { width: 400, prep: withParts({ files: ["multica", "macos"] }) }, async (p, name) => {
    for (const [part, title] of [["multica", "Multica"], ["macos", "A Mac for iOS tests"]]) expect(await flat(card(p, part)) === "✓ " + title + " The files of this installation set up this part. Done" && await card(p, part).locator("button").count() === 0, name + ": the row: " + await flat(card(p, part)));
    expect(await flat(p.locator(".nowbar")) === "Done Setup is complete. After an update, this page shows what is old. How to give a task", name + ": the top line");
    await full(p, name);
  });
  // The steps of the core part stay in reach.
  await check("setup-parts-core-steps", "#settings/setup", { width: 1200, prep: withParts({ github: "skipped" }) }, async (p, name) => {
    expect((await flat(p.locator("#step-core"))).includes("4 of 5 steps are done, 1 skipped"), name + ": the skipped step: " + await flat(p.locator("#step-core")));
    const b = p.locator("#onb-steps");
    expect(await b.innerText() === "Show the steps" && await b.getAttribute("aria-expanded") === "false", name + ": the button");
    await b.focus();
    await p.keyboard.press("Enter");
    await reload(p);
    expect(await b.innerText() === "Hide the steps" && await b.getAttribute("aria-expanded") === "true" && await focusId(p) === "onb-steps" && await p.locator(".step").count() === 6 && await p.locator("#onb-run").count() === 1, name + ": the steps stay open through a reload: " + await p.locator(".step").count());
    await full(p, name);
    await b.click();
    expect(await p.locator(".step").count() === 1, name + ": the steps close");
  });
  // The steps do not close under the person who sees the first run end.
  await check("setup-parts-first-run-ends", "#settings/setup", { width: 1200, prep: onb("github", { github: "done" }) }, async (p, name) => {
    expect(await p.locator("#step-multica, #step-macos, #step-core").count() === 0, name + ": no question before the core part is complete");
    await p.click("#onb-run");
    await p.waitForSelector(".step .turn");
    w.onb.first = firstRun();
    await p.waitForSelector("#step-core", { timeout: 3500 });
    expect((await p.locator("#page").innerText()).includes("hello.txt is in the work folder (61 bytes)") && await p.locator("#step-multica").count() === 1, name + ": the result and the questions");
    await full(p, name);
    await p.click('nav[aria-label=Pages] a[href="#now"]:visible');
    await p.waitForSelector("text=Needs you");
    await p.click('nav[aria-label=Pages] a[href="#settings"]:visible');
    await p.waitForSelector("#step-core");
    expect(await p.locator(".step").count() === 1, name + ": one row at the next visit");
  });
  // The notice and the tab count only the steps of the person in a started part.
  await check("setup-parts-notice-ask", "#now", { prep: withParts() }, async (p, name) => {
    expect(await need(p, "setup").count() === 0 && await flat(p.locator(".needs")) === "Needs you Nothing needs you now.", name + ": no notice for a question");
  });
  await check("setup-parts-notice", "#now", { prep: withParts({ parts: { multica: "yes" }, more: waiting }) }, async (p, name) => {
    expect((await flat(need(p, "setup"))).startsWith("Setup: 1 step waits for you") && await flat(setupTab(p)) === "Settings 1", name + ": the notice and the tab: " + await flat(setupTab(p)));
    await full(p, name);
    await p.click("text=Open Setup");
    await p.waitForSelector("#step-multica");
    expect((await flat(p.locator(".nowbar")))=== "Your step Multica: Address and tokens", name + ": a step of a started part comes before a question: " + await flat(p.locator(".nowbar")));
  });
  await check("setup-parts-notice-order", "#now", { prep: withParts({ parts: { macos: "yes" }, more: { macos: [{ id: "mac_added", state: "todo" }] } }) }, async (p, name) => {
    expect((await flat(need(p, "setup"))).startsWith("Setup: 1 step waits for you"), name + ": a question before the step does not hide it");
  });
  await check("setup-parts-default-page", "", { prep: withParts({ parts: { multica: "yes" }, more: waiting }) }, async (p, name) => {
    expect(await currentPlace(p) === "Now", name + ": Now is the default page while an optional part is open");
  });
  // A step of Groundcrew in one part does not hide a step of the person in the next part.
  for (const state of ["failed", "running", "todo"]) await check("setup-parts-notice-two-" + state, "#now", { prep: withParts({ parts: { multica: "yes", macos: "yes" }, more: { multica: [{ id: "multica_runtime", who: "groundcrew", state }], macos: [{ id: "mac_added", state: "todo" }] } }) }, async (p, name) => {
    expect(await flat(setupTab(p)) === "Settings 1" && (await flat(need(p, "setup"))).startsWith("Setup: 1 step waits for you"), name + ": the notice: " + await p.locator("#page").innerText());
  });
  await check("setup-parts-notice-running", "#now", { prep: withParts({ parts: { macos: "yes" }, more: { macos: [{ id: "mac_added", state: "running" }] } }) }, async (p, name) => {
    expect(await need(p, "setup").count() === 0, name + ": no notice while the step of the person runs");
  });
  // A good choice removes the old errors of the part.
  await check("setup-parts-error-goes", "#settings/setup", { prep: withParts({ partFault: "This part is complete." }) }, async (p, name) => {
    await p.click("#onb-no-multica");
    await card(p, "multica").locator(".error").waitFor();
    w.onb.partFault = "";
    await p.click("#onb-yes-multica");
    await p.waitForSelector("#onb-yes-multica", { state: "detached" });
    await p.waitForTimeout(100);
    expect(await p.locator("#page .error").count() === 0, name + ": an old error stays: " + await flat(card(p, "multica")));
  });
  const macSteps = state => ({ macos: [{ id: "mac_added", state }] });
  await check("setup-parts-started", "#settings/setup", { width: 400, prep: withParts({ parts: { multica: "no", macos: "yes" }, more: macSteps("todo") }) }, async (p, name) => {
    expect((await flat(card(p, "macos"))).endsWith("Not now") && !(await flat(card(p, "macos"))).includes("Done"), name + ": a part that is not complete has Not now: " + await flat(card(p, "macos")));
    await p.fill("#mac-name", "sample");
    await reload(p);
    expect(await p.inputValue("#mac-name") === "sample" && await focusId(p) === "mac-name", name + ": the text and the focus stay");
    await full(p, name);
    w.onb.more = macSteps("done");
    await reload(p);
    expect(await flat(card(p, "macos")) === "✓ A Mac for iOS tests Done" && await p.locator("#onb-no-macos").count() === 0, name + ": a complete part has no Not now: " + await flat(card(p, "macos")));
    w.onb.more = macSteps("todo");
    await reload(p);
    await p.click("#onb-no-macos");
    await p.waitForSelector("#onb-yes-macos");
    expect(w.calls.join() === partSent("macos", "no"), name + ": Not now: " + posts());
  });
  // A complete part with no rows on the page does not show its question again.
  await check("setup-parts-complete-no-rows", "#settings/setup", { prep: withParts({ parts: { macos: "yes" }, more: macSteps("done") }) }, async (p, name) => {
    expect(await flat(card(p, "macos")) === "✓ A Mac for iOS tests Done", name + ": the row: " + await flat(card(p, "macos")));
  });
  // After a start of the broker, a check of a core step runs again for a short time.
  for (const [what, during] of [["github", { github: "running" }], ["sandbox", { check: "running" }]]) await check("setup-parts-short-check-" + what, "#settings/setup", { width: 400, prep: withParts() }, async (p, name) => {
    await p.locator("#onb-no-macos").focus();
    const before = await flat(p.locator("#page"));
    Object.assign(w.onb, during);
    await reload(p);
    expect(await flat(p.locator("#page")) === before && await focusId(p) === "onb-no-macos", name + ": the page changes during the check: " + await flat(p.locator("#page")) + " " + await focusId(p));
    Object.assign(w.onb, { github: "done", check: "done" });
    await reload(p);
    expect(await p.locator(".step").count() === 1 && await focusId(p) === "onb-no-macos", name + ": after the check: " + await focusId(p));
    // A result that is not good shows at once. A check that takes too long shows also.
    w.onb.github = "failed";
    await reload(p);
    expect(await p.locator("#onb-skip").count() === 1 && await p.locator("#step-core, #step-macos").count() === 0, name + ": a failed check shows");
  });
  await check("setup-parts-long-check", "#settings/setup", { prep: withParts() }, async (p, name) => {
    w.onb.check = "running";
    await reload(p);
    expect(await p.locator("#step-core").count() === 1, name + ": the first minutes");
    await p.evaluate(() => { const real = Date.now; Date.now = () => real() + 150000; });
    await reload(p);
    expect(await p.locator("#step-core").count() === 0 && (await flat(p.locator(".nowbar"))).startsWith("Runs Groundcrew checks the sandbox."), name + ": a long check shows: " + await flat(p.locator(".nowbar")));
  });
  await check("setup-parts-open-during-check", "#settings/setup", { prep: withParts({ github: "running" }) }, async (p, name) => {
    w.onb.github = "done";
    await p.waitForSelector("#step-core", { timeout: 3500 });
    expect(await p.locator(".step").count() === 1, name + ": the rows of the core part stay closed: " + await p.locator(".step").count());
  });
  // After an update, the core part shows its rows again, and a refused part stays.
  await check("setup-parts-old", "#settings/setup", { width: 400, prep: onb("old", { parts: { macos: "no" }, more: { macos: [{ id: "mac_agent", who: "terminal", state: "todo" }] } }) }, async (p, name) => {
    expect(await p.locator("#step-core, #step-multica").count() === 0 && await p.locator("#onb-yes-macos").count() === 1 && (await p.locator("#page").innerText()).includes("4 of 5 steps are done\n"), name + ": the page: " + await p.locator("#page").innerText());
    await full(p, name);
  });

  // A read that is active when a link is refused does not hide the sign-in form.
  await check("link-refused-active-read", "#tasks", {}, async (p, name) => {
    // A route turns the cache of Chromium off. With the cache, a read of the
    // same address waits for the held read.
    await p.route("**/no-such-path", r => r.continue());
    const release = await holdRead(p);
    w.signedIn = false; // the session ended, but the held answer is from before
    await p.evaluate(() => { location.hash = "#link=used-code"; });
    await p.waitForSelector("#signin-error:not(:empty)");
    release();
    await p.waitForTimeout(400);
    expect(await p.locator("#signin").isVisible() && await p.locator("#page").isHidden() && await p.innerText("#signin-error") !== "", name + ": the form stays");
    await p.evaluate(() => { location.hash = "#link=good-code"; });
    await p.waitForSelector("nav[aria-label=Pages]:visible");
  });

  // -- The sign-in page (no fixed owner key; 6-character code, passkey, emergency terminal) --
  await check("sign-in-release", "", { width: 400, prep: x => { x.signedIn = false; x.onb.prefix = "groundcrew"; }, signedOut: true }, async (p, name) => {
    await p.waitForSelector("#signin-code");
    expect(await p.locator("#key").count() === 0 && !(await p.innerText("#signin")).includes("broker_admin_key"), name + ": no fixed owner key input");
    await p.click("#no-browser-help summary");
    const t = await p.innerText("#signin");
    expect(t.includes("groundcrew open") && !t.includes("onboard.sh"), name + ": the command that makes a link: " + t);
    await full(p, name);
    await p.context().grantPermissions(["clipboard-read", "clipboard-write"]);
    await p.click("#copy-open");
    await p.waitForSelector("#message:visible");
    expect(await p.innerText("#message") === "The command is copied." && await p.evaluate(() => navigator.clipboard.readText()) === "groundcrew open", name + ": Copy gives the complete command");
  });
  for (const [size, o] of sizes.slice(0, 2)) await check("sign-in-" + size, "", { ...o, prep: x => { x.signedIn = false; x.hasPasskey = true; }, signedOut: true }, async (p, name) => {
    await p.goto(`http://127.0.0.1:${PORT}/`);
    await p.waitForSelector("#signin-code");
    expect(await p.locator("#page").isHidden(), name + ": the page is hidden before the sign-in");
    expect(await p.innerText("#signin-code") === "K4T 9MX", name + ": shows 6-character code");
    // On HTTP IP (127.0.0.1), no passkey button is shown (BDD 3: http network).
    expect(await p.locator("#passkey-signin").count() === 0, name + ": no passkey button on HTTP IP");
    await full(p, name);
    // Simulate owner permitting the 6-char code -> new device signs in automatically without refresh.
    w.pairPollState = "signed_in";
    await p.waitForSelector("nav[aria-label=Pages]:visible");
    expect(await p.locator("#signin").isHidden(), name + ": enters portal automatically when permitted");
    // A phone has no rail: its button is in Settings.
    if (o.width === 390) await p.goto(`http://127.0.0.1:${PORT}/#settings/browsers`);
    w.pairPollState = "waiting";
    await p.click("#sign-out:visible, #sign-out-here:visible");
    await p.waitForSelector("#signin-code");
    expect(await p.locator("#page").isHidden(), name + ": Sign out shows the sign-in page again");
  });
  // BDD 3: Passkey button on localhost (eligible origin with passkey registered).
  for (const [size, o] of sizes.slice(0, 2)) await check("sign-in-passkey-" + size, "", { ...o, prep: x => { x.signedIn = false; x.hasPasskey = true; }, signedOut: true }, async (p, name) => {
    await p.addInitScript(() => {
      navigator.credentials.get = async () => ({
        id: "cred1", rawId: new Uint8Array([1, 2, 3]).buffer, type: "public-key",
        getClientExtensionResults: () => ({}),
        response: { clientDataJSON: new Uint8Array([4]).buffer, authenticatorData: new Uint8Array([5]).buffer, signature: new Uint8Array([6]).buffer, userHandle: new Uint8Array([7]).buffer },
      });
    });
    await p.goto(`http://localhost:${PORT}/`);
    await p.waitForSelector("#passkey-signin");
    expect(await p.locator("#signin-code").innerText() === "K4T 9MX", name + ": shows passkey button and code");
    await full(p, name);
    await p.click("#passkey-signin");
    await p.waitForSelector("nav[aria-label=Pages]:visible");
    expect(w.calls.some(c => c.startsWith("/api/sign-in/passkey/finish ")), name + ": passkey login completed");
  });
  // Sign-in error states: expired code, refused code, 20 waiting (429), offline broker.
  await check("sign-in-expired", "", { width: 390, prep: x => { x.signedIn = false; x.pairPollState = "expired"; }, signedOut: true }, async (p, name) => {
    await p.waitForSelector("#new-code");
    expect((await p.innerText("#signin")).includes("The code is too old."), name + ": expired message");
    await full(p, name);
    w.pairPollState = "waiting";
    await p.click("#new-code");
    await p.waitForSelector("#signin-code");
  });
  await check("sign-in-refused", "", { width: 390, prep: x => { x.signedIn = false; x.pairPollState = "refused"; }, signedOut: true }, async (p, name) => {
    await p.waitForSelector("#signin-error");
    expect((await p.innerText("#signin-error")).includes("The other browser refused this sign-in."), name + ": refused message");
    await full(p, name);
  });
  await check("sign-in-full", "", { width: 390, prep: x => { x.signedIn = false; x.pairFull = true; x.hasPasskey = true; }, signedOut: true }, async (p, name) => {
    await p.goto(`http://localhost:${PORT}/`);
    await p.waitForSelector("#signin-error");
    expect((await p.innerText("#signin-error")).includes("Too many devices wait for a sign-in"), name + ": 429 message");
    expect(await p.locator("#passkey-signin").isVisible(), name + ": passkey still available when queue is full");
    await full(p, name);
  });
  await check("sign-in-offline", "", { width: 390, prep: x => { x.signedIn = false; }, signedOut: true, faulty: true, leaves: true }, async (p, name) => {
    await p.route("**/api/sign-in/**", r => r.abort("failed"));
    await p.goto(BASE + "/");
    await p.waitForSelector("text=The broker does not answer.");
    await full(p, name);
  });
  // Passkey offer bar on Now page (on localhost with no passkey registered yet).
  await check("now-passkey-offer", "#now", { width: 1280, prep: x => { x.passkeys = []; } }, async (p, name) => {
    await p.goto(`http://localhost:${PORT}/#now`);
    await p.waitForSelector("#passkey-offer");
    await full(p, name);
    await p.click("#offer-dismiss");
    expect(await p.locator("#passkey-offer").count() === 0, name + ": dismisses passkey offer");
  });

  // -- Navigation --
  const places = [["now", "Now", "Now"], ["tasks", "Tasks", "Tasks"], ["tools", "Tools", "Tools"], ["machines", "Machines", "Machines"], ["access", "Sign-ins and keys", "Keys"], ["settings", "Settings", "Settings"]];
  const title = { now: "1 agent works. Nothing needs you.", tasks: "Tasks", tools: "Tools", machines: "Machines", access: "Sign-ins and keys", settings: "Settings" };
  for (const [size, o] of sizes.slice(0, 2)) await check("navigation-" + size, "", o, async (p, name) => {
    const h1 = () => p.locator("#page h1").allInnerTexts();
    expect(await currentPlace(p) === "Now" && (await h1()).join() === title.now, name + ": no hash gives the page Now when the core part is complete: " + await h1());
    const texts = await p.locator("nav[aria-label=Pages] a:visible").allInnerTexts();
    expect(texts.map(t => t.replace(/\s+\d+$/, "").trim()).join() === places.map(x => x[o.width === 390 ? 2 : 1]).join(), name + ": the places: " + texts);
    for (const [id, long, short] of [...places.slice(1), places[0], places[5], places[4]]) {
      // Machines and Settings have no title before their first answer.
      await p.click(`nav[aria-label=Pages] a[href="#${id}"]:visible`);
      await p.waitForFunction(t => document.querySelector("#page h1")?.textContent === t, title[id]);
      expect(await currentPlace(p) === (o.width === 390 ? short : long) && p.url().endsWith("#" + id), name + ": the place and the address of " + id + ": " + await currentPlace(p) + " " + p.url());
      // Each page has one title, and its focus order starts with the navigation.
      expect((await h1()).length === 1, name + ": one title on " + id);
    }
    await p.goBack();
    await p.waitForFunction(() => location.hash === "#settings");
    expect((await h1()).join() === "Settings", name + ": the Back button of the browser goes to the page before");
    await p.goto(BASE + "/#nothing");
    await p.waitForFunction(t => document.querySelector("#page h1")?.textContent === t, title.now);
    await p.goto(BASE + "/#tools/%E0");
    await p.waitForSelector("#page h1");
    expect(await currentPlace(p) === "Tools", name + ": a hash with a bad escape does not break the page");
  });
  // Agents, artifacts and the command groundcrew gave addresses of the portal before its new design to people.
  await check("navigation-old-addresses", "", {}, async (p, name) => {
    for (const [old, h, sign] of [["#setup", "Settings", "text=Core is complete"], ["#signins", "Sign-ins and keys", "#login-claude"], ["#keys", "Sign-ins and keys", ".codes .account"], ["#connectors", "Tools", "text=Linear"], ["#connectors/linear", "Linear", "text=Who can use it"], ["#macs", "Machines", "text=Add a machine"], ["#runs", "Tasks", "text=Add the export button"], ["#start", title.now, "#task-prompt"]]) {
      await p.goto(BASE + "/" + old);
      await p.waitForSelector(sign);
      expect(await p.locator("#page h1").innerText() === h, name + ": " + old + ": " + await p.locator("#page h1").innerText());
    }
  });

  // -- Sign-ins and usage --
  const logins = p => p.locator(".programs");
  for (const [size, o] of sizes) await check("signins-" + size, "#access", o, async (p, name) => { await full(p, "page-" + name); });
  await check("signins-buttons", "#access", {}, async (p, name) => {
    const s = logins(p), t = await s.innerText();
    expect(t.includes("Antigravity") && !t.includes("Sign in (runbook"), "agy row");
    expect((await flat(p.locator(".railfoot"))).startsWith("The broker works Build abc1234, "), "the state of the broker and its build: " + await flat(p.locator(".railfoot")));
    expect(await s.locator("#login-grok").innerText() === "Connect", "grok Connect");
    expect(await s.locator("#login-claude").innerText() === "Sign in again", "claude Sign in again");
    expect(await s.locator("#login-codex").innerText() === "Sign in again", "codex Sign in again");
    expect(await s.locator("#login-agy").innerText() === "Sign in again", "agy Sign in again");
    expect(!t.includes("At a limit") && await s.locator("button", { hasText: "Run now" }).count() === 0, "no limit without a limit");
    await s.locator("#login-grok").click();
    await p.waitForTimeout(300);
    expect(w.calls.includes("/api/logins/grok/connect {}"), "grok connect called: " + posts());
    expect(p.url() === BASE + "/#access", "the browser stays on the page");
  });
  await check("signins-phone-dark-error", "#access", { width: 390, scheme: "dark", variant: "error" }, async (p, name) => {
    expect((await logins(p).innerText()).includes("Last sign-in: the program ended with exit code 1: access_denied."), "error line");
    await logins(p).screenshot({ path: `${OUT}/${name}.png` });
  });
  await check("signins-open", "#access", { variant: "open" }, async p => {
    expect((await logins(p).innerText()).includes("Signing in"), "signing in tag");
    expect(await logins(p).locator("button", { hasText: "Cancel" }).count() === 1, "cancel button");
  });
  for (const [size, o] of sizes.slice(0, 2)) await check("signins-device-" + size, "#access", { ...o, variant: "device" }, async (p, name) => {
    const s = logins(p), t = await s.innerText();
    expect(t.includes("type this code: ABCD-12345"), name + ": the code");
    expect(await s.locator("a[href='https://auth.openai.com/codex/device'][target=_blank]").count() === 1, name + ": the link");
    expect(await s.locator("button", { hasText: "Cancel" }).count() === 1, name + ": cancel");
    await s.screenshot({ path: `${OUT}/${name}.png` });
  });
  await check("signins-starting", "#access", { variant: "starting" }, async p => {
    expect((await logins(p).innerText()).includes("The sign-in program starts in a sign-in sandbox."), "starting note");
    expect(await p.locator("#code-claude").count() === 0, "no code input before the link");
  });
  await check("signins-agy-paste", "#access", { variant: "agy-paste" }, async (p, name) => {
    const s = logins(p);
    expect(await s.locator("a[href^='https://accounts.google.com/o/oauth2/auth'][target=_blank]").count() === 1, name + ": the link");
    await p.fill("#code-agy", "4/sample-code");
    await s.screenshot({ path: `${OUT}/${name}.png` });
    await s.locator("button", { hasText: "Send code" }).click();
    await p.waitForTimeout(300);
    expect(w.calls.includes('/api/logins/agy/code {"code":"4/sample-code"}'), name + ": the code was sent: " + posts());
  });
  for (const [size, o] of sizes.slice(0, 2)) await check("signins-paste-" + size, "#access", { ...o, variant: "paste" }, async (p, name) => {
    const s = logins(p);
    expect(await s.locator("a[href='https://claude.com/cai/oauth/authorize?code=true&state=sample'][target=_blank]").count() === 1, name + ": the link");
    expect((await s.innerText()).includes("Copy the code that the page shows."), name + ": the steps");
    await p.click("#code-claude");
    await p.keyboard.type("sample-code#sample-stat");
    await reload(p);
    expect(await focusId(p) === "code-claude", name + ": the input keeps the focus after a draw");
    await p.keyboard.type("e");
    expect(await p.inputValue("#code-claude") === "sample-code#sample-state", name + ": the input keeps its text after a draw: " + await p.inputValue("#code-claude"));
    await s.screenshot({ path: `${OUT}/${name}.png` });
    await s.locator("button", { hasText: "Send code" }).click();
    await p.waitForTimeout(300);
    expect(w.calls.includes('/api/logins/claude/code {"code":"sample-code#sample-state"}'), name + ": the code was sent: " + posts());
    expect(await p.inputValue("#code-claude") === "", name + ": the input is empty after the send");
  });
  const usage = (p, prog) => flat(p.locator("#usage-" + prog));
  await check("signins-usage", "#access", {}, async p => {
    expect(await usage(p, "codex") === "5 hours 47% 3 h 28 min 7 days 84% 10 h Plan plus. Read 1 min ago.", "codex usage: " + await usage(p, "codex"));
    expect((await usage(p, "claude")).startsWith("5 hours 24% 2 h 30 min 7 days 43% 5 days"), "claude usage: " + await usage(p, "claude"));
    expect(await usage(p, "grok") === "7 days 5% 36 min Read 1 min ago.", "grok usage: " + await usage(p, "grok"));
    expect(await usage(p, "agy") === "Claude and GPT models 5 hours 0% 7 days 25% Read 1 min ago.", "agy usage: " + await usage(p, "agy"));
    // The bar has the used part, and the mark has the part of the time that is gone.
    const bars = await p.locator("#usage-codex .track").evaluateAll(a => a.map(e => e.getAttribute("aria-label")));
    expect(bars.join("; ") === "5 hours: 47% used, 31% of the time is gone; 7 days: 84% used, 94% of the time is gone", "the bars of codex: " + bars);
  });
  for (const [size, o] of sizes.slice(2)) await check("signins-usage-limit-" + size, "#access", { ...o, variant: "usage-limit" }, async (p, name) => {
    const s = logins(p);
    expect((await usage(p, "codex")).startsWith("5 hours 100% 1 h 12 min 7 days 97% 30 h") && (await s.innerText()).includes("Limit reached"), name + ": the limit: " + await usage(p, "codex"));
    expect((await usage(p, "grok")).startsWith("7 days 0% 7 days"), name + ": grok after the reset: " + await usage(p, "grok"));
    await s.screenshot({ path: `${OUT}/${name}.png` });
  });
  await check("signins-usage-error", "#access", { variant: "usage-error" }, async p => {
    const t = await logins(p).innerText();
    expect(t.includes("Not read 6 min ago. The Claude program did not answer."), "usage error line: " + t);
    expect(t.includes("There is no Antigravity sign-in to ask with."), "agy: no sign-in");
  });
  // The broker of an old version gives null for an empty list. The page stays complete.
  await check("signins-usage-null", "#access", { prep: x => { x.nullUsage = true; } }, async (p, name) => {
    const t = await logins(p).innerText();
    expect(t.includes("Codex") && t.includes("Not read 6 min ago. Codex gave no usage data."), name + ": " + t);
    expect(await p.locator(".problem").count() === 0, name + ": the page has a fault");
  });
  await check("signins-usage-wait", "#access", { variant: "usage-wait" }, async p => expect((await usage(p, "claude")).includes("Reads the usage"), "usage wait line: " + await usage(p, "claude")));
  await check("signins-missing", "#access", { variant: "missing" }, async p => expect(await p.locator("#login-claude").innerText() === "Connect", "claude missing Connect"));
  await check("signins-lan", "#access", { variant: "lan" }, async p => {
    expect(!(await logins(p).innerText()).includes("on the Mac."), "lan: no note, a sign-in needs no return to the Mac");
    for (const prog of ["claude", "codex", "grok"]) expect(await p.locator("#login-" + prog).count() === 1, "lan: " + prog + " has a button");
  });

  // -- At a usage limit (on the pages Now, and Sign-ins and keys) --
  for (const [size, o] of sizes.slice(0, 2)) await check("limit-" + size, "#now", { ...o, variant: "limit" }, async (p, name) => {
    const s = p.locator("#usage-claude");
    expect((await flat(s)).startsWith("Claude At a limit") && (await flat(s)).includes("5 hour limit reached. 2 tasks wait and run again at 10:00. Run now"), name + ": the program: " + await flat(s));
    expect((await flat(p.locator(".apron"))).includes("Helper Chat 12:00 demo At a limit until 10:00"), name + ": the stand of a task that waits: " + await flat(p.locator(".apron")));
    expect((await p.locator("#page h1").innerText()).startsWith("1 agent works."), name + ": a task that waits does not work");
    await full(p, name);
    await p.goto(BASE + "/#access");
    await logins(p).locator("text=2 tasks wait and run again at 10:00.").waitFor();
    await logins(p).locator("button", { hasText: "Run now" }).click();
    await p.waitForFunction(() => !document.body.textContent.includes("run again at"));
    expect(w.calls.includes("/api/limits/claude/release {}"), name + ": Run now was sent: " + posts());
    expect((await p.innerText("#message")).includes("Claude can run again."), name + ": the message after Run now");
  });
  // A task of the page does not wait: the page must not say that a task runs again.
  for (const [size, o] of sizes.slice(0, 2)) await check("limit-no-waits-" + size, "#now", { ...o, variant: "limit-no-waits" }, async (p, name) => {
    const s = p.locator("#usage-claude"), t = await flat(s);
    expect(t.includes("5 hour limit reached. Resets at 10:00.") && t.includes("Permit runs now") && !/run again|runs again/i.test(t), name + ": a task that does not wait: " + t);
    await s.screenshot({ path: `${OUT}/${name}.png` });
    await s.locator("button", { hasText: "Permit runs now" }).click();
    await p.waitForFunction(() => !document.body.textContent.includes("At a limit"));
    expect(w.calls.includes("/api/limits/claude/release {}"), name + ": the release was sent: " + posts());
  });

  // The provider gave no time: the time is only the end of the block.
  await check("limit-guess", "#access", { width: 400, variant: "limit-no-waits-guess" }, async (p, name) => {
    const s = logins(p), t = await flat(s);
    expect(t.includes("Groundcrew permits runs again at 10:00.") && !t.includes("Resets"), name + ": the time is not a reset: " + t);
    await s.screenshot({ path: `${OUT}/${name}.png` });
  });

  // -- Runs: on the pages Tasks, Now and Settings --
  for (const [size, o] of sizes) await check("runs-" + size, "#tasks", o, async (p, name) => { await full(p, "page-" + name); });
  await check("runs-stop", "#tasks", {}, async (p, name) => {
    const s = p.locator("#page"), ask = s.locator(".ask");
    expect(await flat(p.locator(".tasklist .line")) === "Add the export button Builder, DEMO-12, Works", name + ": the line of the task: " + await flat(p.locator(".tasklist")));
    await p.click("text=Add the export button");
    await s.locator("button", { hasText: "Stop run" }).click();
    expect((await ask.innerText()).includes("Stop this run? The agent loses the step in progress, and the caller sees the run as failed. The files stay."), name + ": the question: " + await ask.innerText());
    expect(await focusId(p) === "keep", name + ": the focus is on Keep");
    await reload(p);
    expect(await ask.count() === 1 && await focusId(p) === "keep", name + ": the question and the focus stay after a draw");
    await full(p, name);
    await p.click("#keep");
    expect(await ask.count() === 0 && !w.calls.length, name + ": Keep closes the question and sends nothing");
    await s.locator("button", { hasText: "Stop run" }).click();
    await p.click("#sure");
    await p.waitForFunction(() => !document.body.textContent.includes("Stop run"));
    expect(w.calls.includes("/api/runs/run-1/stop {}"), name + ": the stop was sent: " + posts());
  });
  // The sandboxes with no task in the list, and the clean-up, are in Settings.
  await check("runs-other-sandboxes", "#settings/health", {}, async (p, name) => {
    const s = sec(p, "A task shows its own sandbox on its page"), ask = s.locator(".ask");
    expect((await flat(s)).includes("Chat demo, Helper Paused Last used 5 h ago Old image. The next run replaces it. Delete"), name + ": the sandbox of a chat: " + await flat(s));
    await s.locator("button", { hasText: "Delete" }).click();
    expect((await ask.innerText()).includes("Delete this sandbox?"), name + ": the delete question");
    await p.keyboard.press("Escape");
    expect(await ask.count() === 0, name + ": Escape closes the question");
    await s.locator("button", { hasText: "Clean up now" }).click();
    await p.waitForSelector("button:has-text('Cleans up')");
    expect(w.calls.includes("/api/clean-up {}"), name + ": the clean-up was sent: " + posts());
    expect(await s.locator("button", { hasText: "Cleans up" }).isDisabled(), name + ": the button waits while the clean-up runs");
  });
  await check("runs-fault", "#now", { variant: "fault" }, async (p, name) => {
    const n = need(p, "fault:f1");
    expect(await flat(n) === "DEMO-12: Builder did not start 07:54. The sandbox did not start: image missing. Start the run again. Hide", name + ": the text: " + await flat(n));
    await p.locator(".needs").screenshot({ path: `${OUT}/${name}.png` });
    await n.locator("button", { hasText: "Hide" }).click();
    await n.waitFor({ state: "detached" });
    expect(w.calls.includes("/api/faults/f1/hide {}") && (await flat(p.locator(".needs"))).endsWith("Nothing needs you now."), name + ": Hide was sent, and the line goes: " + await flat(p.locator(".needs")));
  });
  // The last update: complete, went back, and an adapter that waits.
  const updates = {
    done: [{ result: "done", at: ago(0.1), runs: 14, version: "2bd54cc", agent: "waiting", agent_at: ago(0.42) }, "14 runs continued. Version 2bd54cc. Done An adapter has a new version It starts by itself when no task is active. The tasks continue. Waits for 25 min. Waits"],
    returned: [{ result: "returned", at: ago(0.1), runs: 14, missing: 1, version: "2bd54cc", reason: "1 of 14 run(s) did not come back to the new version." }, "1 of 14 run(s) did not come back to the new version. 14 runs continued in the old version. On the Docker host, .groundcrew/update-failed.log has the log of the new version. Went back"],
    quiet: [{ result: "done", at: ago(0.1), runs: 0, version: "2bd54cc", agent: "done", agent_at: ago(0.1) }, "No run was active. Version 2bd54cc. Done An adapter has its new version"],
  };
  for (const [kind, [update, want]] of Object.entries(updates)) for (const [size, o] of [["1200", { width: 1200 }], ["400", { width: 400, scheme: "dark" }]])
    await check("runs-update-" + kind + "-" + size, "#settings/health", { ...o, prep: x => { x.update = update; } }, async (p, name) => {
      const s = p.locator("section", { has: p.locator("h2", { hasText: /^Update$/ }) });
      expect((await flat(s)).includes(want), name + ": the text: " + await flat(s));
      await s.screenshot({ path: `${OUT}/${name}.png` });
      // Only an update that went back needs the person.
      await p.click('nav[aria-label=Pages] a[href="#now"]:visible');
      await p.waitForSelector(".needs");
      expect(await need(p, "update").count() === (kind === "returned" ? 1 : 0), name + ": the box Needs you: " + await flat(p.locator(".needs")));
    });
  await check("runs-empty", "#tasks", { variant: "no-sandboxes" }, async p => expect((await p.innerText("#page")).includes("No task yet. Give the first one"), "runs: the empty text"));

  // -- The page Now --
  await check("now-stands", "#now", { variant: "jobs" }, async (p, name) => {
    const stand = p.locator(".apron .stand");
    expect(await stand.count() === 4 && (await flat(stand.first())).startsWith("Builder DEMO-12 18:00 Add the export button"), name + ": the stands: " + await stand.allInnerTexts());
    expect((await flat(p.locator(".apron"))).includes("mac-1 2 of 2 places in use DEMO-12, 12 min of 30 min DEMO-14, 6 min of 30 min"), name + ": the Mac and its jobs: " + await flat(p.locator(".apron")));
    // A stand with an agent opens its task, a free stand opens the form of a new task.
    await stand.last().click();
    await p.waitForSelector("#task-prompt");
    expect(await focusId(p) === "task-prompt", name + ": the field of the task has the focus: " + await focusId(p));
    await p.keyboard.press("Escape");
    await p.waitForSelector("#task-prompt", { state: "detached" });
    await stand.first().click();
    await p.waitForSelector(".taskhead");
  });
  for (const [size, o] of sizes) await check("now-" + size, "#now", { ...o, variant: "jobs", calm: true, prep: x => { x.manyRuns = 3; x.keysEnding = true; } }, async (p, name) => {
    expect((await flat(p.locator("#page h1"))) === "3 agents work. 1 thing needs you.", name + ": the title: " + await flat(p.locator("#page h1")));
    await full(p, "page-" + name);
  });
  // Many agents at the same time: the stands are smaller, and no text is out of its box.
  for (const n of [5, 7, 14]) for (const [size, o] of sizes) await check("now-many-" + n + "-" + size, "#now", { ...o, variant: "jobs", calm: true, prep: x => {
    x.manyRuns = n;
    x.services = [...x.services, ...Array.from({ length: 9 }, (y, i) => ({ ...x.services[0], service: "sample" + i, name: "Sample service " + i, way: "key" }))];
  } }, async (p, name) => {
    expect(await p.locator(".apron a.stand").count() === n && (await flat(p.locator(".apron a.stand").last())).startsWith("Leo " + (n > 6 && o.width > 600 ? "7:" : "DEMO-20")), name + ": the stands: " + await flat(p.locator(".apron")));
    expect(o.width < 600 || (await flat(p.locator(".vanbay.more"))) === "+6 More", name + ": the services with no van on the picture");
    expect((await flat(p.locator("#page h1"))).startsWith(n + " agents work."), name + ": the title: " + await flat(p.locator("#page h1")));
    // Each text is in its sign, and no text is on a different one.
    const bad = await p.evaluate(() => [...document.querySelectorAll(".apron .board")].flatMap(b => {
      const box = b.getBoundingClientRect(), all = [...b.querySelectorAll(".call, i, time, .title, .live > span:not(.goes)")].map(e => [e.textContent, e.getBoundingClientRect()]).filter(([, r]) => r.width);
      const out = all.filter(([, r]) => r.left < box.left || r.right > box.right + 0.5 || r.bottom > box.bottom + 0.5).map(([t]) => t + " is out of its sign");
      for (const [i, [t, r]] of all.entries()) for (const [u, q] of all.slice(i + 1)) if (r.left < q.right - 1 && q.left < r.right - 1 && r.top < q.bottom - 2 && q.top < r.bottom - 2) out.push(t + " is on " + u);
      return out;
    }));
    expect(!bad.length, name + ": " + bad.join("; "));
    const cut = await cutBoxes(p);
    expect(!cut.length, name + ": cut or wider than its box: " + cut.join(", "));
    await full(p, name);
  });
  await check("now-jobs-no-mac", "#now", { variant: "mac-off", prep: x => { x.queued = [job("job-7", "queued")]; } }, async (p, name) => {
    expect(await flat(need(p, "machine:macos")) === "1 job waits for a Mac mac-1 is not connected. Is the computer on? Open Machines", name + ": a job waits for a Mac that is off: " + await flat(p.locator(".needs")));
  });
  await check("now-key-ends", "#now", { width: 390, prep: x => { x.keysEnding = true; } }, async (p, name) => {
    expect(await flat(need(p, "key:github-token")) === "The GitHub token ends in 12 days After that, your agents cannot push. Open", name + ": the key: " + await flat(p.locator(".needs")));
    await need(p, "key:github-token").locator("a").click();
    await p.waitForFunction(() => location.hash === "#access/github");
  });
  // The person asked for less motion: a run that starts is there at once.
  await check("now-calm", "#now", { calm: true, variant: "no-sandboxes" }, async (p, name) => {
    w.variant = "base";
    await reload(p);
    const plane = p.locator(".apron .movers svg").first();
    expect((await flat(p.locator(".apron [data-stand]").first())).startsWith("Builder") && await plane.isVisible(), name + ": the plane is on its stand");
    expect(await p.evaluate(() => document.getAnimations().filter(a => a.playState === "running" && a.effect.getKeyframes().some(k => k.transform && k.transform !== "none" || k.translate)).length) === 0, name + ": nothing moves");
  });

  // -- A new task: a form over each page --
  const looks = async (p, name) => {
    const cut = await cutBoxes(p);
    expect(!cut.length, name + ": cut or wider than its box: " + cut.join(", "));
    await full(p, name);
  };
  const drawer = p => p.locator("dialog[open]"), form = p => drawer(p).locator("form");
  const way = (p, t) => drawer(p).locator(".way", { hasText: t }), terminal = p => way(p, "From a terminal"), coder = p => way(p, "From your coding agent");
  const openWays = p => drawer(p).locator("summary").click();
  const startText = {
    "start-new": ["The sandbox clones it from GitHub. Changes that you did not push are not there.", "sh scripts/onboard.sh cli", "Run it one time on the Docker host, in the Groundcrew folder. It installs the command groundcrew.",
      'groundcrew run "Fix the failing test and open a pull request"', "Run it in the folder of a GitHub repository. The same command with --task continues a task.", "groundcrew skill install",
      'It installs the skill groundcrew for Claude Code and Codex on this computer. Then say to your agent: "Give this task to Groundcrew."'],
    "start-ready": ["The sandbox clones it from GitHub.", 'groundcrew run "Fix the failing test and open a pull request"', "groundcrew skill install"],
  };
  const startTags = { "start-new": ["Not installed", "Not installed"], "start-ready": ["Installed", "Installed"] };
  for (const s of Object.keys(startText)) for (const [size, o] of setupSizes) await check(s + "-" + size, "#now", { ...o, prep: useSamples[s] }, async (p, name) => {
    await p.click("#new-task:visible, #page .new-task:visible");
    await openWays(p);
    const t = await drawer(p).innerText();
    for (const want of startText[s]) expect(t.includes(want), name + ": no text '" + want + "' in: " + t);
    expect(t.includes("onboard.sh cli") === (s === "start-new"), name + ": the install command shows only when the command is not installed");
    expect(await terminal(p).locator(".tag").innerText() === startTags[s][0] && await coder(p).locator(".tag").innerText() === startTags[s][1], name + ": the tags: " + await drawer(p).locator(".tag").allInnerTexts());
    expect(await terminal(p).locator("button", { hasText: "Copy" }).count() === (s === "start-new" ? 2 : 1) && await coder(p).locator("button", { hasText: "Copy" }).count() === 1, name + ": the Copy buttons");
    const programs = await form(p).locator("fieldset button").allInnerTexts();
    expect(programs.map(x => x.trim()).join() === (s === "start-new" ? "Claude Code" : "Claude Code,Codex"), name + ": the programs: " + programs);
    for (const [id, label] of [["task-prompt", "What must the agent do?"], ["task-repo", "Repository (optional)"], ["task-ref", "Branch, tag or commit (optional)"]]) expect(await p.getByLabel(label).getAttribute("id") === id, name + ": the field " + id);
    expect(!t.includes("Multica") && await p.locator("#task-run").isEnabled(), name + ": no Multica section, and the button is on");
    await still(p); // the form comes from the side
    const cut = await p.evaluate(() => [...document.querySelectorAll("dialog[open] *")].filter(e => !e.closest(".cmd") && getComputedStyle(e).display !== "inline" && (e.scrollWidth > e.clientWidth + 1 || e.getBoundingClientRect().right > innerWidth)).map(e => e.tagName + "." + e.className));
    expect(!cut.length, name + ": cut or wider than its box: " + cut.join(", "));
    await p.screenshot({ path: `${OUT}/${name}.png` });
  });
  await check("start-release", "#now/new", { prep: x => { useSamples["start-new"](x); x.onb.prefix = "groundcrew"; } }, async (p, name) => {
    await openWays(p);
    expect(await terminal(p).locator("button", { hasText: "Copy" }).count() === 1 && !(await drawer(p).innerText()).includes("onboard.sh"), name + ": a release has no command that installs the command: " + await terminal(p).innerText());
  });
  await check("start-container", "#now/new", { prep: x => { useSamples["start-new"](x); x.onb.prefix = "docker exec groundcrew groundcrew"; } }, async (p, name) => {
    await openWays(p);
    const t = await terminal(p).innerText();
    expect(await terminal(p).locator("button", { hasText: "Copy" }).count() === 2 && t.includes("curl -fsSL https://ez2.dev/groundcrew/install.sh | sh"), name + ": the command for the Docker host: " + t);
    expect(t.includes("Run it one time on the Docker host. It installs the command groundcrew."), name + ": the text: " + t);
    await looks(p, name);
  });
  const noToken = "GitHub is not connected: only public repositories, and no push or pull request.";
  for (const [github, shows, more] of [["todo", true], ["skipped", true], ["done", false], ["running", false], ["failed", false], ["skipped", false, { source: "page" }]]) {
    const width = github === "todo" ? { width: 400 } : {};
    await check("start-github-" + github + (more ? "-saved" : ""), "#now/new", { ...width, prep: x => { useSamples["start-ready"](x); Object.assign(x.onb, { github }, more); } }, async (p, name) => {
      expect((await form(p).innerText()).includes(noToken) === shows, name + ": the line about the token: " + await form(p).innerText());
      if (shows) await looks(p, name);
    });
  }
  await check("start-old-skill", "#now/new", { prep: x => { useSamples["start-ready"](x); x.onb.client = { ...newClient, skill: "33b2147" }; } }, async (p, name) => {
    await openWays(p);
    expect(await terminal(p).locator(".tag").innerText() === "Installed" && await coder(p).locator(".tag").innerText() === "Old", name + ": the tags: " + await drawer(p).locator(".tag").allInnerTexts());
  });
  for (const [size, o] of setupSizes.slice(1, 3)) await check("start-no-program-" + size, "#now/new", { ...o, prep: x => { x.onb.programs = []; } }, async (p, name) => {
    expect((await form(p).innerText()).includes("Connect Claude or Codex in Setup first.") && await p.locator("#task-run").isDisabled() && await form(p).locator("fieldset").count() === 0, name + ": the line and the button: " + await form(p).innerText());
    await form(p).locator("a").focus();
    await reload(p);
    expect(await focusId(p) === "start-setup", name + ": the link keeps the focus through a reload: " + await focusId(p));
    await looks(p, name);
    await p.keyboard.press("Enter");
    await p.waitForFunction(() => location.hash === "#settings/setup" && !document.querySelector("dialog[open]"));
  });
  await check("start-no-steps", "#now/new", { prep: x => { x.onbDown = true; } }, async (p, name) => {
    await openWays(p);
    expect(await terminal(p).locator(".tag").innerText() === "Not known" && !(await terminal(p).innerText()).includes("onboard.sh cli"), name + ": the state is not known: " + await terminal(p).innerText());
  });
  await check("start-run", "#tools", { prep: useSamples["start-ready"] }, async (p, name) => {
    await p.click("#new-task");
    await p.fill("#task-repo", "bad repo");
    await p.fill("#task-ref", "main");
    await p.click("#task-prompt");
    await p.keyboard.type("Correct the ");
    await reload(p);
    await p.keyboard.type("test");
    expect(await p.inputValue("#task-prompt") === "Correct the test" && await p.inputValue("#task-repo") === "bad repo", name + ": the texts and the focus stay through a reload");
    await p.click("[id='task-program:codex']");
    expect((await form(p).innerText()).includes("Codex used 84% of its 7 days."), name + ": the use of the program: " + await form(p).innerText());
    await p.click("#task-run");
    await form(p).locator(".error").waitFor();
    expect((await form(p).innerText()).includes("The repository must have the form owner/name.") && await p.inputValue("#task-prompt") === "Correct the test", name + ": the error of the API, and the text stays: " + await form(p).innerText());
    expect(await p.evaluate(() => document.querySelector("dialog .error").getBoundingClientRect().top >= document.getElementById("task-run").getBoundingClientRect().bottom), name + ": the error is below the button");
    expect(await focusId(p) === "task-run", name + ": the button has the focus after the error: " + await focusId(p));
    await looks(p, name + "-error");
    // The text of the instruction stays when the person closes the form.
    await p.click("dialog[open] button.x");
    await p.waitForSelector("#task-prompt", { state: "detached" });
    await p.click("#new-task");
    expect(await p.inputValue("#task-prompt") === "Correct the test" && await p.inputValue("#task-repo") === "bad repo" && await p.inputValue("#task-ref") === "main" && await p.getAttribute("[id='task-program:codex']", "aria-pressed") === "true", name + ": the form stays as it was after it was closed: " + await p.inputValue("#task-prompt"));
    await p.fill("#task-repo", "demo/app");
    await p.fill("#task-ref", "main");
    await p.click("#task-run");
    // The page Now shows the plane that comes.
    await p.waitForFunction(() => location.hash === "#now" && !document.querySelector("dialog[open]"));
    expect(JSON.stringify(JSON.parse(w.calls[w.calls.length - 1].replace("/api/tasks ", ""))) === JSON.stringify({ program: "codex", prompt: "Correct the test", repo: "demo/app", ref: "main" }), name + ": the request: " + posts());
    await p.waitForFunction(() => document.activeElement.id === "new-task").catch(() => {});
    expect(await focusId(p) === "new-task", name + ": the button that opens the form has the focus: " + await focusId(p));
    await p.click("#new-task");
    expect(await p.inputValue("#task-prompt") === "" && await p.inputValue("#task-repo") === "", name + ": the texts go after the start");
  });
  // A new version of the broker does not take the text of a new task away, also when its form is closed.
  await check("start-new-version", "#now/new", { prep: useSamples["start-ready"] }, async (p, name) => {
    await p.fill("#task-prompt", "Correct the test");
    await p.keyboard.press("Escape");
    await p.waitForSelector("#task-prompt", { state: "detached" });
    await p.evaluate(() => { window.again = 0; portal.browser.reload = () => { window.again++; }; });
    w.version = "new5678";
    await reload(p);
    await p.waitForSelector("text=Groundcrew has a new version. Copy the text of your new task first. Reload the page.");
    expect(await p.evaluate(() => window.again) === 0, name + ": the page did not load again by itself");
    await p.click("#new-task");
    expect(await p.inputValue("#task-prompt") === "Correct the test", name + ": the text is there");
  });
  // The page Now tells when it cannot read something. It does not say that all is well.
  await check("now-not-read", "#now", { gives500: true, prep: x => { x.tasksDown = true; } }, async (p, name) => {
    await p.waitForSelector("text=The broker cannot read all tasks: the tasks are not readable");
    expect(!(await p.innerText("#page")).includes("No task ended yet."), name + ": the part Just done");
    w.stateDown = true;
    await reload(p);
    await p.waitForSelector(".tower:has-text('Does not answer')");
  });
  await check("start-copy", "#now/new", { prep: useSamples["start-new"] }, async (p, name) => {
    await openWays(p);
    await p.evaluate(() => { Object.defineProperty(navigator, "clipboard", { value: { writeText: async t => { (window.copied = window.copied || []).push(t); } }, configurable: true }); });
    for (const b of await drawer(p).locator(".cmd button").all()) { await b.click(); await p.waitForTimeout(50); }
    expect((await p.evaluate(() => window.copied)).join("|") === 'sh scripts/onboard.sh cli|groundcrew run "Fix the failing test and open a pull request"|groundcrew skill install', name + ": the commands: " + await p.evaluate(() => window.copied));
    await p.evaluate(() => { Object.defineProperty(navigator, "clipboard", { value: { writeText: async () => { throw new Error("refused"); } }, configurable: true }); });
    await coder(p).locator("button").click();
    await drawer(p).locator(".error").waitFor();
    expect((await coder(p).innerText()).includes("Copy the command by hand.") && await drawer(p).locator(".error").count() === 1, name + ": the text after a refusal is below its command");
  });

  // -- The tasks of the portal on the page Tasks --
  const tasks = p => p.locator(".tasklist");
  const taskPage = p => p.locator(".detail");
  const out = p => p.locator("#task-log").innerText();
  const manyTasks = x => { x.tasks = [running(), task({ task: "aa918130580d", program: "codex", repo: "", prompt: "Write a long text. ".repeat(12), started: ago(26) }), task({ task: "b".repeat(64), repo: "o".repeat(39) + "/" + "r".repeat(100), state: "failed", exit_code: 1, started: ago(50) })]; };
  for (const [size, o] of setupSizes) await check("tasks-list-" + size, "#tasks", { ...o, variant: "no-sandboxes", prep: manyTasks }, async (p, name) => {
    const rows = tasks(p).locator(".line"), texts = (await rows.allInnerTexts()).map(t => t.replace(/\s+/g, " "));
    expect(texts.length === 3, name + ": the tasks: " + texts.join(" | "));
    for (const [i, want] of [["Fix the failing test", "Claude Code, Task 3f9a1c22, Runs"], ["Codex, Task aa918130580d, Done, 26 h ago"], ["Failed"]].entries()) for (const x of want) expect(texts[i].includes(x), name + ": no '" + x + "' in the row " + i + ": " + texts[i]);
    const long = "Write a long text. ".repeat(12);
    expect(texts[1].includes(long.slice(0, 80).trim()) && !texts[1].includes(long.slice(0, 82).trim()), name + ": the first 80 characters: " + texts[1]);
    expect(await rows.first().getAttribute("href") === "#tasks/3f9a1c22", name + ": the link of a task");
    await looks(p, name);
    await p.fill("#task-q", "codex WRITE");
    expect(await rows.count() === 1, name + ": the search finds one task: " + await rows.allInnerTexts());
    await p.fill("#task-q", "no such words");
    expect((await tasks(p).innerText()).includes("No task matches “no such words”."), name + ": the text for no result");
  });
  await check("tasks-list-empty", "#tasks", { variant: "no-sandboxes" }, async (p, name) => {
    expect((await tasks(p).innerText()).includes("No task yet. Give the first one"), name + ": the text: " + await tasks(p).innerText());
    await p.locator("#tasks-start").focus();
    await reload(p);
    expect(await focusId(p) === "tasks-start", name + ": the button keeps the focus through a reload: " + await focusId(p));
    await p.keyboard.press("Enter");
    await p.waitForSelector("#task-prompt");
  });
  await check("tasks-list-error", "#tasks", { gives500: true, prep: x => { x.tasksDown = true; } }, async (p, name) => {
    expect((await tasks(p).innerText()).includes("The broker cannot read the tasks: the tasks are not readable"), name + ": the error");
    expect((await tasks(p).innerText()).includes("DEMO-12"), name + ": the tasks of the platforms stay");
  });
  const taskText = {
    "task-done": ["Task 3f9a1c22", "Claude Code. Task 3f9a1c22. Repository demo/app. 4 min 12 s.", "Done", "Fix the failing test and open a pull request", "12 tests passed.", "Open pull request #12", "Continue this task"],
    "task-running": ["Task 3f9a1c22", "Claude Code. Task 3f9a1c22. Repository demo/app. 14 s.", "Runs", "I read the failing test first.", "Stop"],
  };
  for (const s of Object.keys(taskText)) for (const [size, o] of setupSizes) await check(s + "-" + size, "#tasks/3f9a1c22", { ...o, prep: useSamples[s] }, async (p, name) => {
    await p.waitForSelector("#task-log");
    const t = await taskPage(p).innerText();
    for (const want of taskText[s]) expect(t.includes(want), name + ": no text '" + want + "' in: " + t);
    expect(t.includes("Continue this task") === (s === "task-done") && await currentPlace(p) === "Tasks" && await p.locator("#task-back").isVisible() === (o.width === 400), name + ": the parts of the page: " + t);
    await looks(p, name);
  });
  const atTheEnd = "Claude Code gives its answer at the end.";
  for (const [name, x, shows] of [["claude", running(), true], ["claude-no-output", running({ lines: [], later: [] }), true], ["codex", running({ program: "codex" }), false], ["done", task(), false]]) {
    await check("task-answer-" + name, "#tasks/3f9a1c22", { prep: y => { y.tasks = [x]; } }, async p => {
      await p.waitForSelector("#task-text");
      expect((await taskPage(p).innerText()).includes(atTheEnd) === shows, "task-answer-" + name + ": the line about the answer: " + await taskPage(p).innerText());
    });
  }
  await check("task-running-lines", "#tasks/3f9a1c22", { prep: x => { useSamples["task-running"](x); Object.assign(x.tasks[0], { open: "The test failed bec", lines: Array.from({ length: 60 }, (y, i) => "line " + (i + 1)) }); x.tasks[0].later.push([], [], ["the last line"]); } }, async (p, name) => {
    await p.waitForSelector("#task-log");
    expect((await out(p)).endsWith("line 60\nThe test failed bec"), name + ": the line with no end shows: " + (await out(p)).slice(-60));
    // The page asks again after 2 s, for the lines after the last complete one, and replaces the line with no end.
    await p.waitForFunction(() => document.querySelector("#task-log").textContent.endsWith("I corrected it."), null, { timeout: 3500 });
    expect((await out(p)).endsWith("line 60\nThe test failed because the date had no time zone.\nI corrected it."), name + ": the 2 later lines: " + (await out(p)).slice(-120));
    const asked = w.gets.filter(g => g.startsWith("/api/tasks/") && !g.endsWith("/jobs"));
    expect(asked.slice(0, 2).join() === "/api/tasks/3f9a1c22?after=0,/api/tasks/3f9a1c22?after=60", name + ": the requests: " + asked);
    const at = () => p.evaluate(() => { const e = document.querySelector("#task-log"); return [e.scrollTop, e.scrollTop + e.clientHeight >= e.scrollHeight - 2]; });
    expect((await at())[1], name + ": the output follows its end");
    await p.evaluate(() => { document.querySelector("#task-log").scrollTop = 40; });
    await p.waitForFunction(() => document.querySelector("#task-log").textContent.endsWith("the last line"), null, { timeout: 8000 });
    expect((await at())[0] === 40, name + ": the output keeps the position of the person: " + await at());
    expect((await out(p)).split("\n").length === 63, name + ": each line one time: " + (await out(p)).split("\n").length);
  });
  await check("task-lines-lost", "#tasks/3f9a1c22", { prep: x => { x.tasks = [running({ dropped: 40, lines: ["line 41", "line 42"], later: [] })]; } }, async (p, name) => {
    await p.waitForSelector("#task-log");
    expect(await out(p) === "[... 40 lines are not shown ...]\nline 41\nline 42", name + ": the start is lost: " + await out(p));
    Object.assign(w.tasks[0], { dropped: 50, lines: ["line 51"] });
    await reload(p);
    expect(await out(p) === "[... 40 lines are not shown ...]\nline 41\nline 42\n[... 8 lines are not shown ...]\nline 51", name + ": lines in the middle are lost: " + await out(p));
    // The broker started again and has fewer lines: the page reads them from the start.
    Object.assign(w.tasks[0], { state: "failed", error: "The broker stopped.", exit_code: null, dropped: 0, lines: ["line 1", "line 2"] });
    await reload(p);
    expect(await out(p) === "line 1\nline 2" && (await taskPage(p).innerText()).includes("The broker stopped.") && (await taskPage(p).innerText()).includes("Failed"), name + ": after a start of the broker: " + await taskPage(p).innerText());
    await looks(p, name);
  });
  await check("task-stop", "#tasks/3f9a1c22", { prep: useSamples["task-running"] }, async (p, name) => {
    const stop = taskPage(p).locator("button", { hasText: /^Stop$/ });
    await stop.click();
    expect((await p.locator(".ask").innerText()).includes("Do you want to stop this task?") && await focusId(p) === "keep" && !w.calls.length, name + ": the question: " + await p.locator(".ask").innerText());
    await looks(p, name);
    await p.click("#sure");
    await taskPage(p).locator(".does", { hasText: "Stops" }).waitFor();
    expect(w.calls.join() === "/api/tasks/3f9a1c22/stop {}", name + ": the stop was sent: " + posts());
    expect(await taskPage(p).locator("button").count() === 0, name + ": no button while the task stops");
    Object.assign(w.tasks[0], { state: "failed", stopping: false, error: "Stopped by the owner." });
    await p.waitForSelector("[id^=task-next]", { timeout: 3500 });
    expect((await taskPage(p).innerText()).includes("Stopped by the owner."), name + ": the cause");
  });
  // The task ends before the answer to the question. The next run does not ask it again.
  await check("task-stop-late", "#tasks/3f9a1c22", { prep: useSamples["task-running"] }, async (p, name) => {
    await taskPage(p).locator("button", { hasText: /^Stop$/ }).click();
    await p.waitForSelector(".ask");
    Object.assign(w.tasks[0], { state: "done", exit_code: 0 });
    await reload(p);
    await p.waitForSelector("[id^=task-next]");
    Object.assign(w.tasks[0], { state: "running", exit_code: null });
    await reload(p);
    await taskPage(p).locator("button", { hasText: /^Stop$/ }).waitFor();
    expect(await p.locator(".ask").count() === 0, name + ": the question comes back by itself");
  });
  await check("task-continue", "#tasks/3f9a1c22", { prep: useSamples["task-done"] }, async (p, name) => {
    const link = p.locator("a", { hasText: "Open pull request #12" });
    expect(await link.getAttribute("href") === "https://github.com/demo/app/pull/12" && await link.getAttribute("rel") === "noopener noreferrer", name + ": the link: " + await link.getAttribute("href"));
    expect(await p.getByLabel("The next instruction for the same sandbox and work folder").getAttribute("id") === "task-next:3f9a1c22", name + ": the label");
    expect(!(await taskPage(p).innerText()).includes("Of the last instruction"), name + ": one run has no line about the last instruction");
    await p.click("[id^=task-again]");
    await taskPage(p).locator(".error").waitFor();
    expect((await taskPage(p).innerText()).includes("Not done: the prompt is empty"), name + ": the error of the API");
    expect((await focusId(p)).startsWith("task-again"), name + ": the button has the focus after the error: " + await focusId(p));
    await p.fill("[id^=task-next]", "Add a test");
    await reload(p);
    expect(await p.inputValue("[id^=task-next]") === "Add a test", name + ": the text stays through a reload");
    await p.click("[id^=task-again]");
    await p.waitForSelector("button:text-is('Stop')");
    expect(w.calls[w.calls.length - 1] === '/api/tasks {"task":"3f9a1c22","continue":true,"prompt":"Add a test"}', name + ": the request: " + posts());
    expect((await flat(taskPage(p))).includes("Output Of the last instruction Add a test") && (await out(p)).endsWith("--- Add a test ---"), name + ": the last instruction: " + await taskPage(p).innerText());
    expect(await p.locator("[id^=task-next]").count() === 0 && !(await p.evaluate(() => portal.memory())).includes("task-next") && await focusId(p) === "task-log", name + ": the text goes, and the focus goes to the output: " + await focusId(p));
    await looks(p, name);
  });
  // The output and the prompt are data: they show as text, and only a URL of the correct form becomes a link.
  await check("task-hostile", "#tasks/3f9a1c22", { prep: x => { x.tasks = [task({ prompt: "<img src=x onerror=alert(1)>\nline two", lines: ["<b>bold</b> javascript:alert(1)", "https://github.com/demo/app/pull/12abc", "https://github.com/demo/../pull/3",
    "https://github.com/demo/app/pull/new/main", "http://github.com/demo/app/pull/4", "https://github.com.example.net/demo/app/pull/5", "https://github.com/demo/app/extra/pull/6"] })]; } }, async (p, name) => {
    await p.waitForSelector("#task-log");
    expect(await taskPage(p).locator("img, b:not(.does b)").count() === 0 && (await out(p)).includes("<b>bold</b>") && (await taskPage(p).innerText()).includes("<img src=x onerror=alert(1)>\nline two"), name + ": the text stays text");
    expect((await taskPage(p).locator("a").allInnerTexts()).join() === "All tasks", name + ": no link: " + await taskPage(p).locator("a").allInnerTexts());
    await looks(p, name);
  });
  await check("task-unknown", "#tasks/00ff", { width: 400 }, async (p, name) => {
    await p.waitForSelector("text=This task is not in the list.");
    await looks(p, name);
    await p.click("text=All tasks");
    await tasks(p).waitFor();
    expect(await p.evaluate(() => location.hash) === "#tasks", name + ": the link back");
  });
  await check("task-other", "#tasks", { prep: manyTasks }, async (p, name) => {
    w.tasks[1].lines = ["other output"];
    await p.locator("[id='open:3f9a1c22']").focus();
    await reload(p);
    expect(await focusId(p) === "open:3f9a1c22", name + ": the link keeps the focus through a reload: " + await focusId(p));
    await p.keyboard.press("Enter");
    await p.waitForSelector("text=I read the failing test first.");
    await p.goBack();
    await p.click("[id='open:aa918130580d']");
    await p.waitForSelector("#task-log");
    expect(await out(p) === "other output" && (await taskPage(p).innerText()).includes("Codex. Task aa918130580d. No repository. 4 min 12 s."), name + ": only the output of this task: " + await taskPage(p).innerText());
  });
  // A new draw does not remove the text that the person selected in the output.
  await check("task-select-text", "#tasks/3f9a1c22", { prep: useSamples["task-done"] }, async (p, name) => {
    await p.waitForSelector("#task-log");
    await p.evaluate(() => getSelection().selectAllChildren(document.querySelector("#task-log")));
    await reload(p);
    expect((await p.evaluate(() => String(getSelection()))).includes("12 tests passed."), name + ": the selected text stays");
    await p.evaluate(() => getSelection().selectAllChildren(document.querySelector("#task-text")));
    await reload(p);
    expect(await p.evaluate(() => String(getSelection())) === "Fix the failing test and open a pull request", name + ": the selected prompt stays: " + await p.evaluate(() => String(getSelection())));
  });
  // holdPost keeps the answers to the starts of tasks back until the call of its result. status: an error in place of the answer.
  const holdPost = async (p, status) => {
    let release;
    const held = new Promise(done => { release = done; });
    await p.route("**/api/tasks", async r => {
      if (r.request().method() !== "POST") return r.continue();
      const answer = status ? { status, contentType: "application/json", body: '{"error":"the error of the first task"}' } : { response: await r.fetch() };
      await held;
      await r.fulfill(answer);
    });
    return async () => { release(); await p.waitForTimeout(400); };
  };
  const goTo = async (p, hash) => { await p.evaluate(h => { location.hash = h; }, hash); await p.waitForTimeout(300); };
  // A new read (the one after an action) starts while an older read has no answer yet. The older answer comes last and does not count.
  await check("task-late-answer", "#tasks/3f9a1c22", { prep: x => { x.tasks = [task({ lines: ["l1", "l2"] })]; } }, async (p, name) => {
    await p.waitForSelector("#task-log");
    let release, arrived, first = true;
    const held = new Promise(done => { release = done; });
    const seen = new Promise(done => { arrived = done; });
    w.tasks[0].lines = ["l1", "l2", "l3"];
    await p.route("**/api/tasks/3f9a1c22?after=2", async r => {
      const late = first;
      first = false;
      const response = await r.fetch();
      if (late) { arrived(); await held; }
      await r.fulfill({ response });
    });
    await p.evaluate(() => { portal.load(); });
    await Promise.race([seen, p.waitForTimeout(5000)]);
    expect(!first && await out(p) === "l1\nl2", name + ": the first read waits: " + await out(p));
    await reload(p);
    expect(await out(p) === "l1\nl2\nl3", name + ": the next read has the new line: " + await out(p));
    release();
    await p.waitForTimeout(300);
    w.tasks[0].lines = ["l1", "l2", "l3", "l4"];
    await reload(p);
    expect(await out(p) === "l1\nl2\nl3\nl4", name + ": each line one time, and no line is lost: " + await out(p));
  });
  const twoTasks = x => { x.tasks = [task({ lines: ["one"] }), task({ task: "aa918130580d", lines: ["two"] })]; };
  for (const status of [0, 409]) await check("task-two-continue-" + (status || "good"), "#tasks/3f9a1c22", { prep: twoTasks }, async (p, name) => {
    const release = await holdPost(p, status);
    await p.fill("[id^=task-next]", "For the first task");
    await p.click("[id^=task-again]");
    await goTo(p, "#tasks/aa918130580d");
    expect(await p.locator("[id^=task-again]").innerText() === "Run", name + ": the button of the other task does not wait: " + await p.locator("[id^=task-again]").innerText());
    await p.fill("[id^=task-next]", "For the second task");
    await release();
    expect(await p.inputValue("[id^=task-next]") === "For the second task", name + ": the text of the other task stays: " + await p.inputValue("[id^=task-next]"));
    expect((await focusId(p)).startsWith("task-next") && !(await taskPage(p).innerText()).includes("the error of the first task"), name + ": the focus stays, and no error of the first task: " + await focusId(p) + " " + await taskPage(p).innerText());
  });
  await check("task-continue-return", "#tasks/3f9a1c22", { prep: twoTasks }, async (p, name) => {
    const release = await holdPost(p);
    await p.fill("[id^=task-next]", "The first text");
    await p.click("[id^=task-again]");
    await goTo(p, "#tasks");
    w.tasks[0].state = "done"; // the run ended before its answer came
    await goTo(p, "#tasks/3f9a1c22");
    await p.fill("[id^=task-next]", "The new text");
    await release();
    expect(await p.inputValue("[id^=task-next]") === "The new text", name + ": the new text stays: " + await p.inputValue("[id^=task-next]"));
  });
  await check("start-run-return", "#now/new", {}, async (p, name) => {
    const release = await holdPost(p);
    await p.fill("#task-prompt", "The first text");
    await p.click("#task-run");
    await goTo(p, "#machines");
    await release();
    expect(await p.evaluate(() => location.hash) === "#machines" && await drawer(p).count() === 0, name + ": the person stays on the other page: " + await p.evaluate(() => location.hash));
  });
  await check("task-box-height", "#now/new", {}, async (p, name) => {
    await p.waitForTimeout(500); // the form comes in from the side
    const box = await p.locator("#task-prompt").boundingBox(), y = box.y + box.height - 4;
    await p.mouse.move(box.x + box.width - 4, y);
    await p.mouse.down();
    await p.mouse.move(box.x + box.width - 4, y + 120, { steps: 4 });
    await p.mouse.up();
    const height = async () => Math.round((await p.locator("#task-prompt").boundingBox()).height), high = await height();
    expect(high > box.height + 100, name + ": the person made the box higher: " + high);
    await reload(p);
    expect(await height() === high, name + ": the height stays through a reload: " + await height());
  });
  // The status line stays the same element, so a screen reader says each change of the state.
  await check("task-heard", "#tasks/3f9a1c22", { prep: useSamples["task-running"] }, async (p, name) => {
    await p.waitForSelector("#task-log");
    const heard = p.locator("#page [role=status]");
    expect(await heard.count() === 1 && await heard.textContent() === "Task 3f9a1c22: Runs", name + ": the line: " + await heard.allTextContents());
    await p.evaluate(() => { const e = document.querySelector("#page [role=status]"); if (e) e.mark = 1; });
    Object.assign(w.tasks[0], { state: "failed", error: "The broker stopped.", exit_code: null });
    await reload(p);
    expect(await p.evaluate(() => { const e = document.querySelector("#page [role=status]"); return !!e && e.mark === 1 && e.textContent; }) === "Task 3f9a1c22: Failed", name + ": the same element has the new state: " + await heard.allTextContents());
    await looks(p, name);
  });

  // -- Macs --
  const machines = [["jobs", { variant: "jobs" }, ["mac-1 Connected macOS. The build VM is on. DEMO-12 Add the export button demo, Builder xcodebuild test -scheme App 12 min of 30 min Second run, after a fault of the Mac: the disk of the build VM was full Cancel job",
      "DEMO-14 Show the list of exports demo, Builder maestro test flows 6 min of 30 min Cancel job", "Next jobs They wait for a free place DEMO-12 Add the export button demo, Builder. xcodebuild test -scheme App Waits Number 1 in the queue", "Last jobs Since the broker started", "Passed 2 h 30 min ago", "Failed 4 h 30 min ago Exit code 65", "Failed 6 h 30 min ago this job filled the disk of the build VM: 38.2 GiB free at the start, 0.0 GiB at the lowest. The broker does not run it again. Use less disk space, then send the job again. The log can also show failures of the code",
      "Disk of the build VM 9 GB free (low)", "Processes 2301 of 2666 (high)", "Last fault: the disk of the build VM was full, 18 min ago"]],
    ["free", {}, ["mac-1 Connected macOS. The build VM is on. Free place", "Disk of the build VM 135 GB free", "Processes 214 of 2666", "No job ended yet."]],
    ["off", { variant: "mac-off" }, ["mac-1 Not connected macOS The broker has no connection to this Mac. Is the Mac on? A job that runs there continues", "The first job tells how the machine is."]],
    ["none", { variant: "no-macs" }, ["There are no Macs An agent sends a test plan", "The first build takes an hour or more.", "Add a Mac", "There are no Linux machines."]]];
  for (const [kind, more, want] of machines) for (const [size, o] of sizes) await check("macs-" + kind + "-" + size, "#machines", { ...o, ...more }, async (p, name) => {
    await p.waitForSelector(".mach");
    const t = await flat(p.locator("#page"));
    for (const x of want) expect(t.includes(x), name + ": no text '" + x + "' in: " + t);
    expect(!(await cutBoxes(p)).length, name + ": cut or wider than its box: " + (await cutBoxes(p)).join(", "));
    await full(p, "page-" + name);
  });
  // The broker gives 20 last jobs at most, the newest end first. The first one waited for hours, and then it failed.
  const lastJobs = Array.from({ length: 20 }, (x, i) => job("last-" + i, i % 7 ? "passed" : "failed", { os: "linux", cmd: "bash scripts/test/suites.sh",
    queued: ago(i ? 1 + i * 0.2 : 9), started: ago(0.5 + i * 0.2), ended: ago(0.1 + i * 0.2), exit_code: i % 7 ? 0 : 1,
    label: { ...issue, issue: "DEMO-" + (8 + i % 4), title: ["Encrypt the keys on the disk", "Install an update at night", "Correct the text of the sign-in page", "Add the export button"][i % 4] } }));
  for (const [size, o] of sizes) await check("macs-last-jobs-" + size, "#machines", { ...o, prep: x => { x.lastJobs = lastJobs; } }, async (p, name) => {
    const rows = sec(p, "Last jobs").locator(".row");
    await rows.first().waitFor();
    expect(await rows.count() === 20, name + ": the rows: " + await rows.count());
    const t = await flat(rows.first());
    expect(t.includes("DEMO-8") && t.includes("Failed 6 min ago Exit code 1"), name + ": the first row: " + t);
    expect(!(await cutBoxes(p)).length, name + ": cut or wider than its box: " + (await cutBoxes(p)).join(", "));
    await full(p, "page-" + name);
  });
  await check("macs-cancel", "#machines", { variant: "jobs" }, async (p, name) => {
    await p.locator("[data-job=job-1] button", { hasText: "Cancel job" }).click();
    expect((await p.locator(".ask").innerText()).includes("Cancel this job?"), name + ": the question");
    await p.click("#sure");
    await p.waitForTimeout(300);
    expect(w.calls.includes("/api/jobs/job-1/cancel {}"), name + ": the cancel was sent: " + posts());
  });

  // -- Settings --
  const parts = [["setup", "Setup", "text=Core is complete"], ["platform", "Task platforms", "text=Address and tokens"], ["hosts", "Allowed hosts", "#set-hosts"], ["skills", "Tool skills", "table.skills"], ["health", "Versions and health", "text=Daily check"], ["browsers", "Browsers", "text=Safari on iPhone"], ["log", "Log", "#log"]];
  for (const [id, title, sign] of parts) for (const [size, o] of sizes) await check("settings-" + id + "-" + size, "#settings/" + id, o, async (p, name) => {
    await p.waitForSelector(sign);
    expect(await currentPart(p) === title && await currentPlace(p) === "Settings", name + ": the part: " + await currentPart(p));
    // On a phone the parts are one row that scrolls. The part of the page is in view.
    expect(await p.locator(".settings > nav a[aria-current=page]").evaluate(e => { const a = e.getBoundingClientRect(); return a.left >= 0 && a.right <= innerWidth; }), name + ": the name of the part is in view");
    expect(!(await cutBoxes(p)).length, name + ": cut or wider than its box: " + (await cutBoxes(p)).join(", "));
    await full(p, "page-" + name);
  });
  // -- The browsers that are signed in, Add a device, QR, 6-char code, passkeys --
  const browsers = p => sec(p, "Browsers that are signed in");
  for (const [size, o] of sizes.slice(0, 2)) await check("settings-browsers-" + size, "#settings/browsers", o, async (p, name) => {
    await p.waitForSelector("text=Safari on iPhone");
    const t = (await browsers(p).innerText()).replace(/\s+/g, " ");
    expect(t.includes("Chrome on macOS This browser. Signed in on") && t.includes("Safari on iPhone Signed in on") && t.includes("with a scan, from Chrome on macOS") && t.includes("Last use: 3 days ago."), name + ": the two browsers: " + t);
    // This browser is the first. Its button is also in the navigation of a computer.
    expect(await browsers(p).locator(".row").first().locator("#sign-out-here").count() === 1, name + ": this browser has the button Sign out");
    await full(p, name);
    // BDD 2: Local-only install -> Add a device explains why no QR and shows "Open it in my home network".
    await p.click("#add-device");
    await p.waitForSelector("#local-only-box");
    expect(await p.locator("#qr-box").count() === 0 && (await p.innerText("#local-only-box")).includes("Open it in my home network"), name + ": local-only box with no QR");
    await full(p, name + "-local");
    // Open home network -> QR box appears with real PNG and address.
    await p.click("#network-open");
    await p.waitForSelector("#qr-box img.qr");
    expect((await p.innerText("#qr-box")).includes("http://192.0.2.10:3200"), name + ": QR box has network address");
    await full(p, name + "-qr");
    // BDD 2: Valid 6-char code shows confirm box (Permit / Refuse); invalid code shows error.
    await p.fill("#device-code", "K4T 9MX");
    await p.click("#check-device-code");
    await p.waitForSelector("#confirm-device");
    expect((await p.innerText("#confirm-device")).includes("Edge on Windows wants to sign in"), name + ": confirm box");
    await full(p, name + "-confirm");
    await p.click("#refuse-device");
    await p.waitForSelector("#device-code");
    await p.fill("#device-code", "222 222");
    await p.click("#check-device-code");
    await p.waitForSelector("text=There is no device with this code");
    await p.fill("#device-code", "K4T 9MX");
    await p.click("#check-device-code");
    await p.waitForSelector("#confirm-device");
    await p.click("#permit-device");
    await p.waitForSelector("text=Edge on Windows");
    // The owner signs the phone out and removes a passkey.
    await browsers(p).locator(".row", { hasText: "Safari on iPhone" }).locator("button", { hasText: /^Sign out$/ }).click();
    await p.waitForFunction(() => !document.body.innerText.includes("Safari on iPhone"));
    expect(w.calls.includes("/api/sessions/0f9e8d7c6b5a/sign-out {}") && (await browsers(p).innerText()).includes("Chrome on macOS"), name + ": the phone is signed out, this browser is not: " + posts());
    await p.click("#pk-del-pk1122334455");
    await p.waitForFunction(() => !document.body.innerText.includes("Passkey on macOS"));
    expect(w.calls.some(c => c.startsWith("DELETE /api/passkeys/pk1122334455")), name + ": passkey removed");
  });
  await check("settings-browsers-one-container", "#settings/browsers/add", { prep: x => { x.network = { ...x.network, one_container: true, docker_run: "docker rm -f gc2 && docker run -d --name gc2 --privileged --restart unless-stopped -p 3200:3200 -v gc2:/data ghcr.io/can-can/groundcrew" }; } }, async (p, name) => {
    await p.waitForSelector("#copy-docker-run");
    expect(await p.locator("#network-open").count() === 0, name + ": one-container shows docker run instead of toggle button");
    await full(p, name);
  });
  await check("rail-add-device", "#now", {}, async (p, name) => {
    await p.click("#add-device-link");
    await p.waitForSelector("#add-device-panel");
    expect(await p.evaluate(() => location.hash) === "#settings/browsers/add", name + ": rail link opens Add a device");
  });
  await check("settings-browsers-sign-out-all", "#settings/browsers", { leaves: true }, async (p, name) => {
    await p.waitForSelector("text=Safari on iPhone");
    await browsers(p).locator("button", { hasText: "Sign out of all" }).click();
    expect((await browsers(p).innerText()).includes("Do you want to sign out of all browsers and remove all passkeys, also this one?") && !w.calls.some(c => c.startsWith("/api/sessions/sign-out-all")), name + ": the question comes before the request");
    await p.click("#keep");
    expect(!(await browsers(p).innerText()).includes("Do you want to sign out") && w.signedIn, name + ": Keep closes the question");
    await browsers(p).locator("button", { hasText: "Sign out of all" }).click();
    await p.click("#sure");
    await p.waitForSelector("#signin-form");
    expect(w.calls.includes("/api/sessions/sign-out-all {}") && await p.locator("#page").isHidden(), name + ": all browsers and passkeys are signed out: " + posts());
    await p.click("#no-browser-help summary");
    const back = await p.innerText("#signin");
    expect(back.includes("sh scripts/onboard.sh portal-link"), name + ": the sign-in page has the command for a link: " + back);
    await full(p, name);
  });
  await check("settings-browsers-open", "#settings/browsers", { prep: x => { x.adminOpen = true; } }, async (p, name) => {
    await p.waitForSelector("text=This portal has --admin-open");
    expect(await browsers(p).locator("button").count() === 0, name + ": a portal with --admin-open has no buttons for the browsers");
  });

  // -- Keys --
  for (const [size, o] of sizes) await check("keys-" + size, "#access", o, async (p, name) => {
    await p.waitForSelector("text=Each other thing that you gave to Groundcrew");
    await full(p, "page-" + name);
  });
  await check("keys-rows", "#access", {}, async (p, name) => {
    await p.waitForSelector("text=Each other thing that you gave to Groundcrew");
    const store = (await sec(p, "Where Groundcrew keeps what you gave").innerText()).replace(/\s+/g, " ");
    expect(store.includes("built-in On this computer, encrypted. It answers. 5 secrets. Encrypted"), name + ": the row of the secret store: " + store);
    const row = id => p.locator(`[id="key-${id}"]`);
    const linear = (await row("connector:linear").innerText()).replace(/\s+/g, " ");
    expect(linear.includes("Kept in OpenConnector. No end that Groundcrew knows"), name + ": the row of a tool: " + linear);
    expect((await row("machine:studio").innerText()).includes("Kept in the machine itself."), name + ": the row of a Mac");
    // Replace goes to the page where the owner changes the key.
    await row("connector:linear").locator("a.btn").click();
    await p.waitForFunction(() => location.hash === "#tools/linear");
  });
  for (const [size, o] of sizes.slice(0, 2)) await check("keys-ending-" + size, "#now", { ...o, prep: x => { x.keysEnding = true; x.handFiles = ["claude_oauth_token", "gh_pat"]; } }, async (p, name) => {
    // The page Now tells that a key ends soon.
    const need = p.locator("section", { hasText: "Needs you" }).last();
    await need.waitFor();
    expect((await flat(need)).includes("The GitHub token ends in 12 days After that, your agents cannot push. Open"), name + ": the page Now: " + await flat(need));
    await full(p, "page-" + name + "-now");
    await goTo(p, "#access");
    await p.waitForSelector("text=Each other thing that you gave to Groundcrew");
    // The line of the ends has the code accounts too.
    expect((await flat(p.locator(".ends-line"))).includes("GitHub token"), name + ": the line of the ends: " + await flat(p.locator(".ends-line")));
    const store = (await sec(p, "Where Groundcrew keeps what you gave").innerText()).replace(/\s+/g, " ");
    expect(store.includes("Files that you can delete") && store.includes("claude_oauth_token, gh_pat"), name + ": the files by hand: " + store);
    await full(p, "page-" + name);
  });
  await check("keys-not-encrypted", "#access", { width: 390, scheme: "dark", prep: x => { x.storePlain = true; x.toolsDown = true; } }, async (p, name) => {
    await p.waitForSelector("text=Not encrypted");
    expect((await p.locator("#page").innerText()).includes("OpenConnector does not answer, so the keys of the tools are not in this list."), name + ": the fault of the tools");
    await full(p, "page-" + name);
  });
  await check("keys-no-answer", "#access", { prep: x => { x.keysDown = true; } }, async (p, name) => {
    await p.waitForSelector("text=The broker cannot read the keys");
  });

  await check("settings-hosts", "#settings/hosts", {}, async (p, name) => {
    await p.waitForSelector("text=Allowed hosts");
    const hosts = sec(p, "A sandbox has no network"), box = p.locator("#set-hosts"), t = await hosts.innerText();
    for (const want of ["api.anthropic.com", "objects.githubusercontent.com and 12 more", "registry.npmjs.org", "Fixed", "Hosts that you add"]) expect(t.includes(want), name + ": no text '" + want + "' in: " + t);
    expect((await hosts.locator(".row .name").allInnerTexts()).join() === "Model hosts of Antigravity,Model hosts of Claude,Model hosts of Codex,Model hosts of Grok,GitHub,Packages", name + ": the fixed hosts: " + await hosts.locator(".row .name").allInnerTexts());
    expect(await box.inputValue() === "*.pythonhosted.org\npypi.org", name + ": the added hosts: " + await box.inputValue());
    // A long host list is short at first. The owner opens it, and it stays open after a draw.
    const more = hosts.locator("details");
    expect(await more.count() === 1 && !(await more.evaluate(d => d.open)), name + ": the long host list is closed at first");
    await more.locator("summary").click();
    await reload(p);
    expect(await more.evaluate(d => d.open) && (await more.innerText()).includes("results11.blob.example.net"), name + ": the open host list stays open after a draw");
    await box.click();
    await p.keyboard.press("Control+End");
    await p.keyboard.type("\n10.0.0.");
    const before = w.gets.filter(g => g === "/api/state").length;
    await p.waitForTimeout(6000); // longer than the 5 seconds between two reloads
    expect(w.gets.filter(g => g === "/api/state").length > before, name + ": the page did not read the state again in 6 seconds");
    await p.keyboard.type("5");
    expect(await box.inputValue() === "*.pythonhosted.org\npypi.org\n10.0.0.5" && await focusId(p) === "set-hosts", name + ": the host field keeps text and focus after the reload: " + JSON.stringify(await box.inputValue()));
    await p.click("[id='do:set-hosts']");
    await p.waitForSelector("section .error");
    expect(w.calls.includes('/api/settings/hosts {"hosts":["*.pythonhosted.org","pypi.org","10.0.0.5"]}'), name + ": the hosts were sent: " + posts());
    expect((await hosts.locator(".error").innerText()).includes('Not done: "10.0.0.5" is not a host name'), name + ": the error of the server: " + await hosts.locator(".error").innerText());
    expect(await box.inputValue() === "*.pythonhosted.org\npypi.org\n10.0.0.5", name + ": the text stays after the error");
    await hosts.screenshot({ path: `${OUT}/${name}-refused.png` });
    await box.fill("pypi.org\n\n  example.org ");
    await p.click("[id='do:set-hosts']");
    await p.waitForFunction(() => document.getElementById("set-hosts").value === "example.org\npypi.org");
    expect(w.calls.includes('/api/settings/hosts {"hosts":["pypi.org","example.org"]}'), name + ": the clean list was sent: " + posts());
    expect(await hosts.locator(".error").count() === 0, name + ": the error goes after a good save");
  });
  for (const [size,o] of sizes) for (const mode of ["available","offline","check-error","recheck","returned","new","busy","failed","download","automatic","done"]) {
    await check("updates-"+mode+"-"+size,"#settings/health",{...o,prep:x=>{
      x.check=checkResult(ago(1),true);
      if (mode==="recheck") { x.checkClearsError=true; }
      x.upgrades={can:true,automatic:mode==="automatic",checked:ago(1),
        programs:{claude:{version:mode==="new"?"2.1.358":"2.1.354",state:mode==="new"?"New":mode==="returned"?"Returned":"Works",returned:mode==="returned"?"2.1.358":undefined,check:mode==="new"?"local":undefined},codex:{version:"0.179.0",check:mode==="failed"?"usage-failed":undefined},agy:{version:"1.6.1"},grok:{version:"1.0.116"}},
        offers:["done","new","offline"].includes(mode)?{}:{claude:{version:"2.1.358",note:"Improves recovery after a network error."},groundcrew:{version:"0.2.0",fixed:"0.2.0",note:"Updates the sandbox tools."},grok:{version:"1.0.122",wait:"2027-01-02"}},
        error:mode==="offline"?"Groundcrew cannot look for updates. Check the internet connection.":mode==="check-error"?"The program list was not found on GitHub (HTTP 404).":undefined,
        busy:mode==="busy"?"Waits for 1 run":undefined};
      // One download failed, and the other program of the same update changed.
      if (mode==="download") Object.assign(x.upgrades,{last_change:ago(1),
        programs:{...x.upgrades.programs,claude:{version:"2.1.358",state:"New",check:"local"},codex:{version:"0.179.0",state:"Works",check:"download-failed",cause:"curl: (28) Connection timed out after 20001 milliseconds"}},
        offers:{codex:{version:"0.180.0",note:"Starts faster."}}});
    }},async(p,name)=>{
      await p.waitForSelector(".program-updates");
      const t=await p.locator(".program-updates").innerText();
      const want={available:"Update all",offline:"cannot look","check-error":"HTTP 404",recheck:"Last checked Dec 9 at 07:00",returned:"Try 2.1.358 again",new:"Only a task",busy:"Waits for 1 run",failed:"Failed",download:"The download failed: curl: (28) Connection timed out",automatic:"Automatic",done:"All is up to date"};
      expect(t.includes(want[mode]),name+": "+t);
      if (mode==="download") expect(t.includes("The old version stayed.") && t.includes("2.1.358") && t.includes("Update the 1 program"),name+": "+t);
      if (mode==="check-error") {
        expect(!t.toLowerCase().includes("internet"),name+": 404 must not blame internet: "+t);
        expect(t.includes("Update all") && t.includes("2.1.358"),name+": offers kept on check error: "+t);
        expect(await p.locator("#update-all").isEnabled(),name+": Update all stays clickable on check error");
      }
      expect(!(await cutBoxes(p)).length,name+": cut boxes "+(await cutBoxes(p)).join(", "));
      if (mode!=="recheck") await full(p,"page-"+name);
      if (mode==="recheck") {
        let release, arrived;
        const gotReq = new Promise(r => { arrived = r; });
        w.checkStarted = arrived;
        w.checkHold = new Promise(r => { release = r; });
        const btn=p.locator("#update-check");
        expect(await btn.innerText()==="Check again" && await btn.isEnabled(),name+": Check again ready");
        await btn.click();
        await gotReq;
        expect(await btn.isDisabled(),name+": button disables during check");
        await p.evaluate(()=>document.getElementById("update-check")?.click());
        release();
        await p.waitForSelector("text=Last checked Dec 9 at 08:00, less than 1 min ago");
        expect(w.calls.filter(c=>c.startsWith("/api/updates/check")).length===1,name+": rapid click sent only 1 check: "+posts());
        expect(!(await cutBoxes(p)).length,name+": cut boxes after recheck "+(await cutBoxes(p)).join(", "));
        await full(p,"page-"+name);
      }
      if (mode==="failed") {
        await p.locator(".program-updates section", { hasText: "Agent programs" }).locator("summary").click();
        await p.waitForSelector("text=gave no usage data");
      }
      if (mode==="available") {
        await p.click("#update-all");
        await p.waitForSelector("text=Getting Groundcrew");
        expect(w.calls.filter(c=>c.startsWith("/api/updates/")).join("")==="/api/updates/all {}", name+": only one update request");
      }
      if (mode==="automatic") {
        await p.click("#programs-automatic");
        await p.waitForSelector("#programs-automatic:not(:checked)");
        expect(!w.upgrades.automatic,name+": switch stays off");
      }
    });
  }
  // GC-9: Groundcrew automatic updates, signature refusal, rollback, and owner decision states.
  for (const [size, o] of [["1200", { width: 1200 }], ["390", { width: 390 }]]) {
    await check("gc9-auto-planned-" + size, "#settings/health", { ...o, prep: x => {
      x.version = "0.2.0";
      x.check = checkResult(ago(1), true);
      x.upgrades = {
        can: true, automatic: true, gc_automatic: false, checked: ago(0.08), gc_active_runs: 2,
        programs: { claude: { version: "2.1.358", state: "Works" }, codex: { version: "0.180.0", state: "Works" }, agy: { version: "1.6.4", state: "Works" }, grok: { version: "1.0.122", state: "Works" } },
        offers: { groundcrew: { version: "0.2.1", note: "Updates GitHub CLI, Go and 3 libraries." } },
      };
    }}, async (p, name) => {
      await p.waitForSelector("#gc-automatic");
      expect(!(await p.locator("#gc-automatic").isChecked()), name + ": Groundcrew Automatic starts off");
      expect(await p.locator("#programs-automatic").isChecked(), name + ": Agent programs Automatic stays independent");
      await p.click("#gc-automatic");
      await p.waitForSelector("#gc-automatic:checked");
      await p.waitForSelector("text=Installs by itself when nothing runs");
      expect(w.calls.includes("/api/updates/gc-automatic {}"), name + ": sent gc-automatic: " + posts());
      expect(!(await cutBoxes(p)).length, name + ": cut boxes " + (await cutBoxes(p)).join(", "));
      await full(p, "page-" + name);
    });
    await check("gc9-refused-" + size, "#settings/health", { ...o, prep: x => {
      x.version = "0.2.0";
      x.check = checkResult(ago(1), true);
      x.upgrades = {
        can: true, automatic: true, gc_automatic: true, checked: ago(0.08),
        programs: { claude: { version: "2.1.358", state: "Works" }, codex: { version: "0.180.0", state: "Works" }, agy: { version: "1.6.4", state: "Works" }, grok: { version: "1.0.122", state: "Works" } },
        offers: { groundcrew: { version: "0.2.1", note: "Updates Go." } },
        gc_refused: "0.2.1",
        gc_refused_reason: "no valid signature for release.env",
        gc_refused_log: "expected can-can/groundcrew release.yml main\nfound no valid signature for release.env",
      };
    }}, async (p, name) => {
      await p.waitForSelector("text=Refused");
      const gcSec = p.locator(".program-updates section", { hasText: "Groundcrew" }).first();
      await gcSec.locator("summary").click();
      await p.waitForSelector("text=expected can-can/groundcrew");
      expect(!(await cutBoxes(p)).length, name + ": cut boxes " + (await cutBoxes(p)).join(", "));
      await full(p, "page-" + name);
    });
  }
  await check("gc9-now-refused-1200", "#now", { width: 1200, prep: x => {
    x.version = "0.2.0";
    x.upgrades = {
      can: true, automatic: true, gc_automatic: true, checked: ago(0.08),
      programs: {}, offers: { groundcrew: { version: "0.2.1" } },
      gc_refused: "0.2.1", gc_refused_reason: "no valid signature for release.env",
    };
  }}, async (p, name) => {
    await p.waitForSelector("text=Groundcrew refused an update");
    await p.waitForSelector("text=Version 0.2.1 has no valid signature.");
    expect(!(await cutBoxes(p)).length, name + ": cut boxes " + (await cutBoxes(p)).join(", "));
    await full(p, "page-" + name);
  });
  await check("gc9-returned-1200", "#settings/health", { width: 1200, prep: x => {
    x.version = "0.2.0";
    x.check = checkResult(ago(1), true);
    x.upgrades = {
      can: true, automatic: true, gc_automatic: true, checked: ago(0.08),
      programs: { claude: { version: "2.1.358", state: "Works" }, codex: { version: "0.180.0", state: "Works" }, agy: { version: "1.6.4", state: "Works" }, grok: { version: "1.0.122", state: "Works" } },
      offers: { groundcrew: { version: "0.2.1" } },
      gc_returned: "0.2.1",
      gc_returned_reason: "1 of 3 runs did not come back.",
      gc_returned_log: "signature ok\nstart ok broker 0.2.1\nreturn ok 0.2.0, 3 of 3 are back",
    };
  }}, async (p, name) => {
    await p.waitForSelector("text=Returned");
    await p.waitForSelector("text=Try 0.2.1 again");
    expect(!(await cutBoxes(p)).length, name + ": cut boxes " + (await cutBoxes(p)).join(", "));
    await full(p, "page-" + name);
  });
  await check("gc9-decide-1200", "#settings/health", { width: 1200, prep: x => {
    x.version = "0.2.1";
    x.check = checkResult(ago(1), true);
    x.upgrades = {
      can: true, automatic: true, gc_automatic: true, checked: ago(0.08),
      programs: { claude: { version: "2.1.358", state: "Works" }, codex: { version: "0.180.0", state: "Works" }, agy: { version: "1.6.4", state: "Works" }, grok: { version: "1.0.122", state: "Works" } },
      offers: { groundcrew: { version: "0.3.0", manual_below: "0.3.0", decide_note: "This version changes the format of the data. Make a backup of the volumes first." } },
      gc_needs_decision: true,
    };
  }}, async (p, name) => {
    await p.waitForSelector("text=Needs you");
    await p.waitForSelector("text=Automatic does not install this version.");
    expect(!(await cutBoxes(p)).length, name + ": cut boxes " + (await cutBoxes(p)).join(", "));
    await full(p, "page-" + name);
  });
  // The signature check said that 0.2.1 is not newer: Automatic does not promise to install it.
  await check("gc9-held-1200", "#settings/health", { width: 1200, prep: x => {
    x.version = "0.2.0";
    x.check = checkResult(ago(1), true);
    x.upgrades = {
      can: true, automatic: true, gc_automatic: true, checked: ago(0.08), gc_held: "0.2.1",
      programs: { claude: { version: "2.1.358", state: "Works" }, codex: { version: "0.180.0", state: "Works" }, agy: { version: "1.6.4", state: "Works" }, grok: { version: "1.0.122", state: "Works" } },
      offers: { groundcrew: { version: "0.2.1", note: "Updates Go." } },
    };
  }}, async (p, name) => {
    await p.waitForSelector("text=Installs only when you ask.");
    expect(!(await p.locator("text=Installs by itself").count()) && !(await p.locator("text=Planned").count()), name + ": no promise to install by itself");
    expect(await p.locator("text=Update Groundcrew").count() === 1, name + ": the owner can start it");
    expect(!(await cutBoxes(p)).length, name + ": cut boxes " + (await cutBoxes(p)).join(", "));
    await full(p, "page-" + name);
  });
  await check("gc9-now-decide-1200", "#now", { width: 1200, prep: x => {
    x.version = "0.2.1";
    x.upgrades = {
      can: true, automatic: true, gc_automatic: true, checked: ago(0.08),
      programs: {},
      offers: { groundcrew: { version: "0.3.0", manual_below: "0.3.0", decide_note: "Make a backup of the volumes first." } },
      gc_needs_decision: true,
    };
  }}, async (p, name) => {
    await p.waitForSelector("text=Groundcrew 0.3.0 needs your decision");
    expect(!(await cutBoxes(p)).length, name + ": cut boxes " + (await cutBoxes(p)).join(", "));
    await full(p, "page-" + name);
  });
  await check("settings-versions", "#settings/health", {}, async (p, name) => {
    const s = sec(p, "The services of the foundation");
    await s.waitFor();
    const v = await s.innerText();
    for (const want of ["Broker", "Version abc1234", "OpenSandbox", "Version 0.9.2", "Works", "OpenConnector", "HTTP 503", "No answer"]) expect(v.includes(want), name + ": the versions have no '" + want + "': " + v);
    expect(await s.locator(".tag.bad").count() === 1, name + ": one version with an error");
    const n = w.gets.filter(g => g === "/api/settings").length;
    await p.click("[id='do:versions']");
    await p.waitForTimeout(300);
    expect(w.gets.filter(g => g === "/api/settings").length === n + 1, name + ": Check reads the settings again");
    await p.waitForTimeout(5500);
    expect(w.gets.filter(g => g === "/api/settings").length === n + 1, name + ": the settings are not read again and again");
  });
  await check("settings-no-answer", "#settings/hosts", { prep: x => { x.settingsDown = true; } }, async (p, name) => {
    await p.waitForSelector("text=The broker cannot read the settings: the settings file is not readable");
    w.settingsDown = false;
    await p.click("text=Try again");
    await p.waitForSelector("text=Allowed hosts");
  });
  // A program that the install could not get is no fault of the sandbox.
  await check("settings-program-missing", "#settings/health", { prep: x => { x.check = checkResult(ago(5), true); x.check.programs.splice(3, 1); x.check.missing = ["grok"]; } }, async (p, name) => {
    const s = sec(p, "Each program starts in a sandbox");
    await s.waitFor();
    const t = await s.innerText();
    expect(t.includes("Not in the sandbox: the install could not get it") && await s.locator(".row").count() === 4 && await s.locator(".tag.bad").count() === 0, name + ": " + t);
  });
  await check("signins-program-missing", "#access", { prep: x => { x.logins = { claude: { state: "missing", missing: true, can_sign_in: false } }; x.onb.prefix = "groundcrew"; } }, async (p, name) => {
    await p.waitForSelector("text=The install could not get this program. On the Docker host, run: groundcrew update");
    expect(await p.locator("#login-claude").count() === 0, name + ": no button for a program that is not there");
  });
  await check("settings-daily-check", "#settings/health", {}, async (p, name) => {
    const s = sec(p, "Each program starts in a sandbox"), go = p.locator("[id='do:check']"), gets = () => w.gets.filter(g => g === "/api/settings").length;
    await s.waitFor();
    const t = await s.innerText();
    for (const want of ["Daily check", "Last check Dec 9 at 03:00, 5 h ago", "Claude", "Version 2.1.4 (Claude Code)", "Codex", "Version codex-cli 0.98.0", "Antigravity", "Agy: command not found", "Failed", "Grok", "The program starts"]) expect(t.includes(want), name + ": no text '" + want + "' in: " + t);
    expect(await s.locator(".row").count() === 4 && await s.locator(".tag.bad").count() === 1 && await s.locator(".tag.run").count() === 3, name + ": one line for each program, one of them bad");
    expect(await go.innerText() === "Check now" && await go.isEnabled(), name + ": the button Check now");
    await s.screenshot({ path: `${OUT}/${name}.png` });
    const before = gets();
    await go.click();
    await p.waitForFunction(() => document.getElementById("do:check").textContent === "Checks");
    expect(w.calls.includes("/api/settings/check {}"), name + ": Check now was sent: " + posts());
    expect(await go.isDisabled() && (await s.innerText()).includes("A check runs now"), name + ": the button waits while the check runs");
    await p.waitForFunction(() => document.body.textContent.includes("Last check Dec 9 at 08:00"), null, { timeout: 15000 });
    expect(await s.locator(".tag.bad").count() === 0 && (await s.innerText()).includes("Version 1.20.6"), name + ": the new result shows: " + await s.innerText());
    expect(await go.innerText() === "Check now" && await go.isEnabled(), name + ": the button is ready again after the check");
    const after = gets();
    expect(after - before >= 4, name + ": the page read the settings until the check ended: " + (after - before));
    await p.waitForTimeout(4500);
    expect(gets() === after, name + ": the page reads the settings again after the check ended");
  });
  await check("settings-daily-check-error", "#settings/health", { width: 390, scheme: "dark", prep: x => { x.check = { at: ago(1), running: false, error: "no sandbox started", programs: [] }; } }, async (p, name) => {
    const s = sec(p, "Each program starts in a sandbox");
    await s.waitFor();
    expect((await s.innerText()).includes("The last check did not run: no sandbox started"), name + ": the error of the check: " + await s.innerText());
    await s.screenshot({ path: `${OUT}/${name}.png` });
  });
  await check("settings-daily-check-none", "#settings/health", { prep: x => { x.check = { at: "0001-01-01T00:00:00Z", running: false, programs: [] }; } }, async (p, name) => {
    const s = sec(p, "Each program starts in a sandbox");
    await s.waitFor();
    expect((await s.innerText()).includes("No check yet") && (await s.innerText()).includes("No result yet."), name + ": no check yet: " + await s.innerText());
  });
  await check("settings-daily-check-off", "#settings/health", { prep: x => { x.check = null; } }, async (p, name) => {
    await p.waitForSelector("text=The services of the foundation");
    expect(await p.locator("section", { hasText: "Daily check" }).count() === 0, name + ": no section when the answer has no program_check");
  });
  // -- Settings: the tool skills --
  const skills = p => p.locator("section", { hasText: "Tool skills" });
  for (const [size, o] of [["1200-light", { width: 1200 }], ["1200-dark", { width: 1200, scheme: "dark" }], ["400-light", { width: 400 }], ["400-dark", { width: 400, scheme: "dark" }]]) await check("settings-skills-" + size, "#settings/skills", o, async (p, name) => {
    const s = skills(p);
    await s.waitFor();
    const t = await s.innerText();
    for (const want of ["An agent gets the skills of the tools that are on for it. The broker puts them in the sandbox when a run starts. Your own skills stay as they are.",
      "All agents", "Leo, App", "Zoe, Website", "8f1c2a9e-4b7d-4c31-9a55-0d6e2f8b41c7", "No agent can send macOS jobs.", "There is no Linux machine that joined.", "Audio has no key.", "Mobbin is not signed in.", "Download the skills",
      "For another platform: put these folders into the skills folder of your agent.", "No download yet."]) expect(t.includes(want), name + ": no text '" + want + "' in: " + t);
    expect((await s.locator("th").allTextContents()).join() === "Skill,Agents,State", name + ": the columns: " + await s.locator("th").allTextContents());
    expect((await s.locator("tbody tr td:first-child").allInnerTexts()).join() === "usage,web-fetch,connector,macos-run,linux-run,audio,mobbin", name + ": the seven rows");
    expect(await s.locator("tbody .tag.run").count() === 3 && (await s.locator("tbody tr", { hasText: "mobbin" }).innerText()).includes("Off"), name + ": the states");
    const link = s.locator("a", { hasText: "Download the skills" });
    expect(await link.getAttribute("href") === "api/skills.zip" && await link.getAttribute("download") !== null, name + ": the download link");
    const cut = await s.evaluate(e => [...e.querySelectorAll("*")].filter(x => x.getClientRects().length && (x.getBoundingClientRect().right > e.getBoundingClientRect().right + 1 || x.scrollWidth > x.clientWidth + 1 && getComputedStyle(x).display !== "inline")).map(x => x.tagName + "." + x.className));
    expect(!cut.length, name + ": cut: " + cut.join());
    await s.screenshot({ path: `${OUT}/${name}.png` });
    await full(p, "page-" + name);
  });
  const twelve = Array.from({ length: 12 }, (x, i) => "5a7d0c1e-9b24-4f6a-8c3d-0000000000" + String(i + 1).padStart(2, "0"));
  for (const [size, o] of [["1200-light", { width: 1200 }], ["400-dark", { width: 400, scheme: "dark" }]]) await check("settings-skills-12-agents-" + size, "#settings/skills", { ...o, prep: x => { x.manyAgents = twelve; } }, async (p, name) => {
    const s = skills(p);
    await s.waitFor();
    const row = s.locator("tbody tr", { hasText: "web-fetch" }), list = row.locator("details");
    await row.waitFor(); // the section is there before its rows
    expect(await list.count() === 1 && !(await list.evaluate(d => d.open)) && (await row.innerText()).includes("12 agents"), name + ": the long list of agents is closed at first: " + await row.innerText());
    expect(await s.locator("details").count() === 1, name + ": a list of 3 agents is open");
    await s.screenshot({ path: `${OUT}/${name}.png` });
    await list.locator("summary").click();
    await reload(p);
    const t = await list.innerText();
    expect(await list.evaluate(d => d.open) && twelve.every(a => t.includes(a)), name + ": the open list stays open after a draw: " + t);
    await s.screenshot({ path: `${OUT}/${name}-open.png` });
  });
  await check("settings-skills-download", "#settings/skills", {}, async (p, name) => {
    await skills(p).waitFor();
    const [download] = await Promise.all([p.waitForEvent("download"), p.click("text=Download the skills")]);
    expect(download.suggestedFilename() === "groundcrew-skills.zip", name + ": the file name: " + download.suggestedFilename());
    await p.waitForFunction(() => document.body.textContent.includes("Last download: Dec 9 at 08:00"));
    expect(!(await skills(p).innerText()).includes("No download yet."), name + ": the time of the download shows");
    await skills(p).screenshot({ path: `${OUT}/${name}.png` });
  });
  await check("settings-skills-error", "#settings/skills", { prep: x => { x.skillsDown = 502; } }, async (p, name) => {
    await p.waitForSelector("text=The broker cannot read the tool skills: the skills are not readable");
    w.skillsDown = 0;
    await p.click("[id='do:skills']");
    await p.waitForSelector("text=Download the skills");
  });
  await check("settings-skills-off", "#settings/skills", { prep: x => { x.skillsDown = 404; } }, async (p, name) => {
    await p.waitForSelector("text=This broker has no tool skills.");
    expect(await p.locator("table.skills, #skills-zip").count() === 0, name + ": no table when the broker has no tool skills");
  });

  const bshot = (name, o, want) => check(name, "#settings/health", o, async p => {
    const s = sec(p, "Machines, backups and the health check");
    const t = await s.innerText();
    for (const x of want) expect(t.includes(x), name + ": no text '" + x + "' in: " + t);
    await s.screenshot({ path: `${OUT}/${name}.png` });
  });
  await bshot("backup-good-computer-light", {}, ["Last backup", "24 min ago, 61.2 MB", "OK", "Restore test", "6 h ago", "Passed"]);
  await bshot("backup-good-phone-dark", { width: 390, scheme: "dark" }, ["Passed"]);
  await bshot("backup-late-computer-light", { variant: "backup-late" }, ["Failed 3 h ago: pg_dump", "Late", "It must run each night."]);
  await bshot("backup-late-phone-light", { variant: "backup-late", width: 390 }, ["Failed"]);
  await bshot("backup-none-computer-dark", { variant: "backup-none", scheme: "dark" }, ["No backup status. Is the backup container running?", "No result yet. Run scripts/doctor.sh on this Mac."]);
  await bshot("health-good-computer-light", {}, ["Health", "Mac mac-1", "Connected", "Images, services, backups, daemon, setup files, execd source: no problem, 12 min ago", "OK"]);
  await bshot("health-problems-computer-light", { variant: "backup-late" }, ["2 problems", "image missing: groundcrew-sandbox:0.1.0; backup: the status file is old"]);
  await bshot("health-mac-off-phone-dark", { variant: "mac-off", width: 390, scheme: "dark" }, ["Not connected", "Late", "This result is old: the check must run each hour (scripts/doctor-timer.sh)."]);
  await check("settings-log", "#settings/log", {}, async p => expect((await sec(p, "Newest first").innerText()).includes("run run-1 started for DEMO-12"), "settings: the log"));

  await multica.checks({ world: () => w, check, expect, reload, full, focusId, flat, setupTab, onb, cutBoxes, OUT });
  await mac.checks({ world: () => w, b, check, expect, reload, holdRead, full, focusId, focusSet, setupTab, onb, cutBoxes, need, flat, job, PORT, OUT });
  await taskPages.checks({ world: () => w, check, expect, reload, full, focusId, flat, currentPlace, job, issue, task, running, OUT });
  await tools.checks({ world: () => w, check, expect, reload, full, focusId, flat, sizes, sec, goTo, posts, BASE, OUT });
  await own.checks({ world: () => w, check, expect, reload, full, flat, sizes, sec, goTo, OUT });
  await code.checks({ world: () => w, check, expect, reload, full, focusId, flat, sizes, posts, OUT });
  await cards.checks({ world: () => w, check, expect, reload, full, focusId, flat, setupTab, onb, cutBoxes, OUT });
  await onboardingScreens.checks({ world: () => w, check, expect, reload, focusId, focusSet, flat, posts, onb, firstRun, mac, multica, OUT });
  await lockScreens.checks({ world: () => w, check, expect, full, flat, cutBoxes, OUT });
  // -- Sandboxes of tasks: the task service (with and without the task in the list) and Multica --
  const taskSandboxes = x => {
    x.tasks = [running({ task: "77aa00bb11cc", prompt: "Make the <b>export</b> faster.\nThen run all tests of the app and open a pull request with the result." }), task({ lines: twelveLines })];
  };
  for (const [size, o] of [["1200", { width: 1200 }], ["400", { width: 400, scheme: "dark" }]]) await check("runs-task-sandboxes-" + size, "#tasks", { ...o, variant: "task-sandboxes", prep: taskSandboxes }, async (p, name) => {
    const s = p.locator("#page"), texts = l => l.evaluateAll(a => a.map(e => [...e.children].map(c => c.textContent).join(" | ")));
    const lines = await texts(s.locator(".tasklist .line .grow"));
    const want = ["Make the <b>export</b> faster. Then run all tests of the app and open a pull req… | Claude Code, Task 77aa00bb11cc, Runs", "Fix the failing test and open a pull request | Claude Code, Task 3f9a1c22, Done, 12 min ago"];
    expect(JSON.stringify(lines) === JSON.stringify(want) && await s.locator(".tasklist b").count() === 0, name + ": the tasks, and the instruction is text: " + JSON.stringify(lines));
    const link = s.locator("a[href='#tasks/3f9a1c22']");
    await link.focus();
    await reload(p);
    expect(await p.evaluate(() => document.activeElement.getAttribute("href")) === "#tasks/3f9a1c22", name + ": the link keeps the focus at a new read");
    await p.keyboard.press("Enter");
    await p.waitForSelector("#task-log");
    // The task has its own sandbox. The page Settings has those of no task in the list.
    expect((await flat(p.locator(".side"))).includes("Sandboxes 1 Claude Code Idle"), name + ": the sandbox of the task: " + await flat(p.locator(".side")));
    await p.screenshot({ path: `${OUT}/${name}.png`, fullPage: true });
    await goTo(p, "#settings/health");
    const others = await texts(p.locator("#other-sandboxes .row > div:first-child"));
    expect(JSON.stringify(others) === JSON.stringify(["Task 0ld0ld0ld0ld | ", "Task | demo, Helper"]), name + ": the other sandboxes: " + JSON.stringify(others));
  });

  await b.close(); srv.close();
  console.log(fails.all.length ? fails.all.length + " FAILURES" : "PART " + (PART + 1) + " PASS");
  process.exit(fails.all.length ? 1 : 0);
}

if (process.env.PORTAL_URL) real(process.env.PORTAL_URL.replace(/\/$/, "")).catch(e => { console.log("FAIL " + e.stack); process.exit(1); });
else if (process.env.PART) srv.listen(local ? 0 : 8099 + PART, () => sample().catch(e => { console.log("FAIL " + e.stack); process.exit(1); }));
else Promise.all(Array.from({ length: PARTS }, (x, i) => new Promise(done => {
  require("child_process").spawn(process.execPath, [__filename], { env: { ...process.env, PART: String(i), PARTS: String(PARTS) }, stdio: "inherit" }).on("exit", done);
}))).then(codes => {
  const bad = codes.filter(c => c !== 0).length;
  console.log(bad ? bad + " OF " + PARTS + " PARTS HAVE FAILURES" : "ALL PASS");
  process.exit(bad ? 1 : 0);
});
