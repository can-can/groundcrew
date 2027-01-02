// The checks of the tools: the pages Connected, All services, Agents and Calls, the page of
// one service, who can use it, and the form for an MCP server. run.js starts them.
const now = new Date("2026-12-09T08:00:00Z");
const ago = h => new Date(now - h * 3600e3).toISOString();

// ---- The sample data ----
const APP = "ws-app";
const all = () => ({ all: true, scopes: [], agents: [] });
const some = (scopes = [], agents = []) => ({ all: false, scopes: scopes.map(scope => ({ platform: "multica", scope })), agents: agents.map(([scope, agent]) => ({ platform: "multica", scope, agent })) });
// The agents that the broker knows (GET /api/agents).
const agentsData = w => {
  const group = (platform, title, scope, name, list) => ({ platform, title, scope, name, whole: true, agents: list.map(([agent, n, skills]) => ({ agent, name: n, ref: agent, old: platform === "local" ? undefined : n.toLowerCase(), skills })) });
  const few = ["usage", "web-fetch", "connector"];
  const spaces = [group("multica", "Multica", "ws-app", "App", [["app-ivy", "Ivy", few], ["app-leo", "Leo", [...few, "macos-run"]], ["app-otto", "Otto", few]]), group("multica", "Multica", "ws-website", "Website", [["web-leo", "Leo", few], ["web-zoe", "Zoe", [...few, "artifacts"]]])];
  return { groups: [...(w.platformAway ? [] : spaces), group("local", "This computer", "local", "This computer", [["claude", "Claude Code", few], ["codex", "Codex", few]]), ...(w.own?.agents.length ? [require("./own.js").group(w)] : [])], away: w.platformAway ? ["Multica"] : [] };
};

const callback = "http://localhost:3210/oauth/callback";
const services = () => [
  { service: "hackernews", name: "Hacker News", categories: ["Social"], auth_types: ["no_auth"], actions: 14, connected: true, account: "Hacker News Public", way: "ready", level: "read", access: all(),
    homepage: "https://news.ycombinator.com", auth: [{ type: "no_auth" }] },
  { service: "linear", name: "Linear", categories: ["Productivity", "Developer Tools"], auth_types: ["api_key"], actions: 34, connected: true, account: "Sample Owner", way: "key", level: "write", access: some([APP], [["ws-website", "web-zoe"]]),
    homepage: "https://linear.app", auth: [{ type: "api_key", label: "API key", placeholder: "lin_api_...", description: "Linear personal API key from the settings of your account." }] },
  { service: "notion", name: "Notion", categories: ["Productivity"], auth_types: ["api_key"], actions: 21, connected: false, way: "key", level: "read", access: some(),
    homepage: "https://www.notion.so", auth: [{ type: "api_key", label: "Integration token", placeholder: "ntn_...", description: "Token of an internal Notion integration." }] },
  { service: "samplecrm", name: "Sample CRM", categories: ["Sales"], auth_types: ["custom_credential"], actions: 12, connected: false, way: "key", level: "read", access: some(),
    homepage: "https://crm.example.com", auth: [{ type: "custom_credential", label: "Service account", description: "Sign in with a service account of Sample CRM. The account gets read access to the data that you select.", fields: [
      { key: "accountId", label: "Account ID", inputType: "text", required: true, secret: false, placeholder: "1234567", description: "The number on the settings page of the account." },
      { key: "privateKey", label: "Private key", inputType: "textarea", required: true, secret: true, placeholder: "-----BEGIN PRIVATE KEY-----", description: "The full text of the key file." },
      { key: "region", label: "Region", inputType: "text", required: false, secret: false, placeholder: "eu" },
      { key: "webhookSecret", label: "Webhook secret", inputType: "password", required: false, secret: true }] }] },
  { service: "googlecalendar", name: "Google Calendar", categories: ["Productivity"], auth_types: ["oauth2"], actions: 1, connected: false, way: "oauth_app", level: "read", access: some(),
    homepage: "https://calendar.google.com", auth: [{ type: "oauth2" }], oauth: { configured: false, redirect_uri: callback, missing: ["clientId", "clientSecret"], scopes: ["calendar.readonly"] } },
  { service: "sampledesk", name: "Sample Desk", categories: ["Support"], auth_types: ["oauth2"], actions: 9, connected: false, way: "oauth_app", level: "read", access: some(),
    homepage: "https://desk.example.com", auth: [{ type: "oauth2" }], oauth: { configured: false, redirect_uri: callback, missing: ["clientId", "subdomain"], scopes: ["tickets:read"], needs_secret: false,
      fields: [{ key: "subdomain", label: "Subdomain", inputType: "text", required: true, secret: false, placeholder: "acme", description: "The first part of the address of your help desk." },
        { key: "signingKey", label: "Signing key", inputType: "password", required: false, secret: true }],
      setup: { docsUrl: "https://desk.example.com/developers", steps: ["Make an app of the type public client.", "Turn on the permission to read tickets."] } } },
  { service: "slack", name: "Slack", categories: ["Communication"], auth_types: ["oauth2"], actions: 40, connected: false, way: "oauth_app", level: "read", access: some(),
    homepage: "https://slack.com", auth: [{ type: "oauth2" }], oauth: { configured: true, client_id: "1234.5678", redirect_uri: callback, missing: [], scopes: ["channels:read"] } },
  { service: "gmail", name: "Gmail", categories: ["Communication"], auth_types: ["oauth2"], actions: 25, connected: true, account: "owner@example.com", way: "oauth_app", level: "read", access: some([], [["ws-app", "app-leo"]]),
    homepage: "https://mail.google.com", auth: [{ type: "oauth2" }], oauth: { configured: true, client_id: "abc.apps.example", redirect_uri: callback, missing: [], scopes: ["gmail.readonly"] } },
  // An MCP server that the owner added.
  { service: "samplenotes", name: "Sample Notes", categories: [], auth_types: ["custom_credential"], actions: 6, connected: true, way: "key", level: "read", access: some(),
    auth: [{ type: "custom_credential", fields: [{ key: "X-Api-Key", label: "X-Api-Key", inputType: "password", required: true, secret: true }] }],
    mcp: { url: "https://notes.example.com/mcp", auth: "key", header: "X-Api-Key", read_at: ago(26), fault: false } },
];
const actionList = s => [["list_items", "List the items of the account.", "read"], ["get_item", "Get one item by its ID.", "read"], ["create_item", "Create an item.", "write"],
  ["update_item", "Change an item.", "write"], ["delete_item", "Delete an item. The service cannot bring it back.", "destructive"], ["export_all", "Export all items.", ""]]
  .map(([name, description, operationType]) => ({ id: s + "." + name, name, description, operationType }));
const row = s => { const { homepage, auth, oauth, marks, ...r } = s; return r; };
const callLog = () => [
  { at: ago(0.05), key_id: "key-1", agent: "app-leo", action: "linear.create_issue", op: "write", status: 200, refused: false, millis: 412 },
  { at: ago(0.2), key_id: "key-1", agent: "app-leo", action: "gmail.send_message", op: "write", status: 403, refused: true, error: "the owner did not permit changes for this service", millis: 3 },
  { at: ago(0.3), key_id: "key-2", agent: "zoe", action: "hackernews.get_top_stories", op: "read", status: 200, refused: false, millis: 230 },
  { at: ago(0.5), key_id: "key-3", agent: "", action: "hackernews.get_item", op: "read", status: 502, refused: false, error: "the service does not answer", millis: 9000 },
];

