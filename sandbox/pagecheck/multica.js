// The checks of Multica on the pages Setup and Settings: its cards are those of
// platform.go of the package multica, and cards.js draws them. run.js uses
// platform(), act() and checks().

const YES = { multica: "yes", macos: "no" };
const states = (tokens, runtime, issue) => [{ id: "multica_tokens", ...tokens }, { id: "multica_runtime", who: "groundcrew", ...runtime }, { id: "multica_first_issue", ...issue }];
const todo = { state: "todo" }, done = { state: "done" };
const waits = { state: "todo", detail: "Groundcrew waits for the Multica settings." };
const starts = { state: "running", detail: "The Multica daemon starts." };
const online = { state: "done", detail: "Multica shows the runtime groundcrew in 1 workspace." };
const passed = { state: "done", detail: "The first issue passed." };
const refused = "Multica refused the token for the daemon (HTTP 401).";
const view = more => ({ source: "page", address: "http://multica.example.com:8080", app_url: "https://multica.example.com", daemon_token: true, broker_token: true, fault: "", runs: 0, ...more });
const none = () => view({ source: "", address: "", app_url: "", daemon_token: false, broker_token: false });

const filesLine = "The files of this installation (.env and secrets/) set up Multica. Values that you save here are used in place of the files, all together: give the address and the two tokens. The files do not change, and they are valid again after “Remove” on the page Settings.";
const makeTokensLine = "Make two personal access tokens in the settings of your Multica. Each one starts with mul_.";
const sayGive = "Open the portal. The page Setup shows your step: give the address of your Multica and two tokens.";
const sayAgain = "Read the status again after some seconds.";
const sayIssue = "Open Multica. Select the runtime of Groundcrew for one agent, and give an issue to this agent. The page Setup shows the result.";

// clean is the form in which the broker saves an address (cleanAddress).
const clean = text => { const t = String(text || "").trim(); return t && (t.includes("://") ? t : "http://" + t).toLowerCase().replace(/\/$/, ""); };

function checkNote(c) {
  if (!c) return "";
  const own = c.daemon_user_same ? "" : "The two tokens belong to different users of Multica. ";
  if (!c.workspaces) return own + "The two tokens have no workspace in common.";
  return own && own + "They have " + c.workspaces + (c.workspaces === 1 ? " workspace" : " workspaces") + " in common.";
}

