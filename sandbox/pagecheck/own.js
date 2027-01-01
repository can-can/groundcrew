// The checks of the own agents (the coding agents on the computer of the owner): the page
// that permits a new one, the lists on the pages Tools and Machines, and the page of a task.
// run.js starts them.
const now = new Date("2026-12-09T08:00:00Z");
const ago = h => new Date(now - h * 3600e3).toISOString();
const later = h => new Date(+now + h * 3600e3).toISOString();

// ---- The sample data ----
const ID = "0a1b2c3d4e5f", TASK = "5e6f7a8b9c0d1e2f3a4b5c6d";
const agent = (more = {}) => ({ id: ID, name: "Claude Code", created: ago(50), last_use: ago(0.1), macos: true, linux: false, artifacts: true, ...more });
const request = (more = {}) => ({ code: "K7M 4QX", name: "Claude Code", expires: later(0.05), ...more });
const label = { kind: "task", platform: "own", workspace: "Your own agents", workspace_id: "own", issue: "demo/app fix-login", issue_id: TASK, agent: "Claude Code" };
const job = (id, state, more) => ({ id, state, repo: "demo/app", cmd: "test plan tests/plan.yml", dir: "/results/" + id, queued: ago(1), timeout_s: 1800, label, ...more });
const jobs = () => [job("own-2", "passed", { started: ago(0.5), ended: ago(0.3), exit_code: 0 }), job("own-1", "failed", { started: ago(0.9), ended: ago(0.8), exit_code: 1 })];
const artifact = { id: "art_own", title: "The sign-in works again", type: "page", url: "/a/art_own", changed: ago(0.2), waiting: 1, working: false, label };
const has = (w, id) => w.services.filter(s => s.access.agents.some(a => a.platform === "own" && a.agent === id)).map(s => s.service);

// group is the group of the own agents in the answer of GET /api/agents.
const group = w => ({ platform: "own", title: "Your own agents", scope: "own", name: "Your own agents", whole: false, agents: w.own.agents.map(a => ({ agent: a.id, name: a.name, ref: "own/" + a.id, skills: [] })) });

// api answers as the broker does.
function api(w, p, json, fail) {
  if (w.noOwn) return fail(404, "no such path");
  const own = w.own || (w.own = { requests: [], agents: [] });
  if (p === "/api/own-agents") return { body: { requests: own.requests, agents: own.agents.map(a => ({ ...a, services: has(w, a.id) })), macs: own.macs ?? 2, linux_machines: own.linux ?? 1, artifacts_on: w.artifactsOn !== false } };
  if (p === "/api/own-agents/allow" || p === "/api/own-agents/refuse") {
    const b = json(), r = own.requests.find(x => x.code === b.code);
    if (!r) return fail(404, "No agent waits with this code. A code is good for 5 minutes. Ask the agent to connect again.");
    own.requests = own.requests.filter(x => x !== r);
    if (p.endsWith("refuse")) return {};
    own.agents.unshift(agent({ id: "ffee00112233", name: r.name, macos: b.macos, linux: b.linux, artifacts: b.artifacts }));
    for (const s of b.services) w.services.find(x => x.service === s).access.agents.push({ platform: "own", scope: "own", agent: "ffee00112233" });
    return {};
  }
  const [, id, what] = p.match(/^\/api\/own-agents\/([0-9a-f]+)\/(rights|remove)$/) || [], a = own.agents.find(x => x.id === id);
  if (!a) return fail(404, "This agent is not in the list. Its access ended already.");
  if (what === "remove") own.agents = own.agents.filter(x => x !== a);
  else if (own.fault) return fail(500, own.fault);
  else Object.assign(a, json());
  return {};
}
// task is the answer for the page of a task of an own agent.
const task = () => ({ body: { label, runs: [], jobs: jobs() } });