// api answers for the agents, the services and the MCP servers, as the broker does.
function api(w, p, u, method, json, fail, origin) {
  if (p === "/api/agents") return w.agentsDown ? fail(502, "the broker starts") : { body: agentsData(w) };
  if (p === "/api/connectors/log") return { body: { calls: w.noCalls ? [] : callLog() } };
  if (w.down) return fail(502, "the connector does not answer: connection refused");
  if (p === "/api/connectors" && method === "POST") return addServer(w, json(), fail);
  if (p === "/api/connectors") {
    const q = (u.searchParams.get("q") || "").toLowerCase(), way = u.searchParams.get("way"), on = u.searchParams.get("connected") === "1";
    const items = w.services.filter(s => (!on || s.connected || s.mcp) && (!way || s.way === way) && (s.service + " " + s.name + " " + s.categories.join(" ")).toLowerCase().includes(q))
      .sort((a, b) => (b.connected - a.connected) || a.name.localeCompare(b.name)).map(row);
    return { body: { total: q || way || on ? items.length : 1700, items } };
  }
  const m = p.match(/^\/api\/connectors\/([a-z0-9_-]+)(\/[a-z-]+)?$/);
  if (m) {
    const s = w.services.find(x => x.service === m[1]);
    if (!s) return fail(404, "there is no service " + m[1]);
    if (!m[2]) return { body: Object.assign({}, s, { action_list: actionList(s.service).slice(0, s.actions).map(a => (s.marks === false ? { ...a, operationType: "destructive" } : a)) }) };
    if (m[2] === "/credential") { if (json().values.accountId === "000") return fail(400, "The account 000 is not known"); s.connected = true; s.account = "Service account 1234567"; return {}; }
    if (m[2] === "/key") { if (json().api_key === "bad-key") return fail(400, "Invalid API key"); s.connected = true; s.account = "Sample Owner"; return {}; }
    if (m[2] === "/oauth-app") { if (!json().client_id) return fail(400, "the client ID is empty"); s.oauth.configured = true; s.oauth.client_id = json().client_id; if (json().extra) s.oauth.extra = json().extra; return {}; }
    if (m[2] === "/connect") return { body: { url: origin + "/oauth-start?service=" + s.service } };
    if (m[2] === "/level") { s.level = json().level; return {}; }
    if (m[2] === "/access") {
      if (w.accessFault) return fail(500, w.accessFault);
      const { was, ...list } = json();
      if (was && JSON.stringify(was) !== JSON.stringify(s.access)) return fail(409, "the list of agents changed in a different window");
      s.access = list;
      return {};
    }
    if (m[2] === "/sync") { if (w.syncFault) { s.mcp.fault = true; return fail(502, w.syncFault); } Object.assign(s.mcp, { read_at: now.toISOString(), fault: false }); s.actions = 4; return {}; }
    if (m[2] === "/delete") { w.services = w.services.filter(x => x !== s); return {}; }
    if (m[2] === "/disconnect") { s.connected = false; delete s.account; return {}; }
  }
  return fail(404, "no such path");
}
// addServer adds an MCP server. A key "bad-key" and a name that is there are refused.
function addServer(w, b, fail) {
  const bad = (field, error) => ({ status: 400, body: { error, field } });
  if (!b.name) return bad("name", "Give a name with 1 to 80 characters.");
  if (w.services.some(s => s.name === b.name)) return bad("name", "There is a service with this name. Give a different name.");
  if (!/^https:/.test(b.url)) return bad("url", "The address must start with https://");
  if (b.header === "bad header") return bad("header", "The name of a header has only letters, digits and hyphens.");
  if (b.auth === "key" && !b.key) return bad("key", "Give the key.");
  if (b.key === "bad-key") return bad("key", "The server gave no tools. Make sure that the address is correct and that the key is good.");
  if (w.addFault) return fail(502, w.addFault);
  const service = b.name.toLowerCase().replace(/[^a-z0-9]+/g, "_");
  w.services.push({ service, name: b.name, categories: [], auth_types: [], actions: b.auth === "oauth" ? 0 : 5, connected: b.auth !== "oauth", way: { none: "ready", key: "key", oauth: "oauth_app" }[b.auth], level: "read", access: some(), marks: b.auth !== "none",
    auth: b.auth === "oauth" ? [{ type: "oauth2" }] : [], oauth: b.auth === "oauth" ? { configured: true, redirect_uri: callback, missing: [], scopes: [] } : undefined, mcp: { url: b.url, auth: b.auth, header: b.header || undefined, read_at: b.auth === "oauth" ? undefined : now.toISOString(), fault: false } });
  return { body: { service } };
}