// platform builds the Multica PlatformView (cards: tokens, runtime, first_issue)
// matching broker's MulticaPlatform.Page().
function platform(w) {
  const v = w.multica = w.multica || none();
  const steps = ((w.onb && w.onb.more && w.onb.more.multica) || []);
  const byID = id => steps.find(s => s.id === id) || {};
  const tokSt = byID("multica_tokens");
  const runSt = byID("multica_runtime");
  const issSt = byID("multica_first_issue");

  const tokState = tokSt.state || (v.fault ? "failed" : v.source ? "done" : "todo");
  const tokDetail = tokSt.detail || (v.fault ? "The saved Multica settings cannot be used: " + v.fault : "");
  const tokLines = [];
  if (v.fault) {
    tokLines.push({ text: tokDetail, kind: "error" }, { text: "Give the address and the two tokens again, or remove the settings.", kind: "sub" });
  } else if (tokState === "failed") {
    tokLines.push({ text: tokDetail, kind: "error" }, { text: makeTokensLine, kind: "sub" });
  } else if (tokState === "todo") {
    if (tokDetail) tokLines.push({ text: tokDetail, kind: "error" });
    if (v.source === "file") tokLines.push({ text: filesLine, kind: "sub" });
    tokLines.push({ text: makeTokensLine, kind: "sub" });
  } else {
    if (v.address) tokLines.push({ text: v.address });
    if (v.app_url) tokLines.push({ text: "Web address: " + v.app_url, kind: "sub" });
    if (v.source === "file") tokLines.push({ text: filesLine, kind: "sub" });
    const note = checkNote(w.lastCheck);
    if (note) tokLines.push({ text: note, kind: "sub" });
  }

  let tokTag = "";
  if (v.fault) tokTag = "Not usable";
  else if (tokState === "failed") tokTag = "";
  else if (!v.source) tokTag = "Not connected";
  else if (v.source === "file" && tokState === "done") tokTag = "From files";
  else if (v.source === "page" && tokState === "done") tokTag = "Connected";

  const savedOnPage = v.source === "page" && !v.fault;
  const tokenHint = has => v.fault ? "Type the token again" : savedOnPage && has ? "The saved token stays, if empty" : "mul_…";
  const actions = [{ id: "save", text: "Connect", look: "main", form: true, ends_runs: !!v.source }];
  if (v.source === "page") {
    const confirm = v.fault ? "Do you want to remove the saved settings?"
      : "Do you want to remove the settings of the page? The files of this installation are then valid again, if they have Multica settings. With no Multica, Groundcrew deletes the sandbox and the home folder of an issue after 24 hours with no run.";
    actions.push({ id: "remove", text: "Remove", look: "danger", ends_runs: true, confirm });
  }
  const tokensCard = {
    id: "tokens", title: "Address and tokens", who: "person",
    state: tokState, tag: tokTag, rev: String(w.multicaGen || 1),
    say: tokState === "done" ? "" : tokState === "failed" && !v.fault ? "Open the portal. The page Setup shows your step: Multica refused a token. Give a new token." : sayGive,
    lines: tokLines,
    fields: [
      { id: "address", label: "Address of the Multica backend", help: "The broker runs in a container: give the name or the IP address of the computer that runs Multica, not localhost.", value: v.address, placeholder: "multica.example.com:8080" },
      { id: "daemon_token", label: "Token for the daemon", help: "The runtime shows in the workspaces of the user of this token.", secret: true, placeholder: tokenHint(v.daemon_token) },
      { id: "broker_token", label: "Token for the broker", help: "The broker reads the issues and the agents, and answers in the issues.", secret: true, placeholder: tokenHint(v.broker_token) },
      { id: "app_url", label: "Web address of Multica (optional)", help: "The portal uses it for the links to your issues.", value: v.app_url, placeholder: "https://multica.example.com" },
    ],
    actions,
  };

  const runState = runSt.state || "todo";
  const runDetail = runSt.detail !== undefined ? runSt.detail : waits.detail;
  const runLines = [];
  if (runDetail) runLines.push({ text: runDetail, kind: runState === "failed" ? "error" : "" });
  if (runState === "failed" && tokState === "done") runLines.push({ text: "To give a different address or token, select “Change” in the step above.", kind: "sub" });
  const runtimeCard = {
    id: "runtime", title: "Runtime online", who: "groundcrew",
    state: runState, say: runState === "done" ? "" : runState === "running" ? sayAgain : "Look at the step Runtime online.",
    lines: runLines,
  };

  const issState = issSt.state || "todo";
  const issLines = [];
  if (issState === "done" || issState === "running") {
    issLines.push({ text: issSt.detail || (issState === "done" ? passed.detail : "A run of an issue is active.") });
  } else if (issState === "failed") {
    issLines.push({ text: issSt.detail || "The run failed.", kind: "error" }, { text: "Correct the cause. Then let the agent try the issue again.", kind: "sub" });
    if (/^https?:\/\//.test(v.app_url || "")) issLines.push({ text: "Open Multica", url: v.app_url });
  } else {
    issLines.push(
      { text: "In Multica, open the settings of an agent and select the runtime of Groundcrew.", kind: "step" },
      { text: "Give an issue to this agent. This row shows the result.", kind: "step" });
    if (/^https?:\/\//.test(v.app_url || "")) issLines.push({ text: "Open Multica", url: v.app_url });
  }
  const issueCard = {
    id: "first_issue", title: "First issue", who: "person",
    state: issState, say: issState === "done" ? "" : issState === "running" ? sayAgain : issState === "failed" ? "The run of the first issue failed." : sayIssue,
    lines: issLines,
  };

  return { name: "multica", title: "Multica", connected: true, runs: v.runs || 0, page: { cards: [tokensCard, runtimeCard, issueCard] }, agents: w.agents };
}

// act handles POST /api/platforms/multica/act matching MulticaPlatform.Act().
function act(w, json, fail) {
  const v = w.multica = w.multica || none();
  const more = w.onb.more = w.onb.more || {};
  const q = json(), f = q.fields || {};
  const field = (name, error) => ({ status: 400, body: { error, field: name } });
  const gen = String(w.multicaGen || 1);
  if (q.card !== "tokens") return fail(400, "unknown card");
  if (q.rev && q.rev !== gen) return { status: 409, body: { error: "The Multica settings changed. Look at them again.", stale: true } };
  const runs = w.runs || 0;
  const ends = q.action === "remove" || v.source === "file" || !!v.fault || (f.daemon_token && f.daemon_token !== w.daemonToken) || clean(f.address) !== v.address || clean(f.app_url) !== v.app_url;
  const busy = v.source && runs && ends && !q.force && { status: 409, body: { error: runs + (runs === 1 ? " run of a Multica task is active. This change ends it." : " runs of Multica tasks are active. This change ends them."), stale: true } };

  if (q.action === "remove") {
    w.removes = [...(w.removes || []), JSON.stringify(q)];
    if (busy) return busy;
    w.multica = w.multicaFiles || none();
    w.lastCheck = null;
    w.multicaGen = (w.multicaGen || 1) + 1;
    more.multica = states(todo, waits, todo);
    return { body: { text: "The Multica settings are removed." } };
  }
  if (q.action !== "save") return fail(400, "unknown action");
  if (!f.address) return field("address", "Give the address. Example: http://multica.example.com:8080");
  if (/localhost/.test(f.address)) return field("address", "The broker runs in a container. localhost is the container itself. Give the address of the computer that runs Multica.");
  const moved = v.source === "page" && !v.fault && new URL(clean(f.address)).origin !== new URL(v.address).origin;
  if (moved && !(f.daemon_token && f.broker_token)) return field(f.daemon_token ? "broker_token" : "daemon_token", "This is a different server. Type the two tokens again.");
  if (!f.daemon_token && !(v.source === "page" && v.daemon_token)) return field("daemon_token", "Give a token. There is no saved token.");
  if (!f.broker_token && !(v.source === "page" && v.broker_token)) return field("broker_token", "Give a token. There is no saved token.");
  if (/bad/.test(f.daemon_token || "")) return field("daemon_token", "Multica refused this token.");
  if (/bad/.test(f.broker_token || "")) return field("broker_token", "Multica refused this token.");
  if (busy) return busy;
  w.multica = view({ address: clean(f.address), app_url: clean(f.app_url) });
  w.daemonToken = f.daemon_token || w.daemonToken;
  w.lastCheck = w.saved || { daemon_user_same: true, workspaces: 1 };
  w.multicaGen = (w.multicaGen || 1) + 1;
  w.onb.parts = { ...w.onb.parts, multica: "yes" };
  more.multica = states(done, starts, todo);
  return { body: { text: "The Multica settings are saved." } };
}

async function checks({ world, check, expect, reload, full, focusId, flat, setupTab, onb, cutBoxes: cut, OUT }) {
  const w = () => world();
  const step = (p, id) => p.locator("#step-" + id);
  const now = async p => { await p.waitForSelector(".nowbar"); return flat(p.locator(".nowbar")); };
  const sizes = [["1200-light", { width: 1200, scheme: "light" }], ["1200-dark", { width: 1200, scheme: "dark" }], ["400-light", { width: 400, scheme: "light" }], ["400-dark", { width: 400, scheme: "dark" }]];
  const two = [sizes[0], sizes[3]];
  const on = (steps, more) => x => { onb("first-run-done", { parts: YES, more: { multica: steps } })(x); Object.assign(x, more); };
  const complete = on(states(done, online, passed), { multica: view() });
  const shot = async (p, name) => { const bad = await cut(p); expect(!bad.length, name + ": cut or wider than its box: " + bad.join(", ")); await full(p, name); };
  const post = async (p, id, path) => { await Promise.all([p.waitForResponse(r => r.url().endsWith(path) && r.request().method() !== "GET"), p.click("#" + id)]); await p.waitForTimeout(150); };
  const leaks = (p, text) => p.evaluate(t => {
    const out = [];
    if (document.documentElement.outerHTML.includes(t)) out.push("DOM");
    if ([...document.querySelectorAll("input,textarea")].some(e => e.value.includes(t))) out.push("field");
    if (portal.memory().includes(t)) out.push("variable");
    if (location.href.includes(t)) out.push("URL");
    if (JSON.stringify({ ...localStorage, ...sessionStorage }).includes(t)) out.push("storage");
    return out;
  }, text);
  const ACT = "/api/platforms/multica/act";
  const ADDR = "#pf-multica-tokens-address", DTOK = "#pf-multica-tokens-daemon_token", BTOK = "#pf-multica-tokens-broker_token", APP = "#pf-multica-tokens-app_url";
  const SAVE = "pf-multica-tokens-save", CHANGE = "pf-multica-tokens-change", CANCEL = "pf-multica-tokens-cancel", REMOVE = "pf-multica-tokens-remove", SURE = "pf-multica-tokens-sure", KEEP = "pf-multica-tokens-keep";
  const fill = async (p, daemon, broker) => { await p.fill(DTOK, daemon); await p.fill(BTOK, broker); };

  // -- The steps: drawn generically from /api/platforms cards --
  const samples = {
    form: [on(states(todo, waits, todo)), "Your step Multica: Address and tokens", "Settings 2",
      ["0 of 3 steps are done", "Not now", "Address of the Multica backend", "The runtime shows in the workspaces of the user of this token.", "The broker reads the issues and the agents, and answers in the issues.", "Web address of Multica (optional)", "Connect"], ["Not connected", "Waits", "Waits"]],
    starts: [on(states(done, starts, todo), { multica: view() }), "Runs Multica: Runtime online There is no step for you.", "Settings 1",
      ["1 of 3 steps are done", "http://multica.example.com:8080", "The Multica daemon starts.", "Change"], ["Connected", "Runs", "Waits"]],
    issue: [on(states(done, online, todo), { multica: view() }), "Your step Multica: First issue", "Settings 1",
      ["2 of 3 steps are done", online.detail, "In Multica, open the settings of an agent and select the runtime of Groundcrew.", "Open Multica", "multica.example.com"], ["Connected", "Done", "Your step"]],
    "issue-runs": [on(states(done, online, { state: "running", detail: "A run of an issue is active." }), { multica: view() }), "Runs Multica: First issue There is no step for you.", "Settings 1", ["A run of an issue is active."], ["Connected", "Done", "Runs"]],
    "issue-failed": [on(states(done, online, { state: "failed", detail: "The run ended with exit code 1. Open the issue in Multica to see the cause." }), { multica: view() }), "Failed Multica: First issue", "Settings 1",
      ["The run ended with exit code 1. Open the issue in Multica to see the cause.", "Then let the agent try the issue again.", "Open Multica"], ["Connected", "Done", "Failed"]],
    "token-refused": [on(states({ state: "failed", detail: refused + " Give a new token." }, { state: "failed", detail: refused + " Give a new token in the step above." }, todo), { multica: view() }), "Failed Multica: Address and tokens", "Settings 2",
      [refused + " Give a new token.", refused + " Give a new token in the step above.", "Connect"], ["Failed", "Failed", "Waits"]],
    "runtime-failed": [on(states(done, { state: "failed", detail: "The user of the daemon token is in no workspace." }, todo), { multica: view() }), "Failed Multica: Runtime online", "Settings 1",
      ["The user of the daemon token is in no workspace.", "To give a different address or token, select “Change” in the step above."], ["Connected", "Failed", "Waits"]],
    fault: [on(states({ state: "failed", detail: "The saved Multica settings cannot be used: the token is empty" }, waits, todo), { multica: view({ address: "", app_url: "", daemon_token: false, broker_token: false, fault: "the token is empty" }) }), "Failed Multica: Address and tokens", "Settings 2",
      ["The saved Multica settings cannot be used: the token is empty", "Connect"], ["Not usable", "Waits", "Waits"]],
  };
  for (const [name, [prep, top, tab, texts, tags]] of Object.entries(samples)) for (const [size, o] of name === "form" || name === "token-refused" ? sizes : two) await check("multica-" + name + "-" + size, "#settings/setup", { ...o, prep }, async (p, n) => {
    expect(await now(p) === top, n + ": the top line: " + await now(p));
    const t = await flat(p.locator("#page"));
    expect(await flat(setupTab(p)) === tab, n + ": the place Settings: " + await flat(setupTab(p)));
    for (const x of texts) expect(t.includes(x), n + ": no text “" + x + "” in: " + t);
    const steps = await p.evaluate(() => portal.client.getQueryData(["onboarding"]).steps.filter(st => st.part === "multica" && st.id !== "multica").map(st => st.id)), seen = [];
    for (const id of steps) seen.push(await step(p, id).locator(":scope > div > .tag").innerText());
    expect(seen.join() === tags.join(), n + ": the tags: " + seen.join());
    expect(await p.locator("#onb-no-multica").count() === (name === "form" ? 1 : 0), n + ": Not now");
    expect(!/undefined|null|\[object/.test(t), n + ": a bad text: " + t);
    await shot(p, n);
  });

  // The person starts the part, and the form comes with the focus on the part.
  await check("multica-start", "#settings/setup", { prep: onb("first-run-done", { more: { multica: states(todo, waits, todo) } }) }, async (p, n) => {
    await p.click("#onb-yes-multica");
    await p.waitForSelector(ADDR);
    expect(await focusId(p) === "step-multica", n + ": the focus: " + await focusId(p));
    await fill(p, "mul_sample-daemon", "mul_sample-broker");
    await p.click("#onb-no-multica");
    await p.waitForSelector("#onb-yes-multica");
    expect(await p.locator(ADDR).count() === 0, n + ": no form after Not now");
    expect(!(await leaks(p, "mul_sample")).length, n + ": after Not now, a token is in: " + await leaks(p, "mul_sample"));
  });

  // -- The form --
  await check("multica-connect", "#settings/setup", { width: 1200, prep: on(states(todo, waits, todo), { saved: { daemon_user_same: false, workspaces: 2 } }) }, async (p, n) => {
    const kinds = await p.evaluate(() => ["pf-multica-tokens-daemon_token", "pf-multica-tokens-broker_token"].map(id => document.getElementById(id).type + " " + document.getElementById(id).autocomplete).join());
    expect(kinds === "password off,password off", n + ": the token fields: " + kinds);
    const said = [];
    p.on("console", m => said.push(m.text()));
    await p.fill(ADDR, "multica.example.com:8080");
    await fill(p, "mul_sample-daemon", "mul_sample-broker");
    await p.evaluate(() => document.getElementById("pf-multica-tokens-broker_token").setSelectionRange(3, 5));
    await reload(p);
    const kept = await p.evaluate(() => ["pf-multica-tokens-address", "pf-multica-tokens-daemon_token", "pf-multica-tokens-broker_token"].map(id => document.getElementById(id).value).join() + " " + document.activeElement.id + " " + document.activeElement.selectionStart + "-" + document.activeElement.selectionEnd);
    expect(kept === "multica.example.com:8080,mul_sample-daemon,mul_sample-broker pf-multica-tokens-broker_token 3-5", n + ": after a reload: " + kept);
    let release; const held = new Promise(r => { release = r; });
    await p.route("**/api/platforms/multica/act", async r => { await held; await r.continue(); });
    await p.click("#" + SAVE);
    await p.waitForTimeout(100);
    expect(!(await leaks(p, "mul_sample")).length, n + ": during the check, a token is in: " + await leaks(p, "mul_sample"));
    expect(await p.locator("#" + SAVE).isDisabled() && await p.locator(DTOK).isDisabled() && (await flat(step(p, "multica_tokens"))).includes("Groundcrew checks the values with Multica."), n + ": the form waits");
    await full(p, n + "-waits");
    release();
    await p.waitForSelector("#" + CHANGE);
    await p.waitForTimeout(150);
    expect(w().calls.length === 1 && w().calls[0].startsWith(ACT + " ") && w().calls[0].includes('"card":"tokens"') && w().calls[0].includes('"action":"save"'), n + ": the request: " + w().calls.join());
    expect(!(await leaks(p, "mul_sample")).length && !said.join().includes("mul_sample"), n + ": after Connect, a token is in: " + await leaks(p, "mul_sample") + " " + said.join());
    expect((await flat(step(p, "multica_tokens"))).includes("The two tokens belong to different users of Multica. They have 2 workspaces in common."), n + ": the answer of the check: " + await flat(step(p, "multica_tokens")));
    expect(await focusId(p) === "step-multica_runtime", n + ": the focus: " + await focusId(p));
    await shot(p, n);
    await p.click("#" + CHANGE);
    expect(await p.inputValue(DTOK) === "" && await p.inputValue(ADDR) === "http://multica.example.com:8080" && await p.getAttribute(DTOK, "placeholder") === "The saved token stays, if empty" && await focusId(p) === "pf-multica-tokens-address", n + ": Change");
    await reload(p);
    expect(await p.locator(DTOK).count() === 1 && await focusId(p) === "pf-multica-tokens-address", n + ": the form stays open");
    await p.fill(DTOK, "mul_sample-daemon");
    await p.click("#" + CANCEL);
    expect(await focusId(p) === CHANGE && !(await leaks(p, "mul_sample")).length, n + ": Cancel: " + await focusId(p));
  });

  for (const [size, o] of two) await check("multica-refused-" + size, "#settings/setup", { ...o, prep: on(states(todo, waits, todo)) }, async (p, n) => {
    await p.fill(ADDR, "multica.example.com:8080");
    await fill(p, "mul_sample-good", "mul_sample-bad");
    await post(p, SAVE, ACT);
    const row = step(p, "multica_tokens"), t = await flat(row);
    expect(await p.innerText("#pf-multica-tokens-broker_token-error") === "Multica refused this token." && await p.getAttribute(BTOK, "aria-invalid") === "true" && await p.locator("#pf-multica-tokens-daemon_token-error").count() === 0, n + ": the error is at its field: " + t);
    expect(t.includes("Nothing is saved. Type the secrets again: this page does not keep a secret after sending.") && await focusId(p) === "pf-multica-tokens-broker_token", n + ": the text and the focus: " + t + " " + await focusId(p));
    expect(await p.inputValue(ADDR) === "multica.example.com:8080" && await p.inputValue(DTOK) === "" && !(await leaks(p, "mul_sample")).length, n + ": the address stays, a token does not: " + await leaks(p, "mul_sample"));
    await reload(p);
    expect(await p.locator("#pf-multica-tokens-broker_token-error").count() === 1 && await focusId(p) === "pf-multica-tokens-broker_token", n + ": the error and the focus stay");
    await shot(p, n);
    await p.fill(ADDR, "localhost:8080");
    await post(p, SAVE, ACT);
    expect((await p.innerText("#pf-multica-tokens-address-error")).startsWith("The broker runs in a container.") && await focusId(p) === "pf-multica-tokens-address" && await p.locator("#pf-multica-tokens-broker_token-error").count() === 0, n + ": the error of the address");
    await shot(p, n + "-address");
  });

  await check("multica-no-answer", "#settings/setup", { prep: on(states(todo, waits, todo)) }, async (p, n) => {
    await p.route("**/api/platforms/multica/act", r => r.fulfill({ status: 502, body: "{}" }));
    await p.fill(ADDR, "multica.example.com:8080");
    await fill(p, "mul_sample-daemon", "mul_sample-broker");
    await post(p, SAVE, ACT);
    const t = await flat(step(p, "multica_tokens"));
    expect(t.includes("The broker gave the status 502.") && t.includes("The page cannot tell if the change is saved. Type the secrets again") && !t.includes("Nothing is saved") && !(await leaks(p, "mul_sample")).length, n + ": " + t);
  });

  await check("multica-leave", "#settings/setup", { prep: on(states(todo, waits, todo)) }, async (p, n) => {
    await fill(p, "mul_sample-daemon", "mul_sample-broker");
    await p.click('nav[aria-label=Pages] a[href="#tasks"]:visible');
    await p.waitForSelector("text=Add the export button");
    expect(!(await leaks(p, "mul_sample")).length, n + ": the tokens go with the page: " + await leaks(p, "mul_sample"));
  });

  // A background check can end the failed step while the person types: the form, text and question stay.
  const refusedStep = more => on(states({ state: "failed", detail: refused + " Give a new token." }, { state: "failed", detail: refused }, todo), { multica: view(more) });
  for (const [end, after] of [["part", states(done, online, passed)], ["step", states(done, online, todo)]]) {
    await check("multica-typing-" + end, "#settings/setup", { width: 400, prep: refusedStep() }, async (p, n) => {
      expect(await p.locator("#" + CANCEL).count() === 0, n + ": no Cancel in a form that the step needs");
      await p.focus(DTOK);
      w().onb.more.multica = after;
      await reload(p);
      expect(await focusId(p) === "pf-multica-tokens-daemon_token", n + ": the focus with no text: " + await focusId(p));
      w().onb.more.multica = states({ state: "failed", detail: refused }, waits, todo);
      await reload(p);
      await p.fill(DTOK, "mul_sample-typed");
      w().onb.more.multica = after;
      await reload(p);
      expect(await p.locator(DTOK).count() === 1 && await p.inputValue(DTOK) === "mul_sample-typed" && await focusId(p) === "pf-multica-tokens-daemon_token", n + ": the form, the text and the focus stay: " + await focusId(p));
      await shot(p, n);
      await p.click("#" + CANCEL);
      expect(await focusId(p) === (end === "part" ? "step-multica" : CHANGE) && await p.locator(DTOK).count() === 0 && !(await leaks(p, "mul_sample")).length, n + ": Cancel closes the form");
    });
    await check("multica-typing-ask-" + end, "#settings/setup", { width: 400, prep: x => { refusedStep({ runs: 2 })(x); x.runs = 2; } }, async (p, n) => {
      await p.fill(DTOK, "mul_sample-typed");
      await p.click("#" + SAVE);
      expect(await focusId(p) === KEEP, n + ": the question is open");
      w().onb.more.multica = after;
      await reload(p);
      expect(await p.locator(".ask").count() === 1 && await focusId(p) === KEEP && await p.inputValue(DTOK) === "mul_sample-typed", n + ": the question stays open: " + await focusId(p));
      await post(p, SURE, ACT);
      expect(w().calls.length === 1 && w().calls[0].includes('"force":true') && w().calls[0].includes("mul_sample-typed") && !(await leaks(p, "mul_sample")).length, n + ": the second click: " + w().calls.join());
    });
  }

  // The note after a good save tells only what the broker found out.
  const notes = [[{ daemon_user_same: true, workspaces: 1 }, ""], [{ daemon_user_same: true, workspaces: 0 }, "The two tokens have no workspace in common."],
    [{ daemon_user_same: false, workspaces: 0 }, "The two tokens belong to different users of Multica. The two tokens have no workspace in common."], [{ daemon_user_same: false, workspaces: 1 }, "The two tokens belong to different users of Multica. They have 1 workspace in common."]];
  for (const [i, [saved, note]] of notes.entries()) await check("multica-note-" + i, "#settings/setup", { prep: on(states(todo, waits, todo), i ? { saved } : {}) }, async (p, n) => {
    await p.fill(ADDR, "multica.example.com:8080");
    await fill(p, "mul_sample-daemon", "mul_sample-broker");
    await post(p, SAVE, ACT);
    await p.waitForSelector("#" + CHANGE);
    const t = await flat(step(p, "multica_tokens"));
    expect(t.includes("http://multica.example.com:8080") && (!note || t.includes(note)), n + ": " + t);
  });

  await check("multica-no-hash", "", { prep: onb("github", { parts: YES, more: { multica: states(done, starts, todo) } }) }, async (p, n) => {
    await p.waitForSelector("#" + CHANGE, { timeout: 1500 }).catch(() => {});
    expect(await p.locator("#" + CHANGE).count() === 1, n + ": the page reads its data at once");
  });

  // -- A change that ends runs --
  const busyRuns = more => x => { complete(x); x.runs = 2; x.multica = view({ runs: 2, ...more }); };
  for (const [size, o] of two) await check("multica-runs-" + size, "#settings/platform", { ...o, prep: busyRuns() }, async (p, n) => {
    const s = p.locator("section", { has: p.locator("h2", { hasText: /^Multica$/ }) });
    await p.click("#" + CHANGE);
    await p.fill(DTOK, "mul_sample-daemon2");
    await reload(p);
    await p.click("#" + SAVE);
    expect(!w().calls.length && (await flat(s.locator(".ask"))) === "2 runs of Multica are active. This change ends them. End 2 runs and connect Keep" && await focusId(p) === KEEP, n + ": the question: " + await flat(s));
    await reload(p);
    expect(await s.locator(".ask").count() === 1 && await focusId(p) === KEEP && await p.inputValue(DTOK) === "mul_sample-daemon2", n + ": the question stays open");
    await shot(p, n);
    await p.keyboard.press("Escape");
    expect(await s.locator(".ask").count() === 0 && await focusId(p) === SAVE && await p.inputValue(DTOK) === "mul_sample-daemon2", n + ": Escape closes the question");
    await p.click("#" + SAVE);
    await post(p, SURE, ACT);
    expect(w().calls.length === 1 && w().calls[0].includes('"force":true') && !(await leaks(p, "mul_sample")).length, n + ": the second click: " + w().calls.join());
  });

  // A run that starts between the last read and the click: the broker refuses with 409.
  await check("multica-runs-late", "#settings/platform", { prep: x => { busyRuns()(x); x.multica.runs = 0; } }, async (p, n) => {
    await p.click("#" + CHANGE);
    await p.fill(DTOK, "mul_sample-daemon2");
    w().multica.runs = 2;
    await post(p, SAVE, ACT);
    const t = await flat(p.locator("#pf-sec-multica-tokens"));
    expect(t.includes("Not done: 2 runs of Multica tasks are active. This change ends them.") && t.includes("Type the secret again") && await focusId(p) === "pf-multica-tokens-daemon_token" && !(await leaks(p, "mul_sample")).length, n + ": the answer 409: " + t + " " + await focusId(p));
    await p.fill(DTOK, "mul_sample-daemon2");
    await p.click("#" + SAVE);
    expect(await p.innerText("#" + SURE) === "End 2 runs and connect", n + ": the next click asks");
  });

  // A different server without two tokens gets a field error from the broker.
  for (const [size, o] of two) await check("multica-other-server-" + size, "#settings/platform", { ...o, prep: x => { complete(x); x.multica = view({ runs: 0 }); } }, async (p, n) => {
    const text = "This is a different server. Type the two tokens again.";
    await p.click("#" + CHANGE);
    await p.fill(ADDR, "other.example.com:8080");
    await p.fill(APP, "https://new.example.com");
    await post(p, SAVE, ACT);
    expect(await p.innerText("#pf-multica-tokens-daemon_token-error") === text && await focusId(p) === "pf-multica-tokens-daemon_token", n + ": the text is at its field: " + await flat(p.locator("#pf-sec-multica-tokens")));
    expect(await p.inputValue(ADDR) === "other.example.com:8080" && await p.inputValue(APP) === "https://new.example.com", n + ": the form keeps the text");
    await shot(p, n);
    await fill(p, "mul_sample-daemon", "mul_sample-broker");
    await post(p, SAVE, ACT);
    expect(w().multica.address === "http://other.example.com:8080" && !(await leaks(p, "mul_sample")).length, n + ": the two tokens: " + w().calls.join());
  });

  await check("multica-remove-late", "#settings/platform", { prep: x => { busyRuns()(x); x.multica.runs = 0; } }, async (p, n) => {
    await p.click("#" + REMOVE);
    w().multica.runs = 2;
    await post(p, SURE, ACT);
    expect((await flat(p.locator("#pf-sec-multica-tokens"))).includes("Not done: 2 runs of Multica tasks are active. This change ends them."), n + ": the answer 409: " + await flat(p.locator("#pf-sec-multica-tokens")));
    await p.click("#" + REMOVE);
    expect(await p.innerText("#" + SURE) === "End 2 runs and remove", n + ": the next question has the number: " + await p.innerText("#" + SURE));
  });

  // -- The page Settings --
  const settings = {
    page: [complete, ["Address and tokens", "http://multica.example.com:8080", "Web address: https://multica.example.com", "Connected", "Change", "Remove"], true],
    file: [x => { onb("first-run-done", { files: ["multica"], parts: { macos: "no" }, more: { multica: states(done, online, passed) } })(x); x.multica = view({ source: "file", app_url: "", daemon_token: false }); }, ["From files", "The files of this installation (.env and secrets/) set up Multica.", "give the address and the two tokens", "Change"], true],
    none: [onb("first-run-done", {}), ["Address and tokens", "Not connected", "Connect"], false],
    fault: [x => { complete(x); x.multica = view({ address: "", app_url: "", daemon_token: false, broker_token: false, fault: "the token is empty" }); }, ["The saved Multica settings cannot be used: the token is empty", "Not usable", "Remove"], false],
  };
  for (const [name, [prep, texts, hasChange]] of Object.entries(settings)) for (const [size, o] of two) await check("multica-settings-" + name + "-" + size, "#settings/platform", { ...o, prep }, async (p, n) => {
    const s = p.locator("section", { has: p.locator("h2", { hasText: /^Multica$/ }) });
    await s.waitFor();
    const t = await flat(s);
    for (const x of texts) expect(t.includes(x), n + ": no text “" + x + "” in: " + t);
    expect(await p.locator("#" + REMOVE).count() === (["page", "fault"].includes(name) ? 1 : 0), n + ": Remove is only for the settings of the page");
    await s.screenshot({ path: `${OUT}/${n}.png` });
    if (hasChange) {
      await p.click("#" + CHANGE);
      expect(await focusId(p) === "pf-multica-tokens-address", n + ": the form has the focus");
      expect((await p.getAttribute(BTOK, "placeholder") === "The saved token stays, if empty") === (name === "page"), n + ": only a token of the page can stay");
      expect(!(await cut(p)).length, n + ": cut: " + (await cut(p)).join());
      await s.screenshot({ path: `${OUT}/${n}-form.png` });
    }
  });

  for (const [size, o] of two) await check("multica-remove-" + size, "#settings/platform", { ...o, prep: busyRuns() }, async (p, n) => {
    await p.click("#" + REMOVE);
    const ask = p.locator(".cardform .ask");
    expect(!w().calls.length && (await flat(ask)).startsWith("2 runs of Multica are active. This change ends them. Do you want to remove the settings of the page?") && await p.innerText("#" + SURE) === "End 2 runs and remove", n + ": the question: " + await flat(ask));
    await reload(p);
    expect(await ask.count() === 1 && await focusId(p) === KEEP, n + ": the question stays");
    await p.locator("section", { has: ask }).screenshot({ path: `${OUT}/${n}.png` });
    w().runs = w().multica.runs = 0;
    await reload(p);
    expect(await p.innerText("#" + SURE) === "Remove", n + ": the number of the runs: " + await p.innerText("#" + SURE));
    w().runs = w().multica.runs = 1;
    await reload(p);
    expect(await p.innerText("#" + SURE) === "End 1 run and remove", n + ": one run: " + await p.innerText("#" + SURE));
    await post(p, SURE, ACT);
    expect((w().removes || []).length === 1 && w().removes[0].includes('"force":true') && await p.locator(ADDR).count() === 1, n + ": the remove: " + (w().removes || []).join());
  });

  await check("multica-settings-error", "#settings/platform", { gives500: true, prep: x => { complete(x); x.multicaDown = 500; } }, async (p, n) => {
    await p.waitForSelector("text=The broker cannot read the platforms: the settings are not readable");
    w().multicaDown = 0;
    await reload(p);
    expect(await p.locator("#" + CHANGE).count() === 1, n + ": the section comes back");
  });

  // -- Files --
  for (const [size, o] of two) await check("multica-files-" + size, "#settings/setup", { ...o, prep: x => { onb("first-run-done", { files: ["multica"], parts: { macos: "no" }, more: { multica: states(done, online, todo) } })(x); x.multica = view({ source: "file" }); } }, async (p, n) => {
    const t = await flat(p.locator("#page"));
    expect(t.includes("The files of this installation set up this part. 2 of 3 steps are done") && await p.locator("#onb-no-multica").count() === 0, n + ": the part: " + t);
    await p.click("#" + CHANGE);
    expect((await flat(step(p, "multica_tokens"))).includes("Values that you save here are used in place of the files, all together: give the address and the two tokens."), n + ": the meaning of Change");
    await shot(p, n);
  });

  // -- The top line with two parts --
  await check("multica-two-parts", "#settings/setup", { width: 400, prep: x => { on(states(done, { state: "failed", detail: "Multica shows the runtime as offline." }, todo), { multica: view() })(x); x.onb.parts = { multica: "yes", macos: "yes" }; x.onb.more.macos = [{ id: "mac_added", state: "todo" }]; } }, async (p, n) => {
    expect(await now(p) === "Failed Multica: Runtime online Your step in the part A Mac for iOS tests: Add your Mac.", n + ": failed: " + await now(p));
    await shot(p, n);
    w().onb.more.multica[1] = { id: "multica_runtime", who: "groundcrew", ...starts };
    await reload(p);
    expect(await now(p) === "Runs Multica: Runtime online Your step in the part A Mac for iOS tests: Add your Mac.", n + ": running: " + await now(p));
  });

  // Multica is off: this is no step for the person.
  const noMultica = "Multica does not answer: the connection was refused.", retries = " Groundcrew tries it again.";
  for (const [state, detail, top] of [["failed", noMultica, "Failed Multica: Runtime online"], ["running", noMultica + retries, "Runs Multica: Runtime online There is no step for you."]]) {
    for (const [size, o] of two) await check("multica-off-" + state + "-" + size, "#settings/setup", { ...o, prep: x => { on(states(done, { state, detail }, passed), { multica: view() })(x); } }, async (p, n) => {
      expect(await now(p) === top, n + ": the top line: " + await now(p));
      expect((await setupTab(p).innerText()).trim() === "Settings", n + ": the place has no number: " + await setupTab(p).innerText());
      expect(await p.evaluate(() => portal.client.getQueryData(["onboarding"]).next) === "multica_runtime", n + ": next");
      const t = await flat(step(p, "multica_runtime"));
      expect(t.includes("Runtime online Groundcrew") && t.includes(state === "failed" ? "Failed" : "Runs") && t.includes(detail), n + ": the row: " + t);
      expect(!/Your step|Setup is complete/.test(await flat(p.locator("#page"))), n + ": a step for the person: " + await flat(p.locator("#page")));
      await shot(p, n);
      await p.click('nav[aria-label=Pages] a[href="#tasks"]:visible');
      await p.waitForSelector("text=Add the export button");
      expect(await p.locator(".nowbar").count() === 0, n + ": no notice on the other pages");
    });
  }
  // -- All parts are complete --
  const ready = "Done Setup is complete. After an update, this page shows what is old. How to give a task", onlyCore = "Done The core part is complete.";
  const ends = { done: [complete, ready], skipped: [onb("first-run-done", { parts: { multica: "no", macos: "no" } }), ready],
    files: [onb("first-run-done", { files: ["multica", "macos"], more: { multica: states(done, online, passed) } }), ready],
    started: [onb("first-run-done", { parts: { multica: "no", macos: "yes" } }), onlyCore] };
  for (const [name, [prep, top]] of Object.entries(ends)) for (const [size, o] of name === "done" ? sizes : [sizes[3]]) await check("setup-complete-" + name + "-" + size, "#settings/setup", { ...o, prep }, async (p, n) => {
    expect(await now(p) === top, n + ": the top line: " + await now(p));
    await shot(p, n);
    if (top === onlyCore) return;
    await p.evaluate(() => { window.bar = document.querySelector(".nowbar"); });
    await p.focus("#onb-start");
    await reload(p);
    expect(await focusId(p) === "onb-start" && await p.evaluate(() => window.bar === document.querySelector(".nowbar") && window.bar.getAttribute("role") === "status"), n + ": the line and the focus stay");
    await p.click("#onb-start");
    await p.waitForSelector("dialog[open] #task-prompt");
  });
}

module.exports = { platform, act, checks, states, view };