// ---- The checks ----
async function checks({ world, check, expect, reload, full, flat, sizes, sec, goTo, OUT }) {
  const sent = end => world().calls.filter(c => c.startsWith("/api/own-agents/" + end + " ")).map(c => JSON.parse(c.slice(c.indexOf("{"))));
  const waits = (...more) => x => { x.own = { requests: [request(), ...more], agents: [] }; };
  const connected = (...list) => x => { x.own = { requests: [], agents: list.length ? list : [agent()] }; x.services.find(s => s.service === "linear").access.agents.push({ platform: "own", scope: "own", agent: ID }); };

  // -- The page that permits an agent --
  for (const [size, o] of sizes) await check("own-connect-" + size, "#connect", { ...o, prep: waits() }, async (p, name) => {
    await p.waitForSelector(".grant[data-grant='service:linear']");
    expect(await p.innerText("h1") === "Claude Code wants to use Groundcrew" && await p.innerText("#own-code") === "K7M 4QX", name + ": the agent and its code");
    expect(await p.locator(".grant input:checked").count() === 0, name + ": nothing is selected at the start");
    await full(p, name);
  });
  await check("own-connect-allow", "#connect", { prep: waits() }, async (p, name) => {
    await p.waitForSelector(".grant[data-grant='service:linear']");
    const rows = await p.locator(".grant").evaluateAll(l => l.map(e => e.innerText.replace(/\s+/g, " ").trim()));
    for (const want of ["Linear Read and sort issues read and write", "macOS jobs Build and test on your Macs 2 Macs", "Linux jobs Work that needs Docker 1 machine", "Artifacts Make pages for you"]) expect(rows.some(r => r.endsWith(want)), name + ": no row '" + want + "' in " + rows.join(" | "));
    expect(!rows.some(r => r.includes("Notion") || r.includes("Hacker News")), name + ": only the connected services with an account: " + rows.join(" | "));
    for (const id of ["service:linear", "macos", "artifacts"]) await p.click(`.grant[data-grant='${id}']`);
    await reload(p);
    expect(await p.locator(".grant input:checked").count() === 3, name + ": the selection stays at a new read");
    await p.screenshot({ path: `${OUT}/${name}-selected.png`, fullPage: true });
    await p.click("text=Allow");
    await p.waitForSelector("#own-decided");
    expect(JSON.stringify(sent("allow")) === JSON.stringify([{ code: "K7M 4QX", macos: true, linux: false, artifacts: true, services: ["linear"] }]), name + ": the request: " + JSON.stringify(sent("allow")));
    expect((await p.innerText("#own-decided")).includes("Claude Code is connected"), name + ": the page tells the result");
    await p.click("#own-decided a[href='#tools']");
    await p.waitForSelector("[data-own=ffee00112233]");
    expect((await p.innerText("[data-own=ffee00112233]")).includes("Linear"), name + ": the agent is on the page Tools, with its service");
  });
  await check("own-connect-nothing", "#connect", { prep: waits() }, async (p, name) => {
    await p.waitForSelector("#own-code");
    await p.click("text=Allow");
    await p.waitForSelector("#own-decided");
    expect(JSON.stringify(sent("allow")) === JSON.stringify([{ code: "K7M 4QX", macos: false, linux: false, artifacts: false, services: [] }]), name + ": Allow gives nothing that is not selected: " + JSON.stringify(sent("allow")));
  });
  await check("own-connect-refuse", "#connect", { prep: waits() }, async (p, name) => {
    await p.waitForSelector("#own-code");
    await p.click("text=Refuse");
    await p.waitForSelector("#own-decided");
    expect((await p.innerText("#own-decided")).includes("Claude Code is not connected") && sent("refuse").length === 1 && !sent("allow").length, name + ": refused");
  });
  await check("own-connect-two-agents", "#connect", { prep: waits(request({ code: "P2R 8TW", name: "<b>Codex</b>" })) }, async (p, name) => {
    await p.waitForSelector("text=P2R 8TW");
    expect(await p.innerText("h1") === "Connect an agent" && (await flat(p.locator("#page"))).includes("<b>Codex</b> wants to use Groundcrew"), name + ": each agent has its name, and the name is text");
    await p.locator("section", { hasText: "P2R 8TW" }).locator("button", { hasText: "Refuse" }).click();
    await p.waitForSelector("text=P2R 8TW", { state: "detached" });
    expect(sent("refuse")[0].code === "P2R 8TW" && await p.innerText("#own-code") === "K7M 4QX", name + ": the other request stays");
  });
  await check("own-connect-late", "#connect", { prep: waits() }, async (p, name) => {
    await p.waitForSelector("#own-code");
    world().own.requests = [];
    await p.click("text=Allow");
    await p.waitForSelector("text=No agent waits for you");
    expect(!await p.locator("#own-decided").count(), name + ": a code that ended connects nobody");
  });
  await check("own-connect-nobody", "#connect", {}, async (p, name) => { await p.waitForSelector("text=No agent waits for you"); await full(p, name); });
  // An installation with no connector, no machine and no artifacts.
  await check("own-connect-empty-installation", "#connect", { prep: x => { waits()(x); Object.assign(x.own, { macs: 0, linux: 0 }); x.noConnectors = true; x.artifactsOn = false; } }, async (p, name) => {
    await p.waitForSelector("#own-code");
    const t = await flat(p.locator(".grants"));
    for (const want of ["no Mac now", "no machine now", "off"]) expect(t.includes(want), name + ": no '" + want + "' in " + t);
    expect(await p.locator(".grant[data-grant=artifacts] input").isDisabled() && !world().gets.some(g => g.startsWith("/api/connectors")), name + ": a thing that is not there");
  });

  // -- The lists --
  for (const [size, o] of sizes) await check("own-tools-" + size, "#tools", { ...o, prep: connected() }, async (p, name) => { await p.waitForSelector(".row.own"); await full(p, name); });
  await check("own-tools", "#tools", { prep: connected(agent(), agent({ id: "1c2d", name: "Codex", artifacts: false })) }, async (p, name) => {
    await p.waitForSelector(".row.own");
    const row = p.locator(`[data-own='${ID}']`);
    expect((await row.innerText()).includes("Linear") && (await row.innerText()).includes("Last use: 6 min ago"), name + ": the row: " + await row.innerText());
    expect((await p.innerText(".tool[data-tool=linear] .users")).includes("Claude Code, own agent"), name + ": who can use Linear");
    await row.locator("[role=switch]").click();
    await p.waitForFunction(id => document.querySelector(`[id='own:${id}:artifacts']`).getAttribute("aria-checked") === "false", ID);
    expect(JSON.stringify(sent(ID + "/rights")) === JSON.stringify([{ macos: true, linux: false, artifacts: false }]), name + ": the other rights stay: " + JSON.stringify(sent(ID + "/rights")));
    // Remove access asks first.
    await row.locator("button", { hasText: "Remove access" }).click();
    expect((await row.innerText()).includes("Its next request fails. A job that runs now continues."), name + ": the question");
    await p.screenshot({ path: `${OUT}/${name}-remove.png`, fullPage: true });
    await p.click("#sure");
    await p.waitForSelector(`[data-own='${ID}']`, { state: "detached" });
    expect(await p.locator(".row.own").count() === 1, name + ": the other agent stays");
  });
  await check("own-fault", "#machines", { gives500: true, prep: x => { connected()(x); x.own.fault = "the disk is full"; } }, async (p, name) => {
    await p.waitForSelector(".row.own");
    await p.click(`[id='own:${ID}:linux']`);
    await p.waitForSelector("text=Not done: the disk is full");
    expect(await p.getAttribute(`[id='own:${ID}:linux']`, "aria-checked") === "false", name + ": a change that was not saved does not show");
  });
  for (const [size, o] of sizes) await check("own-machines-" + size, "#machines", { ...o, prep: connected() }, async (p, name) => { await p.waitForSelector(".row.own"); await full(p, name); });
  await check("own-machines", "#machines", { prep: connected() }, async (p, name) => {
    await p.waitForSelector(".row.own");
    await p.click(`[id='own:${ID}:linux']`);
    await p.waitForFunction(id => document.querySelector(`[id='own:${id}:linux']`).getAttribute("aria-checked") === "true", ID);
    expect(JSON.stringify(sent(ID + "/rights")) === JSON.stringify([{ macos: true, linux: true, artifacts: true }]), name + ": the request: " + JSON.stringify(sent(ID + "/rights")));
  });
  await check("own-none", "#tools", {}, async (p, name) => {
    await p.waitForSelector("text=Other tools for agents");
    expect(!(await p.innerText("#page")).includes("Your own agents"), name + ": no list with no own agent");
  });
  await check("own-old-broker", "#connect", { prep: x => { x.noOwn = true; } }, async p => { await p.waitForSelector("text=This Groundcrew cannot connect agents"); });

  // -- One service and one agent --
  await check("own-service", "#tools/hackernews", { prep: connected() }, async (p, name) => {
    await p.waitForSelector("text=You select each of your own agents");
    const pill = p.locator("button[aria-label='Claude Code, Your own agents']");
    expect(await pill.getAttribute("aria-pressed") === "false", name + ": all agents has no own agents");
    await pill.click();
    await p.waitForFunction(() => document.querySelector("button[aria-label='Claude Code, Your own agents']").getAttribute("aria-pressed") === "true");
    const access = world().services.find(s => s.service === "hackernews").access;
    expect(access.all && access.agents.length === 1 && access.agents[0].agent === ID, name + ": the list: " + JSON.stringify(access));
    await full(p, name);
  });
  await check("own-agent", "#agents/own/own/" + ID, { prep: connected() }, async (p, name) => {
    await p.waitForSelector("[data-tool=linear]");
    const t = await flat(p.locator("#page"));
    for (const want of ["Claude Code", "Jobs and artifacts", "macOS jobs", "An agent on your computer can use a service only after you turn it on here."]) expect(t.includes(want), name + ": no '" + want + "' in " + t);
    expect(!t.includes("Skills of its tools"), name + ": no skills of a sandbox");
    await full(p, name);
  });

  // -- Its task --
  for (const [size, o] of sizes) await check("own-task-" + size, "#tasks/own/own/" + TASK, { ...o, prep: x => { connected()(x); x.artifacts = [artifact]; } }, async (p, name) => {
    await p.waitForSelector("[data-artifact=art_own]");
    const t = await flat(p.locator(".detail"));
    for (const want of ["demo/app fix-login", "Claude Code", "The conversation stays in the program on your computer.", "Your comments do not start its agent", "Jobs 2"]) expect(t.includes(want), name + ": no '" + want + "' in " + t);
    for (const no of ["Sandboxes", "Transcript", "Issue in", "undefined"]) expect(!t.includes(no), name + ": '" + no + "' is not for a task with no sandbox: " + t);
    await full(p, name);
  });
  await check("own-task-row", "#tasks", { prep: x => { connected()(x); x.artifacts = [artifact]; } }, async (p, name) => {
    const link = p.locator(`a[href='#tasks/own/own/${TASK}']`);
    await link.first().waitFor();
    expect(await link.count() === 1, name + ": one row for the task");
    await goTo(p, "#tasks/own/own/" + TASK);
    await sec(p, "Conversation").waitFor();
  });
}
module.exports = { api, checks, group, task };