// ---- The checks ----
async function checks({ world, check, expect, reload, full, focusId, flat, sizes, sec, goTo, posts, BASE, OUT }) {
  const listGets = () => world().gets.filter(g => g.startsWith("/api/connectors?"));
  const sent = end => world().calls.filter(c => c.startsWith("/api/connectors" + end + " ")).map(c => c.slice(c.indexOf("{")));
  // lists: who can use the service in each request, with no old list.
  const lists = end => sent(end).map(c => { const { was, ...list } = JSON.parse(c); if (!was) throw new Error("the old list is not in the request: " + c); return JSON.stringify(list); });
  const by = (p, id) => p.locator(`[id="${id}"]`);
  const names = p => p.locator(".catalog .name").allInnerTexts();
  const texts = l => l.evaluateAll(a => a.map(e => [...e.children].map(c => (c.innerText || "").replace(/\s+/g, " ").trim()).filter(Boolean).join(" | ")));
  const has = (t, want, m) => { for (const x of want) expect(t.includes(x), m + ": no text '" + x + "' in: " + t); };
  const part = p => p.locator("nav[aria-label=Tools] a[aria-current=page]").innerText();

  // -- The connected services --
  for (const [hash, sign] of [["tools", ".tool"], ["services", ".catalog .name"], ["agents", ".tool.agent"], ["calls", ".calls li"]]) for (const [size, o] of sizes) await check("tools-" + hash + "-" + size, "#" + hash, o, async (p, name) => {
    await p.waitForSelector(sign);
    expect(!/undefined|null|NaN/.test(await p.innerText("#page")), name + ": the page shows a value that is not there");
    await full(p, name);
  });
  await check("tools-connected", "#tools", {}, async (p, name) => {
    await p.waitForSelector(".tool .users i");
    const want = ["G | Gmail Your own OAuth app | Leo in App | Read only | gmail.send_message 12 min ago, refused", "L | Linear API key | All of App Zoe in Website | Read and write | linear.create_issue 3 min ago", "S | Sample Notes MCP server | Nobody yet | Read only | No call yet"];
    expect(JSON.stringify(await texts(p.locator("#connected .tool"))) === JSON.stringify(want), name + ": the services: " + JSON.stringify(await texts(p.locator("#connected .tool"))));
    expect(await part(p) === "Connected 3", name + ": the part has the number of the services: " + await part(p));
    has(await flat(sec(p, "Other tools for agents")), ["Audio", "DEMO-2 New game: Puffer Breath 941 of 10,000 voice characters", "Test accounts", "Mobbin"], name);
    const link = p.locator(".tool[data-tool=linear]");
    await link.focus();
    await reload(p);
    expect(await p.evaluate(() => document.activeElement.dataset.tool) === "linear", name + ": the row keeps the focus at a new read");
    await p.keyboard.press("Enter");
    await p.waitForSelector("text=Who can use it");
    expect(p.url().endsWith("#tools/linear") && await sec(p, "Other tools for agents").count() === 0, name + ": the row opens the service");
    await p.locator(".backlink").click();
    await p.waitForSelector("#connected .tool");
  });
  await check("tools-empty", "#tools", { prep: x => { x.services = x.services.filter(s => !s.connected || s.way === "ready"); } }, async (p, name) => {
    await p.waitForSelector("text=No service is connected");
    expect(await part(p) === "Connected" && await p.locator("a.btn.main").getAttribute("href") === "#services", name + ": the first step is a service of the catalog");
    await p.locator("#connected button").click();
    expect(await focusId(p) === "mcp-name", name + ": the second way is an MCP server: " + await focusId(p));
  });
  await check("tools-no-answer", "#tools", { prep: x => { x.down = true; } }, async (p, name) => {
    await p.waitForSelector("text=The broker cannot read the services");
    expect((await p.innerText("#page")).includes("the connector does not answer: connection refused"), name + ": the cause");
    await full(p, name);
    await p.waitForTimeout(600);
    expect(listGets().length === 1, name + ": one request, not a loop: " + listGets().length);
    world().down = false;
    await p.click("text=Try again");
    await p.waitForSelector(".tool[data-tool=linear]");
    expect(await p.locator("text=The broker cannot read the services").count() === 0, name + ": the error goes after a good answer");
  });
  // The broker has no admin token of the connector: the page tells it, and the agents stay.
  await check("tools-no-token", "#tools", { prep: x => { x.noConnectors = true; } }, async (p, name) => {
    await p.waitForSelector("text=This portal has no admin token of the connector");
    expect(await p.locator("#mcp-open").count() === 0 && !world().gets.some(g => g.startsWith("/api/connectors")), name + ": no button that cannot work, and no request: " + world().gets);
    await p.click("nav[aria-label=Tools] a[href='#agents']");
    await p.waitForSelector(".tool.agent");
    expect(await p.locator(".tool.agent").count() === 7, name + ": the agents");
  });

  // -- All services --
  const every = "Gmail,Hacker News,Linear,Sample Notes,Google Calendar,Notion,Sample CRM,Sample Desk,Slack";
  await check("services-list", "#services", {}, async (p, name) => {
    await p.waitForSelector(".catalog .name");
    expect((await names(p)).join() === every, name + ": the services: " + await names(p));
    expect((await p.locator(".catalog .btn").allInnerTexts()).join() === "Open,Open,Open,Open,Connect,Connect,Connect,Connect,Connect", name + ": the buttons");
    has(await flat(sec(p, "The list shows")), ["1700 services", "The list shows 9 of 1700. Search to find a service.", "Sample CRM API key", "Slack Your own OAuth app", "Hacker News No account"], name);
    // The search: the request has q=, and the text and the focus stay when the page is drawn again.
    await p.click("#conn-q");
    await p.keyboard.type("lin");
    await p.waitForFunction(() => document.querySelectorAll(".catalog .name").length === 1);
    expect(listGets().some(g => /[?&]q=lin(&|$)/.test(g)) && (await names(p)).join() === "Linear", name + ": the search sends q=lin: " + listGets());
    const before = world().gets.filter(g => g === "/api/state").length;
    await p.waitForTimeout(6000); // longer than the 5 seconds between two reads
    expect(world().gets.filter(g => g === "/api/state").length > before, name + ": the page did not read the state again in 6 seconds");
    expect(await p.inputValue("#conn-q") === "lin" && await focusId(p) === "conn-q", name + ": the search keeps its text and the focus: '" + await p.inputValue("#conn-q") + "', focus " + await focusId(p));
    await p.keyboard.press("Home");
    await p.keyboard.press("ArrowRight");
    await reload(p);
    await p.keyboard.type("X");
    expect(await p.inputValue("#conn-q") === "lXin", name + ": the cursor stays at its position: " + await p.inputValue("#conn-q"));
    await p.fill("#conn-q", "zzz");
    await p.waitForSelector("text=No service matches “zzz”. If it has an MCP server, you can add that.");
    await p.locator("section button", { hasText: "Add an MCP server" }).click();
    expect(await focusId(p) === "mcp-name", name + ": the way for a service that is not in the catalog");
    await p.keyboard.press("Escape");
    await p.fill("#conn-q", "");
    await p.waitForFunction(() => document.querySelectorAll(".catalog .name").length === 9);
    // The kinds of sign-in.
    for (const [way, want] of [["key", "Linear,Sample Notes,Notion,Sample CRM"], ["oauth_app", "Gmail,Google Calendar,Sample Desk,Slack"], ["ready", "Hacker News"], ["", every]]) {
      world().gets.length = 0;
      await p.selectOption("#conn-way", way);
      await p.waitForFunction(x => [...document.querySelectorAll(".catalog .name")].map(e => e.textContent).join() === x, want).catch(() => {});
      expect(way ? listGets().join().includes("way=" + way) : !listGets().join().includes("way="), name + ": the kind " + way + " goes to the broker: " + listGets());
      expect((await names(p)).join() === want, name + ": the kind " + way + " shows: " + await names(p));
    }
    // The list is not read again and again: two reads of the state, no new request for the list.
    world().gets.length = 0;
    await p.waitForTimeout(6000);
    expect(listGets().length === 0, name + ": the list was read again without a cause: " + listGets());
    // The search stays for the way back.
    await p.fill("#conn-q", "notion");
    await p.waitForFunction(() => document.querySelectorAll(".catalog .name").length === 1);
    await p.click("a[aria-label='Connect Notion']");
    await p.waitForSelector("text=Connect with a key");
    expect(p.url().endsWith("#tools/notion"), name + ": Connect opens the service");
    await p.goBack();
    await p.waitForSelector(".catalog .name");
    expect(await p.inputValue("#conn-q") === "notion", name + ": the search stays for the way back: " + await p.inputValue("#conn-q"));
  });

  // -- The calls --
  await check("calls-list", "#calls", {}, async (p, name) => {
    await p.waitForFunction(() => document.querySelector(".calls").innerText.includes("Leo"));
    const want = ["07:57 | linear.create_issue | Leo in App | Status 200, 412 ms", "07:48 | gmail.send_message | Leo in App | Refused: the owner did not permit changes for this service", "07:42 | hackernews.get_top_stories | Zoe in Website | Status 200, 230 ms", "07:30 | hackernews.get_item | This computer | the service does not answer, 9000 ms"];
    expect(JSON.stringify(await texts(p.locator(".calls li"))) === JSON.stringify(want), name + ": the calls have the names of the agents: " + JSON.stringify(await texts(p.locator(".calls li"))));
  });
  await check("calls-none", "#calls", { prep: x => { x.noCalls = true; } }, async p => { await p.waitForSelector("text=No agent ran an action yet."); });

  // -- The agents --
  await check("agents-list", "#agents", {}, async (p, name) => {
    await p.waitForSelector(".tool.agent .logos > *");
    expect((await p.locator("#page section h2").allInnerTexts()).join() === "App,Website,This computer", name + ": the groups: " + await p.locator("#page section h2").allInnerTexts());
    const of = l => l.locator(".logos > *").evaluateAll(a => a.map(e => e.getAttribute("title") || e.getAttribute("aria-label")).join());
    const row = (group, agent) => sec(p, group).locator(".tool.agent", { hasText: agent });
    expect(await of(row("App", "Leo")) === "Gmail,Linear" && await of(row("App", "Ivy")) === "Linear" && await of(p.locator("section", { hasText: "Website" }).locator(".tool.agent", { hasText: "Leo" })) === "", name + ": the services of each agent, also of two agents with one name: " + await of(row("App", "Leo")));
    expect(await texts(row("App", "Leo").locator(".users")).then(a => a.join()) === "usage | web-fetch | connector | macos-run", name + ": the skills that its next run gets");
    await row("App", "Leo").click();
    await p.waitForSelector("text=Skills of its tools");
    expect(p.url().endsWith("#agents/multica/ws-app/app-leo"), name + ": the page of the agent: " + p.url());
  });
  await check("agents-no-answer", "#agents", { prep: x => { x.platformAway = true; } }, async (p, name) => {
    await p.waitForSelector("text=Multica does not answer now. Its agents come back with its next answer.");
    expect(await p.locator(".tool.agent").count() === 2, name + ": the agents of this computer stay");
    await goTo(p, "#agents/multica/ws-app/app-leo");
    await p.waitForSelector("text=The broker does not know this agent now.");
    await p.locator(".backlink").click();
    await p.waitForSelector(".tool.agent");
  });
  for (const [size, o] of sizes.slice(0, 2)) await check("agent-page-" + size, "#agents/multica/ws-app/app-leo", o, async (p, name) => {
    await p.waitForSelector("[data-tool=gmail]");
    const t = await flat(p.locator("#page"));
    has(t, ["Leo App", "Gmail Read only", "Linear Open to all of App. Read and write Change", "Sample Notes No access", "macos-run Send jobs to a Mac", "The broker puts them in the sandbox when a run starts. The other skills of Leo are in Multica."], name);
    await full(p, name);
    if (o.width !== 1280) return;
    // One switch gives this agent the service, and no other agent with the name Leo.
    const sw = p.getByRole("switch", { name: "Sample Notes" });
    await sw.focus();
    await p.keyboard.press("Space");
    await p.waitForFunction(() => document.querySelector("[data-tool=samplenotes] .sub").textContent === "Read only");
    await p.waitForTimeout(200);
    expect(lists("/samplenotes/access").join() === '{"all":false,"scopes":[],"agents":[{"platform":"multica","scope":"ws-app","agent":"app-leo"}]}', name + ": the list of agents: " + posts());
    expect(await sw.getAttribute("aria-checked") === "true" && await p.evaluate(() => document.activeElement.getAttribute("aria-label")) === "Sample Notes", name + ": the switch is on and keeps the focus");
    await p.keyboard.press("Space");
    await p.waitForFunction(() => document.querySelector("[data-tool=samplenotes] .sub").textContent === "No access");
    await p.waitForTimeout(200);
    expect(lists("/samplenotes/access")[1] === '{"all":false,"scopes":[],"agents":[]}', name + ": the switch takes the access away: " + posts());
    await p.click("a[aria-label='Change who can use Linear']");
    await p.waitForSelector("text=Who can use it");
  });

  // -- Who can use a service --
  const pressed = p => p.locator(".access .agents button").evaluateAll(a => a.filter(e => e.getAttribute("aria-pressed") === "true").map(e => e.getAttribute("aria-label")).join("; "));
  await check("access-select", "#tools/linear", {}, async (p, name) => {
    await p.waitForSelector(".access .ws");
    expect(await pressed(p) === "Ivy, App; Leo, App; Otto, App; Zoe, Website", name + ": the agents that can use it: " + await pressed(p));
    expect(await p.locator(".access .ws", { hasText: "App" }).locator(".agents button:disabled").count() === 3, name + ": all of a workspace has no single choice");
    const app = p.getByRole("switch", { name: "All of App" }), leo = p.getByRole("button", { name: "Leo, App" }), ivy = p.getByRole("button", { name: "Ivy, App" });
    await app.click();
    // The person does not wait for the broker between two choices.
    await leo.click();
    await ivy.click();
    await p.waitForTimeout(400);
    const zoe = '{"platform":"multica","scope":"ws-website","agent":"web-zoe"}', one = a => `{"platform":"multica","scope":"ws-app","agent":"${a}"}`;
    expect(JSON.stringify(lists("/linear/access")) === JSON.stringify([`{"all":false,"scopes":[],"agents":[${zoe}]}`, `{"all":false,"scopes":[],"agents":[${zoe},${one("app-leo")}]}`, `{"all":false,"scopes":[],"agents":[${zoe},${one("app-leo")},${one("app-ivy")}]}`]), name + ": each choice goes to the broker, one after the other, with the full list: " + JSON.stringify(lists("/linear/access")));
    expect(await pressed(p) === "Ivy, App; Leo, App; Zoe, Website", name + ": the choices: " + await pressed(p));
    // All of a workspace has those that come later too.
    await p.getByRole("switch", { name: "All of Website" }).click();
    await p.waitForTimeout(200);
    expect(lists("/linear/access")[3] === `{"all":false,"scopes":[{"platform":"multica","scope":"ws-website"}],"agents":[${one("app-leo")},${one("app-ivy")}]}`, name + ": all of a workspace: " + lists("/linear/access")[3]);
    // All agents, and back: the list of before is there again.
    await p.click("[id='who-all:linear']");
    await p.waitForSelector("text=5 agents now, the tasks of this computer, and each agent that you add later.");
    await p.click("[id='who-some:linear']");
    await p.waitForSelector(".access .ws");
    await p.waitForTimeout(200);
    expect(await pressed(p) === "Ivy, App; Leo, App; Leo, Website; Zoe, Website", name + ": the list of before stays: " + await pressed(p));
    await goTo(p, "#tools");
    await p.waitForSelector("[data-tool=linear] .users i");
    expect((await texts(p.locator("[data-tool=linear] .users"))).join() === "Leo in App | Ivy in App | All of Website" || (await texts(p.locator("[data-tool=linear] .users"))).join() === "Ivy in App | Leo in App | All of Website", name + ": the list tells who can use it: " + await texts(p.locator("[data-tool=linear] .users")));
  });
  // This window has an old list: a different one took the access away. The choice goes onto the new list.
  await check("access-old-window", "#tools/linear", {}, async (p, name) => {
    await p.waitForSelector(".access .ws");
    const linear = world().services.find(s => s.service === "linear");
    linear.access = { all: false, scopes: [], agents: [] };
    await p.getByRole("button", { name: "Codex, This computer" }).click();
    await p.waitForSelector("text=The list changed in a different window. Your change is on the new list.");
    await p.waitForFunction(() => document.querySelectorAll(".access .agents button[aria-pressed=true]").length === 1);
    const codex = '{"all":false,"scopes":[],"agents":[{"platform":"local","scope":"local","agent":"codex"}]}';
    expect(JSON.stringify(linear.access) === codex && await pressed(p) === "Codex, This computer" && await p.locator(".access .error").count() === 0, name + ": only the new choice: " + JSON.stringify(linear.access) + " " + await pressed(p));
  });
  // Slow answers: a read that started before a choice has the old list. It takes no choice away.
  await check("access-slow", "#tools/samplenotes", {}, async (p, name) => {
    await p.waitForSelector(".access .ws");
    await p.route("**/api/connectors/samplenotes", async r => { const a = await r.fetch(); await new Promise(done => setTimeout(done, 400)); await r.fulfill({ response: a }).catch(() => {}); });
    await p.route("**/api/connectors/samplenotes/access", async r => { await new Promise(done => setTimeout(done, 150)); await r.continue(); });
    await p.getByRole("button", { name: "Ivy, App" }).click();
    await p.waitForTimeout(450); // the list is saved, and the page reads it again
    await p.getByRole("button", { name: "Leo, App" }).click();
    await p.waitForTimeout(250);
    await p.getByRole("button", { name: "Otto, App" }).click();
    await p.waitForTimeout(1000);
    const who = world().services.find(s => s.service === "samplenotes").access.agents.map(a => a.agent).join();
    expect(who === "app-ivy,app-leo,app-otto" && await pressed(p) === "Ivy, App; Leo, App; Otto, App", name + ": all choices: " + who + " " + await pressed(p));
    await p.unrouteAll({ behavior: "ignoreErrors" });
  });
  // From "All agents", no agent loses the service until the person takes it away.
  await check("access-from-all", "#tools/hackernews", {}, async (p, name) => {
    await p.click("[id='who-some:hackernews']");
    await p.waitForSelector(".access .ws");
    await p.waitForTimeout(200);
    expect(lists("/hackernews/access").join() === '{"all":false,"scopes":[{"platform":"multica","scope":"ws-app"},{"platform":"multica","scope":"ws-website"},{"platform":"local","scope":"local"}],"agents":[]}', name + ": " + lists("/hackernews/access"));
    expect(await p.locator(".access .sw[aria-checked=true]").count() === 3 && await p.locator(".access .nobody").count() === 0, name + ": all switches are on");
  });
  await check("access-refused", "#tools/samplenotes", { prep: x => { x.accessFault = "the broker cannot save the list of agents: no space left on device"; }, gives500: true }, async (p, name) => {
    await p.waitForSelector("text=Nobody can use Sample Notes yet. Select an agent or a workspace.");
    await p.getByRole("button", { name: "Leo, App" }).click();
    await p.waitForSelector(".access .error");
    expect((await flat(p.locator(".access .error"))).includes("no space left on device") && await p.locator(".access .error").getAttribute("role") === "alert", name + ": the cause");
    await p.waitForFunction(() => !document.querySelector(".access .agents button[aria-pressed=true]"));
    expect(await p.locator("text=Nobody can use Sample Notes yet").count() === 1, name + ": the page shows what the broker has");
  });
  await check("access-platform-away", "#tools/linear", { prep: x => { x.platformAway = true; } }, async (p, name) => {
    await p.waitForSelector("text=Multica does not answer now, so its agents are not here. What you selected before stays.");
    await p.getByRole("button", { name: "Codex, This computer" }).click();
    await p.waitForTimeout(200);
    expect(lists("/linear/access").join() === '{"all":false,"scopes":[{"platform":"multica","scope":"ws-app"}],"agents":[{"platform":"multica","scope":"ws-website","agent":"web-zoe"},{"platform":"local","scope":"local","agent":"codex"}]}', name + ": the choices that the page cannot show stay: " + lists("/linear/access"));
    await goTo(p, "#tools");
    await p.waitForSelector("[data-tool=linear] .users i");
    expect((await texts(p.locator("[data-tool=linear] .users"))).join() === "Codex on this computer | 2 more", name + ": the list: " + await texts(p.locator("[data-tool=linear] .users")));
  });

  // -- One service --
  const level = (p, service, l) => by(p, `conn-level:${service}:${l}`);
  for (const [size, o] of sizes.slice(0, 2)) await check("service-connected-" + size, "#tools/linear", o, async (p, name) => {
    await p.waitForSelector(".access .ws");
    has(await flat(p.locator("#page")), ["Linear L Connected Productivity, Developer Tools", "Sample Owner API key Replace the key Disconnect", "Tools of Linear 34 in all", "delete_item Delete an item. The service cannot bring it back. Delete", "export_all Export all items. Not known"], name);
    expect(await level(p, "linear", "write").getAttribute("aria-pressed") === "true" && await p.locator(".levelset [aria-pressed=true]").count() === 1, name + ": the level of the service is selected");
    await full(p, name);
    if (o.width !== 1280) return;
    await level(p, "linear", "write").click();
    await level(p, "linear", "all").click();
    await p.waitForFunction(() => document.getElementById("message").textContent === "Saved.");
    expect(sent("/linear/level").join() === '{"level":"all"}' && await level(p, "linear", "all").getAttribute("aria-pressed") === "true", name + ": the level: only a change goes to the broker: " + posts());
    // A new key: the form is open only when the person asks for it.
    expect(await p.locator("#connect").count() === 0, name + ": no key field before the button");
    await p.click("#conn-change");
    expect(await p.locator("#conn-change").getAttribute("aria-expanded") === "true" && await by(p, "conn-key:linear").count() === 1, name + ": the form for a new key");
    await by(p, "do:off:linear").click();
    await p.waitForSelector("text=Connect with a key");
    expect(sent("/linear/disconnect").length === 1 && (await flat(p.locator("#page"))).includes("Linear L Not connected") && await p.locator(".levelset, .access").count() === 0, name + ": after Disconnect there is only the form: " + await flat(p.locator("#page")));
  });
  await check("service-ready", "#tools/hackernews", {}, async (p, name) => {
    await p.waitForSelector("text=5 agents now, the tasks of this computer, and each agent that you add later.");
    has(await flat(p.locator("#page")), ["Hacker News H Ready Social", "This service needs no account. Open its page"], name);
    expect(await p.locator("#page input").count() === 0 && await p.locator("button", { hasText: /Disconnect|Delete/ }).count() === 0, name + ": no key field, and nothing to disconnect");
    await full(p, name);
  });
  await check("service-not-known", "#tools/nothing", {}, async (p, name) => {
    await p.waitForSelector("text=The broker cannot read this service: there is no service nothing");
    await p.waitForTimeout(500);
    expect(world().gets.filter(g => g === "/api/connectors/nothing").length === 1, name + ": one request, not a loop");
    await p.locator(".backlink").click();
    await p.waitForSelector(".tool[data-tool=linear]");
    expect(!(await p.innerText("#page")).includes("cannot read"), name + ": the error of one service does not go to the list");
  });

  // -- Connect a service --
  const form = p => p.locator("#connect");
  await check("connect-key", "#tools/notion", {}, async (p, name) => {
    await p.waitForSelector("text=Connect with a key");
    const key = by(p, "conn-key:notion");
    has(await flat(p.locator("#page")), ["Notion N Not connected", "Token of an internal Notion integration."], name);
    expect(await key.getAttribute("placeholder") === "ntn_..." && await key.getAttribute("type") === "password", name + ": the key field");
    expect(await p.locator(".levelset, .access").count() === 0, name + ": no rights before the service is connected");
    await key.click();
    await p.keyboard.type("bad-");
    await reload(p);
    await p.keyboard.type("key");
    expect(await key.inputValue() === "bad-key" && await focusId(p) === "conn-key:notion", name + ": the key field keeps text and focus after a draw: " + await key.inputValue());
    await by(p, "do:conn-key:notion").click();
    await p.waitForSelector("section .error");
    expect(sent("/notion/key").join() === '{"api_key":"bad-key"}', name + ": the key was sent: " + posts());
    expect(await flat(form(p).locator(".error")) === "Not done: Invalid API key" && await key.inputValue() === "bad-key", name + ": the error of a refused key, and the text stays: " + await flat(form(p).locator(".error")));
    await p.evaluate(() => { window.said = document.querySelector("section .error"); });
    await reload(p);
    expect(await p.evaluate(() => document.querySelector("section .error") === window.said && window.said.getAttribute("role") === "alert"), name + ": the error stays the same element after a draw");
    await form(p).screenshot({ path: `${OUT}/${name}-refused.png` });
    await key.fill("good-key-123");
    await by(p, "do:conn-key:notion").click();
    // Nobody can use it at first: the page asks for the agents at once.
    await p.waitForSelector("text=Nobody can use Notion yet. Select an agent or a workspace.");
    expect(sent("/notion/key")[1] === '{"api_key":"good-key-123"}' && (await p.innerText("#message")).includes("Notion is connected."), name + ": the good key was sent: " + posts());
    has(await flat(p.locator("#page")), ["Notion N Connected", "Sample Owner API key Replace the key Disconnect"], name);
    expect(await level(p, "notion", "read").getAttribute("aria-pressed") === "true", name + ": agents can only read at first");
    await full(p, name);
    await p.locator(".backlink").click();
    await p.waitForSelector(".tool[data-tool=notion]");
  });
  // An OAuth app of a public client with one more field: no client secret, the steps of the service, and the field value is sent.
  await check("connect-oauth-fields", "#tools/sampledesk", {}, async (p, name) => {
    await p.waitForSelector("text=Connect with your own OAuth app");
    has(await flat(form(p)), ["This service uses no client secret.", "Make an app of the type public client.", "https://desk.example.com/developers", "Subdomain (necessary)", "The first part of the address of your help desk.", "Signing key"], name);
    expect(await by(p, "conn-sec:sampledesk").count() === 0, name + ": a public client has no field for a client secret");
    expect(await by(p, "conn-x:sampledesk:signingKey").getAttribute("type") === "password", name + ": a secret field is a password input");
    await by(p, "conn-cid:sampledesk").fill("pub-1");
    await by(p, "do:conn-cid:sampledesk").click();
    await p.waitForSelector("section .error");
    expect(await flat(form(p).locator(".error").first()) === "Not done: the field “Subdomain” is necessary" && !sent("/sampledesk/oauth-app").length, name + ": a necessary field that is empty stops the save");
    await by(p, "conn-x:sampledesk:subdomain").fill("acme");
    await full(p, name);
    await by(p, "do:conn-cid:sampledesk").click();
    await p.waitForFunction(() => !document.querySelector("[id='do:oauth:sampledesk']").disabled);
    expect(sent("/sampledesk/oauth-app").join() === '{"client_id":"pub-1","client_secret":"","extra":{"subdomain":"acme"}}', name + ": the app and its field were sent: " + sent("/sampledesk/oauth-app"));
    expect(await by(p, "conn-x:sampledesk:subdomain").inputValue() === "acme", name + ": the saved value of the field shows");
  });
  for (const [size, o] of sizes.slice(0, 2)) await check("connect-account-" + size, "#tools/samplecrm", o, async (p, name) => {
    await p.waitForSelector("text=Connect with Service account");
    const id = k => "conn-cred:samplecrm:0:" + k, f = k => by(p, id(k)), go = by(p, "do:conn-cred:samplecrm:0"), t = await flat(form(p));
    has(t, ["Sign in with a service account of Sample CRM.", "Account ID (necessary)", "The number on the settings page of the account.", "Private key (necessary)", "The full text of the key file.", "Region", "Webhook secret"], name);
    expect(!t.includes("The portal cannot connect this service") && !t.includes("Region (necessary)"), name + ": no empty block, and no mark on a field that is not necessary");
    expect(await form(p).locator(".fields label").count() === 4 && await form(p).locator(".fields label").evaluateAll(a => a.every(l => document.getElementById(l.htmlFor))), name + ": each field has its label");
    expect(await f("accountId").getAttribute("type") === "text" && await f("accountId").getAttribute("placeholder") === "1234567" && await f("accountId").getAttribute("aria-required") === "true", name + ": the text field");
    expect(await f("privateKey").evaluate(e => e.tagName) === "TEXTAREA", name + ": a text of more than one line gets a text area");
    expect(await f("webhookSecret").getAttribute("type") === "password" && await f("webhookSecret").getAttribute("aria-required") === null, name + ": the secret field is a password input");
    await full(p, name);
    if (o.width !== 1280) return;
    await f("accountId").click();
    await p.keyboard.type("00");
    await reload(p);
    await p.keyboard.type("0");
    expect(await f("accountId").inputValue() === "000" && await focusId(p) === id("accountId"), name + ": the field keeps text and focus after a draw: " + await f("accountId").inputValue());
    await go.click();
    await p.waitForSelector("section .error");
    expect(await flat(form(p).locator(".error")) === "Not done: the field “Private key” is necessary" && !sent("/samplecrm/credential").length, name + ": a necessary field that is empty stops the send: " + posts());
    await f("privateKey").click();
    await p.keyboard.type("line 1\nline ");
    await reload(p);
    await p.keyboard.type("2");
    expect(await f("privateKey").inputValue() === "line 1\nline 2" && await form(p).locator(".error").count() === 1, name + ": the text area keeps its lines, and the error stays after a draw");
    await go.click();
    await p.waitForFunction(() => (document.querySelector("section .error") || { textContent: "" }).textContent.includes("not known"));
    expect(sent("/samplecrm/credential").join() === '{"values":{"accountId":"000","privateKey":"line 1\\nline 2"}}', name + ": only the fields with text are sent: " + posts());
    await reload(p);
    expect(await flat(form(p).locator(".error")) === "Not done: The account 000 is not known" && await f("accountId").inputValue() === "000" && await f("privateKey").inputValue() === "line 1\nline 2", name + ": the error of the service stays, and the text stays");
    await f("accountId").fill("1234567");
    await f("webhookSecret").fill("hook-9");
    await go.click();
    await p.waitForSelector("text=Service account 1234567");
    expect(sent("/samplecrm/credential")[1] === '{"values":{"accountId":"1234567","privateKey":"line 1\\nline 2","webhookSecret":"hook-9"}}', name + ": the good values were sent: " + posts());
    await p.click("#conn-change");
    expect(await f("accountId").inputValue() === "" && await f("privateKey").inputValue() === "" && await f("webhookSecret").inputValue() === "", name + ": the page forgets the values after the connect");
    expect(!(await p.evaluate(() => portal.memory())).includes("conn-cred") && await go.innerText() === "Connect again", name + ": the typed values are removed from memory");
  });
  for (const [size, o] of sizes.slice(0, 2)) await check("connect-oauth-" + size, "#tools/googlecalendar", { ...o, leaves: o.width === 1280 }, async (p, name) => {
    await p.waitForSelector("text=Connect with your own OAuth app");
    const go = by(p, "do:oauth:googlecalendar"), cid = by(p, "conn-cid:googlecalendar"), secret = by(p, "conn-sec:googlecalendar");
    expect(await form(p).locator("ol.steps > li").count() === 4, name + ": four steps");
    expect(await form(p).locator("code.usercode").innerText() === callback, name + ": the callback address: " + await form(p).locator("code.usercode").innerText());
    expect(await form(p).locator("a[href='https://calendar.google.com'][target=_blank]").count() === 1, name + ": the link to the service");
    expect(await go.isDisabled() && (await flat(form(p))).includes("Save the client ID and the client secret first."), name + ": Connect waits for the app");
    await full(p, name);
    if (o.width !== 1280) return;
    await by(p, "do:conn-cid:googlecalendar").click();
    await p.waitForSelector("section .error");
    expect(await flat(form(p).locator(".error")) === "Not done: the client ID is empty", name + ": Save with no client ID: " + await flat(form(p).locator(".error")));
    await cid.click();
    await p.keyboard.type("id-12");
    await reload(p);
    await p.keyboard.type("3");
    await secret.click();
    await p.keyboard.type("sec-45");
    await reload(p);
    await p.keyboard.type("6");
    expect(await cid.inputValue() === "id-123" && await secret.inputValue() === "sec-456" && await focusId(p) === "conn-sec:googlecalendar", name + ": the two fields keep text and focus after a draw: " + await cid.inputValue() + " " + await secret.inputValue());
    await by(p, "do:conn-cid:googlecalendar").click();
    await p.waitForFunction(() => !document.getElementById("do:oauth:googlecalendar").disabled);
    expect(sent("/googlecalendar/oauth-app")[1] === '{"client_id":"id-123","client_secret":"sec-456"}', name + ": the app was sent: " + posts());
    expect(await cid.inputValue() === "id-123" && await secret.inputValue() === "" && await form(p).locator(".error").count() === 0, name + ": after Save the client ID shows and the secret field is empty");
    expect(!(await flat(form(p))).includes("Save the client ID and the client secret first."), name + ": the note goes after Save");
    await go.click();
    await p.waitForURL("**/oauth-start?service=googlecalendar");
    expect(sent("/googlecalendar/connect").length === 1, name + ": the sign-in was started: " + posts());
    expect((await p.innerText("body")).includes("sign-in page of the service"), name + ": the browser is at the address from the broker");
  });

  // -- An MCP server --
  await check("mcp-page", "#tools/samplenotes", {}, async (p, name) => {
    await p.waitForSelector("text=Nobody can use Sample Notes yet.");
    has(await flat(p.locator("#page")), ["Sample Notes S Connected https://notes.example.com/mcp", "Tools of Sample Notes Read 26 h ago Read again", "Connected A key Replace the key Delete"], name);
    expect(await p.locator("#not-marked").count() === 0 && await p.locator("button", { hasText: "Disconnect" }).count() === 0, name + ": it goes away with Delete only");
    await full(p, name);
    const again = by(p, "do:sync:samplenotes");
    await again.click();
    await p.waitForSelector("text=Read 0 min ago").catch(() => {});
    expect(sent("/samplenotes/sync").length === 1 && await sec(p, "Tools of Sample Notes").locator(".line").count() === 4, name + ": the tools are read again: " + await flat(sec(p, "Tools of Sample Notes")));
    world().syncFault = "The server gave no tools. Make sure that the address is correct and that the account is good.";
    await again.click();
    await p.waitForSelector("section .error");
    expect((await flat(sec(p, "Tools of Sample Notes"))).includes("Not done: The server gave no tools."), name + ": the cause of a read that failed: " + await flat(sec(p, "Tools of Sample Notes")));
    // Delete asks first, and Keep has the focus.
    await by(p, "do:del:samplenotes").click();
    expect(await focusId(p) === "keep" && (await flat(p.locator(".ask"))).startsWith("Delete Sample Notes? Its key and its list of agents go too (4 tools)."), name + ": the question: " + await flat(p.locator(".ask")));
    await p.keyboard.press("Enter");
    expect(await p.locator(".ask").count() === 0 && !sent("/samplenotes/delete").length, name + ": Keep");
    await by(p, "do:del:samplenotes").click();
    await p.click("#sure");
    await p.waitForSelector("#connected .tool");
    await p.waitForFunction(() => !document.querySelector("[data-tool=samplenotes]"));
    expect(p.url().endsWith("#tools") && sent("/samplenotes/delete").length === 1 && (await p.innerText("#message")).includes("Sample Notes is deleted."), name + ": the list, with no server: " + p.url());
  });
  // Many servers do not tell which tools only read. With "Read only", agents can use none of them: the page tells it.
  await check("mcp-not-marked", "#tools/samplenotes", { prep: x => { x.services.find(s => s.mcp).marks = false; } }, async (p, name) => {
    await p.waitForSelector("#not-marked");
    expect((await flat(p.locator("#not-marked"))).startsWith("Agents can use no tool yet. Sample Notes does not say which of its tools only read"), name + ": the text: " + await flat(p.locator("#not-marked")));
    await full(p, name);
    await level(p, "samplenotes", "all").click();
    await p.waitForFunction(() => !document.querySelector("#not-marked"));
    expect(sent("/samplenotes/level").join() === '{"level":"all"}', name + ": the level: " + posts());
  });
  const openForm = async p => { await p.click("#mcp-open"); await p.waitForSelector("dialog[open] #mcp-name"); };
  const drawer = p => p.locator("dialog[open]");
  const fill = async (p, values) => { for (const [k, v] of Object.entries(values)) await p.fill("#mcp-" + k, v); };
  const send = p => by(p, "do:mcp-add");
  for (const [size, o] of sizes) await check("mcp-add-" + size, "#tools", o, async (p, name) => {
    await openForm(p);
    expect(await focusId(p) === "mcp-name", name + ": the first field has the focus: " + await focusId(p));
    await p.waitForTimeout(400); // the drawer comes in
    await p.screenshot({ path: `${OUT}/${name}.png` });
    await fill(p, { name: "Sample Posts", url: "https://posts.example.com/mcp", key: "bad-key" });
    await p.keyboard.press("Enter");
    await p.waitForSelector("#mcp-key-error");
    await p.waitForFunction(() => document.activeElement.id === "mcp-key").catch(() => {});
    expect(await focusId(p) === "mcp-key" && await p.getAttribute("#mcp-key", "aria-invalid") === "true" && (await p.getAttribute("#mcp-key", "aria-describedby")).includes("mcp-key-error"), name + ": the error is at its field, and the field has the focus: " + await focusId(p));
    expect(await p.locator("dialog .error").count() === 1 && await p.inputValue("#mcp-name") === "Sample Posts", name + ": one error, and the texts stay: " + await flat(drawer(p)));
    await p.screenshot({ path: `${OUT}/${name}-refused.png` });
    await p.keyboard.press("End");
    await p.keyboard.type("x");
    expect(await p.locator("#mcp-key-error").count() === 0, name + ": the error goes with a new text");
    await p.fill("#mcp-key", "good-key");
    await send(p).click();
    await p.waitForSelector("text=Sample Posts is added. It has 5 tools.");
    expect(sent("").at(-1) === '{"name":"Sample Posts","url":"https://posts.example.com/mcp","auth":"key","key":"good-key","header":""}', name + ": the request: " + posts());
    expect(await p.locator(".unload > div").count() === 5 && !(await p.content()).includes("good-key"), name + ": the tools come, and the key is not in the page any more");
    await p.getByRole("button", { name: "Zoe, Website" }).click();
    await p.waitForTimeout(1200);
    expect(lists("/sample_posts/access").join() === '{"all":false,"scopes":[],"agents":[{"platform":"multica","scope":"ws-website","agent":"web-zoe"}]}', name + ": the agents: " + posts());
    await p.screenshot({ path: `${OUT}/${name}-added.png` });
    await p.click("#mcp-done");
    await p.waitForSelector(".tool.new[data-tool=sample_posts]");
    expect(await p.locator("dialog[open]").count() === 0 && (await flat(p.locator("[data-tool=sample_posts]"))).includes("Zoe in Website"), name + ": the new service is in the list, with light on it");
    // The form is empty for the next one.
    await p.waitForTimeout(300);
    await openForm(p);
    expect(await p.inputValue("#mcp-name") === "" && await p.inputValue("#mcp-key") === "", name + ": the next form is empty");
    await p.keyboard.press("Escape");
    await p.waitForSelector("dialog[open]", { state: "detached" }).catch(() => {});
    expect(await focusId(p) === "mcp-open", name + ": Escape closes the form, and the button has the focus: " + await focusId(p));
  });
  await check("mcp-add-faults", "#tools", {}, async (p, name) => {
    await openForm(p);
    const refused = async (values, field, text) => {
      await fill(p, values);
      await send(p).click();
      await p.waitForSelector(`#mcp-${field}-error`);
      expect((await flat(p.locator(`#mcp-${field}-error`))).includes(text) && await focusId(p) === "mcp-" + field && await p.locator("dialog .error").count() === 1, name + ": " + field + ": " + await flat(drawer(p)));
    };
    await refused({}, "name", "Give a name with 1 to 80 characters.");
    await refused({ name: "Linear" }, "name", "There is a service with this name. Give a different name.");
    await refused({ name: "Posts", url: "http://posts.example.com/mcp" }, "url", "The address must start with https://");
    await refused({ url: "https://posts.example.com/mcp" }, "key", "Give the key.");
    // The header is in a closed part of the form: a fault there opens it.
    await p.click("dialog summary");
    await fill(p, { key: "good-key", header: "bad header" });
    await p.click("dialog summary");
    await refused({}, "header", "The name of a header has only letters, digits and hyphens.");
    // A fault with no field is at the button.
    world().addFault = "the connector does not answer: connection refused";
    await fill(p, { header: "X-Api-Key" });
    await send(p).click();
    await p.waitForSelector("dialog .error");
    expect((await flat(p.locator("dialog .error"))) === "Not done: the connector does not answer: connection refused", name + ": a fault of the connector: " + await flat(p.locator("dialog .error")));
    world().addFault = "";
    await send(p).click();
    await p.waitForSelector("#mcp-done");
    expect(sent("").at(-1).endsWith('"auth":"key","key":"good-key","header":"X-Api-Key"}'), name + ": the header: " + sent("").at(-1));
  });
  // A server that is open to all, and that does not mark its tools: Done goes to its page, where the owner permits them.
  await check("mcp-add-open", "#services", {}, async (p, name) => {
    await openForm(p);
    await p.click("[id='mcp-auth:none']");
    expect(await p.locator("#mcp-key").count() === 0 && (await flat(drawer(p))).includes("The server is open to all."), name + ": no key field");
    await fill(p, { name: "Sample Wiki", url: "https://wiki.example.com/mcp" });
    await send(p).click();
    await p.waitForSelector("text=The server does not say which tools only read.");
    expect(sent("").join() === '{"name":"Sample Wiki","url":"https://wiki.example.com/mcp","auth":"none"}', name + ": the request: " + posts());
    await p.click("#mcp-done");
    await p.waitForSelector("#not-marked");
    expect(p.url().endsWith("#tools/sample_wiki"), name + ": the page of the server: " + p.url());
    has(await flat(p.locator("#page")), ["Sample Wiki S", "Open to all, no key Delete"], name);
  });
  // The person closes the form while the connector asks the server: nothing opens by itself.
  await check("mcp-add-cancel", "#tools", {}, async (p, name) => {
    await openForm(p);
    await p.click("[id='mcp-auth:oauth']");
    await fill(p, { name: "Sample Board", url: "https://board.example.com/mcp" });
    let answer;
    const closed = new Promise(done => { answer = done; });
    await p.route("**/api/connectors", async r => { if (r.request().method() === "POST") await closed; await r.continue(); });
    await send(p).click();
    await drawer(p).getByRole("button", { name: "Cancel" }).click();
    await p.waitForSelector("dialog[open]", { state: "detached" });
    answer();
    await p.waitForSelector("text=Sample Board is added. It is on the page Tools.");
    await p.waitForSelector("[data-tool=sample_board]");
    await p.waitForTimeout(300);
    expect(p.url().endsWith("#tools") && !sent("/sample_board/connect").length && await drawer(p).count() === 0, name + ": the person stays on the page: " + p.url());
  });
  // The server is there, but the connector does not answer the read after it.
  await check("mcp-add-not-read", "#tools", {}, async (p, name) => {
    await openForm(p);
    await fill(p, { name: "Sample Posts", url: "https://posts.example.com/mcp", key: "good-key" });
    await p.route("**/api/connectors/sample_posts", r => r.fulfill({ status: 502, contentType: "application/json", body: '{"error":"the connector does not answer"}' }));
    await send(p).click();
    await drawer(p).locator(".error").waitFor();
    expect((await flat(drawer(p))).includes("The broker cannot read this service: the connector does not answer"), name + ": the cause: " + await flat(drawer(p)));
    await p.unrouteAll();
    await drawer(p).getByRole("button", { name: "Try again" }).click();
    await p.waitForSelector("#mcp-done");
  });
  // A selection of text that ends next to the form does not close it. A click there does.
  await check("mcp-add-select", "#tools", {}, async (p, name) => {
    await openForm(p);
    await fill(p, { name: "Sample Posts", url: "https://posts.example.com/mcp" });
    const at = await p.locator("#mcp-url").boundingBox();
    await p.mouse.move(at.x + 80, at.y + at.height / 2);
    await p.mouse.down();
    await p.mouse.move(200, 400, { steps: 4 });
    await p.mouse.up();
    await p.waitForTimeout(300);
    expect(await drawer(p).count() === 1 && await p.inputValue("#mcp-name") === "Sample Posts", name + ": the form stays with its text");
    await p.mouse.click(200, 400);
    await p.waitForSelector("dialog[open]", { state: "detached" });
  });
  // The connector stops while the person types a key: the page keeps the text and tells the fault.
  await check("connect-not-read", "#tools/notion", {}, async (p, name) => {
    await p.fill("[id='conn-key:notion']", "typed-key");
    world().down = true;
    await p.evaluate(() => portal.client.refetchQueries({ queryKey: ["connector", "notion"] }));
    await p.waitForSelector("text=The broker cannot read this service");
    expect(await p.inputValue("[id='conn-key:notion']") === "typed-key", name + ": the key stays in its field");
    world().down = false;
    await p.getByRole("button", { name: "Try again" }).click();
    await p.waitForSelector("text=The broker cannot read this service", { state: "detached" });
    expect(await p.inputValue("[id='conn-key:notion']") === "typed-key", name + ": the key stays after the next answer");
  });
  // A server with a sign-in: the browser goes to it at once, and the server waits in the list until then.
  await check("mcp-add-sign-in", "#tools", { leaves: true }, async (p, name) => {
    await openForm(p);
    await p.click("[id='mcp-auth:oauth']");
    expect(await p.locator("#mcp-key").count() === 0 && await send(p).innerText() === "Go to the sign-in", name + ": the form: " + await flat(drawer(p)));
    await fill(p, { name: "Sample Board", url: "https://board.example.com/mcp" });
    await send(p).click();
    await p.waitForURL("**/oauth-start?service=sample_board");
    expect(sent("").join() === '{"name":"Sample Board","url":"https://board.example.com/mcp","auth":"oauth","client_id":"","client_secret":""}', name + ": the request: " + posts());
    await p.goto(BASE + "/#tools");
    await p.waitForSelector("[data-tool=sample_board]");
    expect((await flat(p.locator("[data-tool=sample_board]"))).includes("Waits for your sign-in"), name + ": the person came back with no sign-in: " + await flat(p.locator("[data-tool=sample_board]")));
    await p.click("[data-tool=sample_board]");
    await p.waitForSelector("text=Sign in at Sample Board");
    expect(await p.locator("#connect input").count() === 0, name + ": the connector made the app: only the sign-in is left");
    await full(p, name);
    await by(p, "do:oauth:sample_board").click();
    await p.waitForURL("**/oauth-start?service=sample_board");
  });
}

module.exports = { services, api, checks };
