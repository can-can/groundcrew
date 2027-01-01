// The checks of the Macs on the pages Setup and Machines, and the fake answers of the
// broker for them. run.js uses this file: it gives api the requests for /api/macs,
// it asks onb and stateMacs for the Macs of a check, and it calls checks with its
// helpers. A check that sets w.macs uses these Macs; the other checks have none.
const fs = require("fs");

const at = min => new Date(Date.parse("2026-12-09T08:00:00Z") + min * 60000).toISOString();
const ADDRESS = "192.168.1.20", CODE = "K7QF-2M9D";
const command = (address, code, file = "join.sh") => "curl -q --noproxy '*' -fsSk --pinnedpubkey 'sha256//" + "A".repeat(43) + "=' https://" + address + ":8093/" + file + " | bash -s -- " + code;
const ids = ["mac_added", "mac_agent", "mac_online", "mac_image", "mac_first_job", "mac_first_test"];
const doers = ["person", "terminal", "groundcrew", "groundcrew", "groundcrew", "groundcrew"];
const steps = rows => rows.map((x, i) => ({ id: ids[i], who: doers[i], state: "todo", ...x }));
const noCheck = "Groundcrew did not check this Mac, because it was here before. To start the check, select \"Start the check\" on the page Machines.";
const tooOld = "The host agent on this Mac is too old to tell the state of the VM image. ";
const away = "The Mac is not connected. ";
const passed = "The sample test plan passed: 1 UI test and 1 flow, 3 min 12 s.";
const output = ["== run the sample test plan", "xcodebuild: error: Unable to find a device that matches the provided destination specifier in the project groundcrewcheck", "The app did not start in 60 s."].join("\n");
// The steps of a Mac, with the texts of the broker.
const stages = {
  waits: () => [{ state: "todo" }],
  joined: () => [{ state: "running", detail: "The Mac used its join code. Groundcrew waits for the host agent. If the command on the Mac failed, run it again with a new code." }],
  away: () => [{ state: "done" }, { state: "running", detail: away + "Make sure that it is on, that it does not sleep and that it has a network connection." }],
  image: () => [{ state: "done" }, "on", { state: "running", detail: "38 min. Now: the tools are installed in the image." }],
  "image-failed": () => [{ state: "done" }, "on", { state: "failed", detail: "The build of the VM image failed: the disk of the Mac has 40 GB of free space. 150 GB are necessary." }],
  old: () => [{ state: "done" }, "on", { state: "failed", detail: tooOld + "Update the host agent with a new join command for this Mac, or start the first job." }],
  job: () => [{ state: "done" }, "on", { state: "done", detail: "The VM image is there." }, { state: "running", detail: "xcodebuild -version" }],
  "test-failed": () => [{ state: "done" }, "on", { state: "done", detail: "The VM image is there." }, { state: "done", detail: "The job xcodebuild -version passed." }, { state: "failed", detail: "The sample test plan failed: exit code 1.", output }],
  done: () => [{ state: "done" }, "on", { state: "done", detail: "The VM image is there." }, { state: "done", detail: "The job xcodebuild -version passed." }, { state: "done", detail: passed }],
  unchecked: () => [{ state: "done" }, "on", { state: "done", detail: noCheck }, { state: "done", detail: noCheck }, { state: "done", detail: noCheck }],
};
const zero = { cpu: 0, memory_mb: 0, disk_gb: 0, jobs: 0, plans: 0, lanes: 0 };
// mac gives a Mac of the list in one stage.
function mac(name, stage, more) {
  const m = { name, env: false, saved: true, address: ADDRESS, agents: ["codex"], limits: { ...zero }, base: { ...zero, memory_mb: 8192 }, film: stage === "done" ? at(-5) : null, old_agent: stage === "old", code_until: null, ...more };
  const wait = [{ detail: "An hour or more." }, { detail: "xcodebuild -version" }, { detail: "The sample test plan." }];
  const own = stages[stage]().map(x => x === "on" ? { state: "done", detail: name + " is online." } : x);
  while (own.length < 2) own.push({});
  m.steps = steps([m.agents.length || m.env ? { state: "done", detail: name + ". Agents that can send macOS jobs: " + (m.agents.join(", ") || "all") + "." } : { state: "todo", detail: "No agent can use the Mac " + name + "." }, ...own, ...wait.slice(own.length - 2)]);
  return m;
}
// linux gives a Linux machine: the same entry with four steps and the words of the
// broker for it.
const forOS = t => t && t.replace(/macOS/g, "Linux").replace(/\bMac\b/g, "Linux machine").replace("xcodebuild -version", "docker version");
function linux(name, stage, more) {
  const m = mac(name, stage, { agents: ["codex"], ...more, os: "linux", film: null });
  m.steps = m.steps.filter(s => !["mac_image", "mac_first_test"].includes(s.id)).map(s => ({ ...s, detail: forOS(s.detail) }));
  return m;
}
const setStage = (m, stage, more) => Object.assign(m, (m.os ? linux : mac)(m.name, stage, { ...m, film: stage === "done" ? at(-5) : null, old_agent: stage === "old", ...more }));
// used: the Mac used its join code.
const used = m => { m.code_until = null; };
const list = (...macs) => ({ env_agents: [], macs });
const closed = m => m.steps.every(s => s.state === "done");
// onb gives the onboarding of the world w with the steps of its Macs.
function onb(w) {
  if (!w.macs) return w.onb;
  const l = w.macs.macs.filter(x => !x.os), m = l.find(x => !closed(x)) || l.find(x => x.film) || l[0];
  return { ...w.onb, addresses: w.addresses || [ADDRESS, "10.0.0.5"], mac: m ? { name: m.name, film: !!m.film } : null, more: { ...w.onb.more, macos: m ? m.steps : steps([{}, {}, {}, {}, {}, {}]) } };
}
// stateMacs gives the Macs for the state of the page.
const stateMacs = w => w.macs.macs.map(m => ({ name: m.name, os: m.os, online: m.steps[1].state === "done" && m.steps[2].detail === m.name + " is online.", busy: false, vm_on: false, places: 1, asks: m.asks, jobs: (w.macJobs || {})[m.name] || [], steps: m.steps.slice(3), film: !!m.film,
  note: m.no_image ? { no_image: true } : {} }));

let film = null;
// api answers as the broker.
function api(w, p, method, json, fail) {
  if (p === "/api/macs" && method === "GET") return w.macsDown ? fail(500, "the list is not readable") : { body: w.macs ? { ...w.macs, macs: w.macs.macs.map(m => ({ ...m, code_until: w.now && m.code_until <= w.now ? null : m.code_until })) } : list() };
  const l = w.macs = w.macs || list(), q = json();
  const make = (m, address) => { m.address = address || m.address; w.made = (w.made || 0) + 1; m.code_until = w.until || at(30); return { body: { name: m.name, address: m.address, command: command(m.address, CODE + (w.made > 1 ? w.made : ""), m.os ? "join-linux.sh" : undefined), until: m.code_until } }; };
  if (p === "/api/macs") {
    if (l.macs.some(m => m.name === q.name && m.saved)) return fail(409, "The Mac " + q.name + " is in the list already. Make a new code for it, or use a different name.");
    if (w.macFault) return fail(...w.macFault);
    const m = (q.os ? linux : mac)(q.name, "waits", { agents: q.agents });
    l.macs.push(m);
    return make(m, q.address);
  }
  const [, name, act] = p.match(/^\/api\/macs\/([^/]+)(?:\/(.*))?$/), m = l.macs.find(x => x.name === name);
  if (act === "film") return m && m.film && film && !w.noFilm ? { film } : fail(404, "There is no film of this Mac.");
  if (!m) return fail(404, "The list has no Mac " + name + ". Add it in the portal first.");
  const allow = /^allow\/(.*)$/.exec(act || "");
  if (allow) {
    if (!(m.asks || []).some(a => a.id === allow[1])) return fail(409, name + " does not ask now. Look at the page again.");
    m.asks = undefined;
    m.steps[2].detail = name + " is online.";
    return {};
  }
  if (act === "code") return w.macFault ? fail(...w.macFault) : make(m, q.address);
  if (act === "check") {
    if (w.macFault) return fail(...w.macFault);
    setStage(m, { image: "image", job: "job", test: "job" }[q.step]);
    return { status: 202 };
  }
  if (method === "DELETE") {
    if (w.macFault) return fail(...w.macFault);
    if (m.env) Object.assign(m, { saved: false, agents: [], limits: { ...zero }, code_until: null }); else l.macs = l.macs.filter(x => x !== m);
    return {};
  }
  if (w.macFault) return fail(...w.macFault);
  const { agents, ...limits } = q;
  Object.assign(m, { agents, saved: true, limits: { ...zero, ...limits } });
  m.steps[0] = (m.os ? linux : mac)(m.name, "waits", m).steps[0];
  return {};
}

async function checks({ world, b, check, expect, reload, holdRead, full, focusId, focusSet, setupTab, onb: sample, cutBoxes, need, flat, job, PORT, OUT }) {
  const w = () => world();
  // A film that the browser of the checks can show: a record of a page. The folder of the
  // pictures is the same for all parts of the checks, so the film has a folder of its own.
  const filmDir = fs.mkdtempSync(require("os").tmpdir() + "/film-");
  const c = await b.newContext({ viewport: { width: 180, height: 320 }, recordVideo: { dir: filmDir, size: { width: 180, height: 320 } } });
  const fp = await c.newPage();
  await fp.setContent("<body style='background:#12694a;color:#fff;font:20px sans-serif'>Tapped 1");
  await fp.waitForTimeout(3000);
  await c.close();
  film = fs.readFileSync(await fp.video().path());
  fs.rmSync(filmDir, { recursive: true });

  const step = (p, id) => p.locator("#step-" + id);
  const now = async p => { await p.waitForSelector(".nowbar"); return flat(p.locator(".nowbar")); };
  const hashOf = { setup: "#settings/setup", macs: "#machines" };
  const sizes = [["1200-light", { width: 1200, scheme: "light" }], ["1200-dark", { width: 1200, scheme: "dark" }], ["400-light", { width: 400, scheme: "light" }], ["400-dark", { width: 400, scheme: "dark" }]];
  const two = [sizes[0], sizes[3]];
  // on gives the state of one check: the person said yes to the part of the Mac.
  const on = (l, more) => x => { sample("first-run-done", { parts: { multica: "no", macos: "yes" } })(x); Object.assign(x, { macs: l() }, more); };
  const one = (stage, more) => () => list(mac("mini-1", stage, more));
  const shot = async (p, name) => {
    const bad = await cutBoxes(p);
    expect(!bad.length, name + ": cut or wider than its box: " + bad.join(", "));
    const small = await p.evaluate(() => [...document.querySelectorAll("#page *")].filter(e => [...e.childNodes].some(n => n.nodeType === 3 && n.textContent.trim()) && e.getClientRects().length && !e.closest(".doer") && parseFloat(getComputedStyle(e).fontSize) < 12).map(e => e.tagName + "." + e.className));
    expect(!small.length, name + ": text below 12 px: " + small.join(", "));
    const mains = await p.locator("#page section:has(#step-macos) button.main, #page .mach button.main, dialog[open] button.main").count();
    expect(mains < 2, name + ": " + mains + " main buttons");
    await full(p, name);
  };
  // leaks gives the places that must not have the join code.
  const leaks = (p, text) => p.evaluate(t => {
    const out = [];
    if ([...document.querySelectorAll("input,textarea")].some(e => e.value.includes(t))) out.push("field");
    if ([...document.querySelectorAll("*")].some(e => [...e.attributes].some(a => a.value.includes(t)))) out.push("attribute");
    if ((location.href + document.title).includes(t)) out.push("URL or title");
    if (JSON.stringify({ ...localStorage, ...sessionStorage }).includes(t)) out.push("storage");
    if (portal.memory("codes").includes(t)) out.push("variable");
    return out;
  }, text);
  const shown = async (p, text) => (await p.content()).includes(text);
  // settle waits for the end of the action and of the read after it, also on a slow computer.
  const settle = async p => { await p.waitForFunction(() => portal.settled()); await focusSet(p); await p.waitForTimeout(150); };
  // saidOnce: an error stays the same element through each new draw, so a screen
  // reader says it one time.
  const saidOnce = async (p, sel) => {
    await p.evaluate(x => { window.said = document.querySelector(x); }, sel);
    await reload(p);
    return p.evaluate(x => { const e = document.querySelector(x); return !!e && e === window.said && e.getAttribute("role") === "alert" && !!e.textContent; }, sel);
  };
  const noAnswer = "The broker gave no answer, so the page cannot tell if the change is done.";

  // -- The steps on the page Setup: the page and the JSON agree --
  const title = "A Mac for iOS tests";
  const samples = {
    "no-mac": [list, "Your step Add your Mac.", "Settings 2", ["0 of 6 steps are done", "Not now", "Name of the Mac", "Agents that can send macOS jobs", "Claude Code", "Codex", "Address of the Docker host", "Other addresses of this computer: 10.0.0.5.", "Add the Mac"], ["Your step", "Waits", "Waits", "Waits", "Waits", "Waits"]],
    "no-agent": [one("waits", { agents: [] }), "Your step Select the agents that can use the Mac mini-1.", "Settings 2", ["No agent can use the Mac mini-1.", "Save"], ["Your step", "Waits", "Waits", "Waits", "Waits", "Waits"]],
    "join-no-command": [one("waits"), "Your step Run one command on the Mac. The page continues when the Mac connects.", "Settings 1", ["1 of 6 steps are done", "mini-1. Agents that can send macOS jobs: codex.", "On the Mac, as the user who will own the VMs.", "The page shows a join command only one time", "New code"], ["Done", "Your step", "Waits", "Waits", "Waits", "Waits"]],
    joined: [one("joined"), "Runs Groundcrew waits for the host agent of the Mac. The page continues when the Mac connects.", "Settings", ["If the command on the Mac failed, run it again with a new code.", "New code"], ["Done", "Runs", "Waits", "Waits", "Waits", "Waits"]],
    away: [one("away"), "Runs Groundcrew waits for the Mac mini-1. Make sure that the Mac is on and that it does not sleep.", "Settings", ["2 of 6 steps are done", away], ["Done", "Done", "Runs", "Waits", "Waits", "Waits"]],
    image: [one("image"), "Runs The VM image builds. There is no step for you. You can close this page. The build continues on the Mac.", "Settings", ["3 of 6 steps are done", "3 steps", "Name and agents (mini-1, Codex), join command, Mac online", "38 min. Now: the tools are installed in the image."], [null, null, null, "Runs", "Waits", "Waits"]],
    "image-failed": [one("image-failed"), "Failed Look at the part " + title + ".", "Settings 1", ["150 GB are necessary.", "Try again"], [null, null, null, "Failed", "Waits", "Waits"]],
    old: [one("old"), "Failed Look at the part " + title + ".", "Settings 1", ["Update the host agent with a new join command", "New code", "Start the first job"], [null, null, null, "Failed", "Waits", "Waits"]],
    job: [one("job"), "Runs The first job runs on the Mac. There is no step for you.", "Settings", ["4 of 6 steps are done", "The VM image is there."], [null, null, null, "Done", "Runs", "Waits"]],
    "test-failed": [one("test-failed"), "Failed Look at the part " + title + ".", "Settings 1", ["The sample test plan failed: exit code 1.", "The app did not start in 60 s.", "Try again"], [null, null, null, "Done", "Done", "Failed"]],
    done: [one("done"), "Done Setup is complete. After an update, this page shows what is old. How to give a task", "Settings", ["mini-1 is online. " + passed, "The film is of the check on Dec 9 at "], null],
  };
  for (const [name, [l, top, tab, texts, tags]] of Object.entries(samples)) for (const [size, o] of sizes) await check("mac-" + name + "-" + size, "#settings/setup", { ...o, prep: on(l) }, async (p, n) => {
    expect(await now(p) === top, n + ": the top line: " + await now(p));
    const t = await flat(p.locator("#page"));
    expect(await flat(setupTab(p)) === tab, n + ": the place Settings: " + await flat(setupTab(p)));
    for (const x of texts) expect(t.includes(x), n + ": no text “" + x + "” in: " + t);
    const json = await p.evaluate(async () => (await (await fetch("api/onboarding")).json()).steps.filter(s => s.part === "macos" && s.id !== "macos"));
    const words = { done: "Done", running: "Runs", failed: "Failed" }, open = json.find(s => s.state !== "done");
    for (const [i, id] of ids.entries()) {
      const row = step(p, id), want = tags && tags[i], s = json[i];
      expect(await row.count() === (want ? 1 : 0), n + ": the row " + id);
      if (!want) continue;
      const seen = await row.locator(":scope > div > .tag").innerText();
      expect(seen === want && seen === (words[s.state] || (s === open ? "Your step" : "Waits")), n + ": the tag of " + id + ": " + seen);
    }
    // The broker refuses "Not now" while there is a Mac.
    expect(await p.locator("#onb-no-macos").count() === (name === "no-mac" ? 1 : 0), n + ": Not now");
    expect(!/undefined|null|\[object/.test(t), n + ": a bad text: " + t);
    if (name === "joined") expect(!t.includes("On the Mac, as") && await p.locator("#page section button.main").count() === 0, n + ": no step for the person now");
    if (name === "done") await p.waitForFunction(() => document.querySelector("video").readyState > 0);
    await shot(p, n);
  });
  // The number on the other pages is the same.
  for (const [stage, n] of [["waits", 1], ["image", 0], ["test-failed", 1], ["done", 0]]) await check("mac-notice-" + stage, "#now", { prep: on(one(stage)) }, async (p, name) => {
    await p.waitForSelector(".needs");
    expect(await need(p, "setup").count() === n && (!n || (await flat(need(p, "setup"))).startsWith("Setup: 1 step waits for you")), name + ": the box “Needs you”: " + await flat(p.locator("#page")));
  });
  // A step in a different part comes with a step that only Groundcrew does.
  await check("mac-image-and-multica", "#settings/setup", { width: 1200, prep: x => { on(one("image"))(x); x.onb.parts = { multica: "yes", macos: "yes" }; x.onb.partList = ["macos", "multica"]; x.onb.more = { multica: [{ id: "multica_tokens", state: "todo" }] }; } }, async (p, n) => {
    expect(await now(p) === "Runs The VM image builds. Your step in the part Multica: Address and tokens", n + ": the top line: " + await now(p));
  });
  await check("mac-files-unchecked", "#settings/setup", { width: 400, prep: x => { on(one("unchecked", { env: true, saved: false, agents: [] }))(x); x.onb.parts = { multica: "no" }; x.onb.files = ["macos"]; } }, async (p, n) => {
    const t = await flat(step(p, "macos"));
    expect(t.includes("The files of this installation set up this part.") && t.includes(noCheck) && await p.locator("video").count() === 0, n + ": the row: " + t);
    expect((await now(p)).startsWith("Done Setup is complete.") && await flat(setupTab(p)) === "Settings", n + ": complete: " + await now(p));
    await shot(p, n);
  });
  // Yes with no Mac, and a last Mac that is removed.
  await check("mac-yes-then-removed", "#settings/setup", { width: 1200, prep: x => { on(list)(x); x.onb.parts = { multica: "no" }; } }, async (p, n) => {
    expect((await flat(step(p, "macos"))).startsWith(title + " An agent sends a test plan and gets a report with films. You need an Apple silicon Mac with Tart and 150 GB of free disk space. The first build takes an hour or more."), n + ": the card");
    await p.click("#onb-yes-macos");
    await p.waitForSelector("#mac-name");
    expect(await focusId(p) === "step-macos" && await flat(setupTab(p)) === "Settings 2", n + ": after the yes: " + await focusId(p));
    await p.fill("#mac-name", "mini-9");
    await p.click("#onb-no-macos");
    await p.waitForSelector("#onb-yes-macos");
    await p.click("#onb-yes-macos");
    await p.waitForSelector("#mac-name");
    expect(await p.inputValue("#mac-name") === "", n + ": Not now closes the form");
    w().macs = one("done")();
    await reload(p);
    expect((await now(p)).startsWith("Done Setup is complete."), n + ": complete");
    w().macs = list();
    await reload(p);
    expect(await now(p) === "Your step Add your Mac." && await flat(setupTab(p)) === "Settings 2" && await p.locator("#mac-name").count() === 1, n + ": the last Mac is removed: " + await now(p));
  });

  // The page proposes the address that the person uses. On the Docker host itself,
  // that is the first address of the broker.
  await check("mac-address", "#settings/setup", { ...sizes[0][1], prep: on(list, { addresses: [ADDRESS, "10.0.0.5"] }) }, async (p, n) => {
    // The unit tests of the portal have the other hosts (hostAddresses).
    expect(await p.inputValue("#mac-address") === ADDRESS && (await flat(step(p, "mac_added"))).includes("Other addresses of this computer: 10.0.0.5."), n + ": the address on the Docker host: " + await p.inputValue("#mac-address"));
    expect((await flat(step(p, "mac_added"))).includes("With GC_MACOS_BIND=127.0.0.1 in .env, no other computer can connect."), n + ": the text about GC_MACOS_BIND");
    w().addresses = [];
    await reload(p);
    expect(await p.inputValue("#mac-address") === "" && !(await flat(step(p, "mac_added"))).includes("Other addresses"), n + ": no address: " + await p.inputValue("#mac-address"));
    // The page from a different address of the Docker host.
    w().addresses = [ADDRESS];
    const host = require("os").hostname();
    await p.goto("http://" + host + ":" + PORT + "/#settings/setup");
    await p.waitForSelector("#mac-address");
    expect(await p.inputValue("#mac-address") === host && (await flat(step(p, "mac_added"))).includes("Other addresses of this computer: " + ADDRESS + "."), n + ": the host of the address bar: " + await p.inputValue("#mac-address"));
  });

  // -- Add a Mac --
  for (const [size, o] of sizes) await check("mac-add-" + size, "#settings/setup", { ...o, prep: on(list) }, async (p, n) => {
    const said = [], asked = [];
    p.on("console", m => said.push(m.text()));
    p.on("request", r => asked.push(r.url()));
    expect(await p.inputValue("#mac-address") === ADDRESS, n + ": the address of the Docker host");
    // The keyboard is sufficient, and a new draw keeps the text, the choice and the focus.
    await p.focus("#mac-name");
    await p.keyboard.type("mini-1");
    await p.evaluate(() => document.getElementById("mac-name").setSelectionRange(2, 4));
    await reload(p);
    expect(await p.inputValue("#mac-name") === "mini-1" && await p.evaluate(() => document.activeElement.id + document.activeElement.selectionStart + document.activeElement.selectionEnd) === "mac-name24", n + ": the text and the cursor stay");
    await p.keyboard.press("Tab");
    await p.keyboard.press("Tab");
    await p.keyboard.press("Space");
    await reload(p);
    expect(await focusId(p) === "mac-agent-codex" && await p.isChecked("#mac-agent-codex") && !(await p.isChecked("#mac-agent-claude")), n + ": the agent stays selected: " + await focusId(p));
    if (o.width === 400) for (const id of ["mac-save", "mac-name", "mac-address"]) expect((await p.locator("#" + id).boundingBox()).height >= 34, n + ": the height of " + id);
    if (o.width === 400) expect((await p.locator("label:has(#mac-agent-codex)").boundingBox()).height >= 40, n + ": the height of an agent");
    await p.click("#mac-save");
    await p.waitForSelector("#mac-copy-mini-1");
    await settle(p);
    expect(w().calls.join() === '/api/macs {"name":"mini-1","agents":["codex"],"address":"' + ADDRESS + '"}', n + ": the request: " + w().calls.join());
    const row = await flat(step(p, "mac_agent"));
    expect(row.includes("On the Mac, as the user who will own the VMs.") && row.includes(command(ADDRESS, CODE)) && /The code ends at \d\d:\d\d\./.test(row) && row.includes("The code works one time, for 30 minutes. The command installs the host agent as a service of your user. It needs no admin password. macOS can ask one permission question."), n + ": the command: " + row);
    expect(await now(p) === "Your step Run one command on the Mac. The page continues when the Mac connects." && await flat(setupTab(p)) === "Settings 1" && await focusId(p) === "mac-copy-mini-1", n + ": the next step: " + await now(p) + " " + await focusId(p));
    // The code is a secret: it is only in the command.
    expect(!(await leaks(p, CODE)).length && !said.concat(asked).join().includes(CODE), n + ": the code is in: " + await leaks(p, CODE));
    await shot(p, n);
    // The command stays on a different page and comes back. The sign-out ends it.
    await p.click('nav[aria-label=Pages] a[href="#machines"]:visible');
    await p.waitForSelector("#mac-copy-mini-1");
    await p.click('nav[aria-label=Pages] a[href="#settings"]:visible');
    await p.waitForSelector("#mac-copy-mini-1");
    // The Mac joins: the code was used, so it goes.
    setStage(w().macs.macs[0], "joined");
    used(w().macs.macs[0]);
    await reload(p);
    expect(!(await shown(p, CODE)), n + ": the code goes when the Mac used it");
  });
  // A read that started before the save has the old list. It does not remove the new command.
  await check("mac-add-old-read", "#settings/setup", { width: 1200, prep: on(list) }, async (p, n) => {
    await p.fill("#mac-name", "mini-1");
    await p.check("#mac-agent-claude");
    const release = await holdRead(p);
    await Promise.all([p.waitForResponse(r => r.request().method() === "POST" && r.url().endsWith("/api/macs")), p.click("#mac-save")]);
    release();
    await p.waitForSelector("#mac-copy-mini-1");
    await settle(p);
    expect(await shown(p, CODE), n + ": the command stays");
  });
  // The list of the machines can come before the state: the page has the old time then.
  await check("mac-code-ends-list-first", "#settings/setup", { width: 1200, prep: on(list) }, async (p, n) => {
    await p.fill("#mac-name", "mini-1");
    await p.check("#mac-agent-claude");
    await p.click("#mac-save");
    await p.waitForSelector("#mac-copy-mini-1");
    await reload(p);
    w().now = at(31);
    const release = await holdRead(p);
    release();
    await settle(p);
    const t = await flat(step(p, "mac_agent"));
    expect(t.includes("The join code ended. Make a new one.") && !(await shown(p, CODE)), n + ": an old code: " + t);
  });
  await check("mac-code-ends", "#settings/setup", { width: 400, scheme: "dark", prep: on(list) }, async (p, n) => {
    await p.fill("#mac-name", "mini-1");
    await p.check("#mac-agent-claude");
    await p.press("#mac-name", "Enter");
    await settle(p);
    expect(w().calls.length === 1, n + ": Enter sends the form");
    await p.waitForSelector("#mac-copy-mini-1");
    w().now = at(31);
    await reload(p);
    const t = await flat(step(p, "mac_agent"));
    expect(t.includes("The join code ended. Make a new one.") && !(await shown(p, CODE)) && await p.locator("#mac-copy-mini-1").count() === 0, n + ": an old code: " + t);
    await shot(p, n);
    w().until = at(61);
    await p.fill("#mac-to-mini-1", "docker.example.com");
    await reload(p);
    await p.click("#mac-code-mini-1");
    await p.waitForSelector("#mac-copy-mini-1");
    await settle(p);
    expect(w().calls[1] === '/api/macs/mini-1/code {"address":"docker.example.com"}' && (await flat(step(p, "mac_agent"))).includes("https://docker.example.com:8093/join.sh"), n + ": New code: " + w().calls[1]);
    // The codes end also when the broker starts again, and at the sign-out.
    w().started = at(32);
    await reload(p);
    expect(!(await shown(p, CODE)) && (await flat(step(p, "mac_agent"))).includes("The join code ended."), n + ": a new start of the broker ends the code");
    await p.click("#mac-code-mini-1");
    await p.waitForSelector("#mac-copy-mini-1");
    await p.evaluate(() => { location.hash = "#settings/browsers"; });
    await p.click("#sign-out-here");
    await p.waitForSelector("#signin-form:visible");
    expect(!(await shown(p, CODE)) && !(await p.evaluate(() => portal.memory())).includes(CODE), n + ": the sign-out ends the code");
  });
  // The Mac used its old code between the last read and the click on New code. The
  // new command is still good.
  await check("mac-new-code-late", "#settings/setup", { width: 1200, prep: on(one("waits")) }, async (p, n) => {
    setStage(w().macs.macs[0], "joined");
    await p.click("#mac-code-mini-1");
    await p.waitForSelector("#mac-copy-mini-1");
    await reload(p);
    expect(await shown(p, CODE), n + ": the new command stays");
    // No answer: the broker made a new code, so the command on the page is dead.
    w().until = at(31);
    await p.route("**/api/macs/mini-1/code", async r => { await r.fetch(); return r.fulfill({ status: 502, body: "" }); });
    await p.click("#mac-code-mini-1");
    await settle(p);
    expect(!(await shown(p, CODE)) && (await flat(step(p, "mac_agent"))).includes(noAnswer) && await focusId(p) === "mac-code-mini-1", n + ": the old command goes: " + await flat(step(p, "mac_agent")));
    // No answer, and the broker made no code: the command is still good.
    await p.unroute("**/api/macs/mini-1/code");
    await p.click("#mac-code-mini-1");
    await p.waitForSelector("#mac-copy-mini-1");
    await p.route("**/api/macs/mini-1/code", r => r.fulfill({ status: 502, body: "" }));
    await p.click("#mac-code-mini-1");
    await settle(p);
    expect(await shown(p, CODE), n + ": a command that is still good stays");
  });
  await check("mac-copy-by-hand", "#settings/setup", { width: 1200, prep: on(list) }, async (p, n) => {
    await p.fill("#mac-name", "mini-1");
    await p.check("#mac-agent-claude");
    await p.click("#mac-save");
    await p.waitForSelector("#mac-copy-mini-1");
    await p.evaluate(() => Object.defineProperty(navigator, "clipboard", { value: undefined, configurable: true }));
    await p.click("#mac-copy-mini-1");
    expect((await flat(step(p, "mac_agent"))).includes("Copy the command by hand."), n + ": the text after a refusal");
    // The selection of the command stays through a new draw.
    await p.locator("#step-mac_agent .cmd code").click({ clickCount: 3 });
    const text = () => p.evaluate(() => getSelection().toString().trim());
    const before = await text();
    w().macs.macs[0].steps[3].detail = "An hour or more, sample.";
    await reload(p);
    expect(before === command(ADDRESS, CODE) && await text() === before && (await flat(step(p, "mac_image"))).includes("sample"), n + ": the selection: " + await text());
  });
  for (const [size, o] of two) await check("mac-add-errors-" + size, "#settings/setup", { ...o, prep: on(list) }, async (p, n) => {
    const error = id => p.innerText("#" + id + "-error");
    await p.click("#mac-save");
    await settle(p);
    expect(await error("mac-name") === "Give a name with small letters, digits and hyphens, for example mini-1." && await focusId(p) === "mac-name" && await p.getAttribute("#mac-name", "aria-invalid") === "true", n + ": no name: " + await focusId(p));
    expect(await saidOnce(p, "#mac-name-error"), n + ": the error of a field is a new element");
    await p.fill("#mac-name", "Mini 1");
    await p.click("#mac-save");
    await settle(p);
    expect(await p.locator("#mac-name-error").count() === 1, n + ": a bad name");
    await p.fill("#mac-name", "mini-1");
    await p.click("#mac-save");
    await settle(p);
    expect(await error("mac-agents") === "Select at least one agent." && await focusId(p) === "mac-agent-claude", n + ": no agent: " + await focusId(p));
    expect(await saidOnce(p, "#mac-agents-error"), n + ": the error of the agents is a new element");
    await shot(p, n);
    await p.check("#mac-agent-claude");
    await p.fill("#mac-address", "https://192.168.1.20:8093");
    await p.click("#mac-save");
    await settle(p);
    expect(await error("mac-address") === "Give a name or an IPv4 address, with no port." && await focusId(p) === "mac-address" && !w().calls.length, n + ": a bad address: " + await focusId(p) + w().calls.join());
    await p.fill("#mac-address", ADDRESS);
    // The answers of the broker: the text of the person stays.
    w().macFault = [409, "The port for the Macs is off. Set GC_MACOS_LISTEN in .env."];
    await p.click("#mac-save");
    await settle(p);
    const t = await flat(step(p, "mac_added"));
    expect(t.includes("Not done: The port for the Macs is off.") && await p.inputValue("#mac-name") === "mini-1" && await p.isChecked("#mac-agent-claude") && await focusId(p) === "mac-save", n + ": 409: " + t);
    expect(await saidOnce(p, "#step-mac_added .error"), n + ": the error of the action is a new element");
    await shot(p, n + "-409");
    w().macFault = null;
    // No answer, or an answer that breaks off: the broker did not add the Mac.
    for (const status of [502, 200]) {
      await p.route("**/api/macs", r => r.request().method() === "POST" ? r.fulfill({ status, body: "" }) : r.continue());
      await p.click("#mac-save");
      await settle(p);
      expect((await flat(step(p, "mac_added"))).includes(noAnswer) && await p.inputValue("#mac-name") === "mini-1", n + ": no answer, nothing added: " + status);
      await p.unroute("**/api/macs");
    }
    // No answer, but the broker added the Mac: the page finds it in the list.
    await p.route("**/api/macs", async r => { if (r.request().method() !== "POST") return r.continue(); await r.fetch(); return r.fulfill({ status: 502, body: "" }); });
    await p.click("#mac-save");
    await p.waitForSelector("#mac-code-mini-1");
    await settle(p);
    expect((await flat(step(p, "mac_agent"))).includes("The page shows a join command only one time") && await p.locator("#mac-name").count() === 0 && await p.locator("#page .error").count() === 0, n + ": no answer, but the Mac is there: " + await flat(step(p, "macos")));
  });
  // The broker stops: the page keeps what the person typed.
  await check("mac-add-broker-stops", "#settings/setup", { width: 1200, prep: on(list) }, async (p, n) => {
    await p.fill("#mac-name", "mini-1");
    await p.check("#mac-agent-claude");
    await p.route("**/api/**", r => r.fulfill({ status: 502, body: "" }));
    await p.click("#mac-save");
    await p.waitForSelector("#lost");
    await settle(p);
    expect((await flat(step(p, "mac_added"))).includes(noAnswer) && await p.inputValue("#mac-name") === "mini-1" && await p.isChecked("#mac-agent-claude"), n + ": the text stays");
    await p.unroute("**/api/**");
    await reload(p);
    expect(await p.inputValue("#mac-name") === "mini-1" && await p.locator("#lost").count() === 0, n + ": the broker is back");
  });
  // A second session adds a Mac while the person types.
  await check("mac-add-two-sessions", "#settings/setup", { width: 1200, prep: on(list) }, async (p, n) => {
    await p.fill("#mac-name", "mini-1");
    w().macs = list(mac("studio-1", "waits"));
    await reload(p);
    const t = await flat(step(p, "mac_added"));
    expect(await p.inputValue("#mac-name") === "mini-1" && await focusId(p) === "mac-name" && t.includes("The Mac studio-1 was added in a different window. This form adds one more Mac."), n + ": the form stays: " + t);
    await shot(p, n);
    await p.click("#mac-cancel");
    expect(await p.locator("#mac-name").count() === 0 && await focusId(p) !== "", n + ": Cancel: " + await focusId(p));
  });
  // The agents come from the task platforms.
  await check("mac-agents-of-multica", "#settings/setup", { width: 400, prep: x => {
    on(list)(x);
    const a = (ref, name, scope) => ({ ref, name, scope });
    x.agents = [a("ada", "Ada", "Demo"), a("ben", "Ben", "Demo"), a("ben", "Ben", "Second"), a("0b7c", "工程师", "Demo"), a("ada", "Ada 工程师", "Second"), a("release-manager-of-the-applications-for-the-customers", "Release Manager of the applications for the customers", "Demo")];
  } }, async (p, n) => {
    const names = await p.locator("#mac-agents label").allInnerTexts();
    expect(names.map(x => x.replace(/\s+/g, " ").replace(/ ,/g, ",").trim()).join("|") === "Ada and Ada 工程师, Demo, Second|Ben, Demo, Second|工程师, Demo|Release Manager of the applications for the customers, Demo", n + ": the agents: " + names.join("|"));
    await p.check("#mac-agent-ben");
    await p.check("#mac-agent-0b7c");
    await shot(p, n);
    await p.fill("#mac-name", "mini-1");
    await p.click("#mac-save");
    await p.waitForSelector("#mac-copy-mini-1");
    expect(w().calls[0].includes('"agents":["ben","0b7c"]'), n + ": the request: " + w().calls[0]);
    await p.click('nav[aria-label=Pages] a[href="#machines"]:visible');
    await p.waitForSelector("#macbox-mini-1");
    expect((await flat(p.locator("#macbox-mini-1"))).includes("Agents Demo, Second: Ben Demo: 工程师 Limits"), n + ": the names of the agents: " + await flat(p.locator("#macbox-mini-1")));
  });
  // Two platforms: each agent has the name of its platform. The agents of this
  // computer are there while no platform has short names.
  for (const [size, o] of two) await check("mac-agents-of-two-platforms-" + size, "#machines", { ...o, prep: x => {
    on(() => list(mac("mini-1", "done", { agents: ["claude", "acme/bot", "acme/gone"] })))(x);
    const page = { cards: [] };
    x.platforms = [{ name: "acme", title: "Acme", connected: true, runs: 0, page, agents: [{ ref: "acme/bot", name: "Bot", scope: "demo/app" }, { ref: "acme/claude", name: "Claude Code" }] },
      { name: "other", title: "Other", connected: true, runs: 0, page, agents: [{ ref: "other/bot", name: "Bot" }] }, { name: "third", title: "Third", connected: false, runs: 0 }];
  } }, async (p, n) => {
    expect((await flat(p.locator("#macbox-mini-1"))).includes("Agents Claude Code, acme/gone Acme: demo/app: Bot Limits"), n + ": the names: " + await flat(p.locator("#macbox-mini-1")));
    await p.click("#mac-change-mini-1");
    const names = await p.locator("#mac-agents label").evaluateAll(l => l.map(x => (x.querySelector("input").checked ? "+" : "-") + x.textContent.replace(/\s+/g, " ").trim()));
    expect(names.join("|") === "+Claude Code|-Codex|+acme/gone|+Bot, Acme: demo/app|-Claude Code, Acme|-Bot, Other", n + ": the agents: " + names.join("|"));
    expect((await flat(p.locator("#mac-agents"))).includes("The adapter of Third does not answer."), n + ": a platform that is away");
    await p.uncheck("[id='mac-agent-acme/gone']");
    await p.check("[id='mac-agent-other/bot']");
    await shot(p, n);
    await p.click("#mac-save");
    await settle(p);
    expect((w().calls[0] || "").startsWith('/api/macs/mini-1 {"agents":["claude","acme/bot","other/bot"]'), n + ": the request: " + w().calls[0]);
  });
  // An agent goes away: the Setup asks for one. The saved limits stay.
  await check("mac-no-agent-save", "#settings/setup", { width: 1200, prep: on(one("waits", { agents: [], limits: { ...zero, memory_mb: 7000, plans: 3 } })) }, async (p, n) => {
    await p.check("#mac-agent-claude");
    await p.click("#mac-save");
    await p.waitForSelector("#mac-code-mini-1");
    expect(w().calls[0] === '/api/macs/mini-1 {"agents":["claude"],"cpu":0,"memory_mb":7000,"disk_gb":0,"jobs":0,"plans":3,"lanes":0}', n + ": the request: " + w().calls[0]);
  });

  // -- Try again --
  for (const [stage, id, body] of [["image-failed", "mac-try-mini-1", "image"], ["test-failed", "mac-try-mini-1", "test"], ["old", "mac-job-mini-1", "job"]]) await check("mac-try-" + stage, "#settings/setup", { width: 1200, prep: on(one(stage)) }, async (p, n) => {
    w().macFault = [409, "The check of the Mac mini-1 runs now."];
    await p.click("#" + id);
    await settle(p);
    expect((await flat(p.locator("[data-part=macos]"))).includes("Not done: The check of the Mac mini-1 runs now.") && await focusId(p) === id, n + ": 409: " + await focusId(p));
    w().macFault = null;
    await p.click("#" + id);
    await settle(p);
    expect(w().calls[1] === '/api/macs/mini-1/check {"step":"' + body + '"}' && await p.locator("#" + id).count() === 0 && await p.locator("#page .error").count() === 0, n + ": the request: " + w().calls[1]);
    expect(await focusId(p) === (body === "image" ? "step-mac_image" : "step-mac_first_job"), n + ": the focus: " + await focusId(p));
  });
  // An action in a later part keeps the focus in that part, also when a part before it is open.
  await check("mac-focus-own-part", "#settings/setup", { width: 1200, prep: x => { on(one("test-failed"))(x); x.onb.parts = { multica: "yes", macos: "yes" }; x.onb.partList = ["multica", "macos"]; x.onb.more = { multica: [{ id: "multica_tokens", state: "todo" }] }; } }, async (p, n) => {
    await p.click("#mac-try-mini-1");
    await settle(p);
    expect(await focusId(p) === "step-mac_first_job", n + ": the focus goes to the next step of the part: " + await focusId(p));
    w().macs = one("test-failed")();
    await reload(p);
    await p.route("**/api/macs/mini-1/check", r => { w().macs = one("done")(); return r.fulfill({ status: 202 }); });
    await p.click("#mac-try-mini-1");
    await settle(p);
    expect(await focusId(p) === "step-macos", n + ": the focus after the last step of the part: " + await focusId(p));
  });
  // An old host agent and a first job that failed: the output of the job is there.
  for (const page of ["setup", "macs"]) await check("mac-old-job-failed-" + page, hashOf[page], { width: 400, prep: x => { on(one("old"))(x); Object.assign(x.macs.macs[0].steps[4], { state: "failed", detail: "The job xcodebuild -version failed: exit code 1.", output }); } }, async (p, n) => {
    expect((await p.innerText("#mac-out-mini-1")).includes("The app did not start in 60 s.") && await p.locator("#mac-job-mini-1").count() === 1, n + ": the output of the job");
    await shot(p, n);
  });
  await check("mac-output-is-text", "#settings/setup", { width: 400, prep: x => { on(one("test-failed"))(x); x.macs.macs[0].steps[5].output = "<img src=x onerror=alert(1)>" + "A".repeat(900); } }, async (p, n) => {
    const out = p.locator("#mac-out-mini-1");
    expect((await out.innerText()).startsWith("<img src=x") && await p.locator("#page img").count() === 0 && await out.evaluate(e => e.scrollWidth > e.clientWidth), n + ": the output");
    await out.evaluate(e => { e.scrollLeft = 300; });
    await reload(p);
    expect(await out.evaluate(e => e.scrollLeft) === 300, n + ": the output keeps its place");
  });

  // -- The film --
  for (const [page, more] of [["setup", { width: 1200 }], ["macs", { width: 400 }]]) await check("mac-film-" + page, hashOf[page], { ...more, prep: on(one("done")) }, async (p, n) => {
    const v = p.locator("video"), get = f => v.evaluate(f);
    expect(await get(e => e.controls && e.preload === "metadata" && e.playsInline && !e.autoplay), n + ": the attributes");
    expect(await v.getAttribute("src") === "api/macs/mini-1/film?t=" + Date.parse(at(-5)) && (await v.getAttribute("aria-label")).includes("Film of the sample test on the Mac mini-1") && (await flat(p.locator("figure"))).includes("“Tapped 1”"), n + ": the source and the text");
    await p.waitForFunction(() => document.querySelector("video").readyState > 0);
    await get(e => { window.filmStops = 0; e.addEventListener("pause", () => window.filmStops++); e.addEventListener("emptied", () => window.filmStops++); e.loop = true; e.muted = true; window.film = e; return e.play(); });
    await v.focus();
    for (let i = 0; i < 3; i++) await reload(p);
    expect(await p.evaluate(() => document.querySelector("video") === window.film && !window.film.paused && window.filmStops === 0 && window.film.currentTime > 0 && document.activeElement === window.film), n + ": the film stops at a new draw");
    expect(w().gets.filter(g => g.includes("/film")).length < 6, n + ": the film loads again: " + w().gets.filter(g => g.includes("/film")).length);
    // A new check gives a new film at the same address.
    w().macs.macs[0].film = at(-1);
    await reload(p);
    expect(await v.getAttribute("src") === "api/macs/mini-1/film?t=" + Date.parse(at(-1)), n + ": the new film");
  });
  for (const [size, o] of two) await check("mac-film-bad-" + size, "#settings/setup", { ...o, prep: x => { on(one("done"))(x); x.noFilm = true; } }, async (p, n) => {
    await p.waitForSelector("text=The browser cannot show the film.");
    await reload(p);
    await shot(p, n);
    await p.click("#mac-film-again-mini-1");
    await p.waitForSelector("text=The browser cannot show the film.");
    expect(await focusId(p) === "mac-film-again-mini-1", n + ": the focus after a second fault: " + await focusId(p));
    w().noFilm = false;
    await p.click("#mac-film-again-mini-1");
    await p.waitForFunction(() => document.querySelector("video") && document.querySelector("video").readyState > 0);
    expect(await p.evaluate(() => document.activeElement.tagName) === "VIDEO", n + ": the focus goes to the film");
  });

  // -- The page Machines --
  const all = () => ({ env_agents: ["ada"], macs: [
    mac("mini-1", "done", { limits: { ...zero, memory_mb: 7000, plans: 3 } }), mac("mini-2", "waits"), mac("mini-3", "test-failed"), mac("mini-4", "image", { no_image: true }),
    mac("studio-1", "unchecked", { env: true, saved: false, agents: [], base: { cpu: 6, memory_mb: 16384, disk_gb: 200, jobs: 2, plans: 3, lanes: 0 } }),
    mac("studio-2", "unchecked", { env: true, limits: { ...zero, plans: 2 }, base: { cpu: 6, memory_mb: 16384, disk_gb: 200, jobs: 0, plans: 3, lanes: 0 } })] });
  const box = (p, name) => p.locator("#macbox-" + name);
  for (const [size, o] of sizes) await check("macs-list-" + size, "#machines", { ...o, prep: on(all) }, async (p, n) => {
    await p.waitForSelector("#macbox-mini-1");
    const t = {};
    for (const m of ["mini-1", "mini-2", "mini-3", "mini-4", "studio-1", "studio-2"]) t[m] = await flat(box(p, m));
    const want = {
      "mini-1": ["Agents Codex The agents of .env can also send jobs: ada.", "Build VM: 6.8 GB of memory. At the same time: 1 job or 3 test plans, 1 device for each plan.", "The values of this page are used first, then the defaults.", passed, "Change", "New code", "Check again", "Remove"],
      "mini-2": ["The page shows a join command only one time", "New code", "Change", "Remove", "The defaults are used"],
      "mini-3": ["The sample test plan failed: exit code 1.", "The app did not start in 60 s.", "Try again"],
      "mini-4": ["VM image", "38 min.", "Runs"],
      "studio-1": ["Build VM: 6 processors, 16 GB of memory, 200 GB of disk. At the same time: 2 jobs or 3 test plans, 1 device for each plan.", "The values come from .env.", noCheck, "Change", "Start the check"],
      "studio-2": ["2 test plans", "The values of this page are used first, then those of .env.", "Use the values of .env"],
    };
    for (const [m, texts] of Object.entries(want)) for (const x of texts) expect(t[m].includes(x), n + ": " + m + ": no text “" + x + "” in: " + t[m]);
    expect(!t["studio-1"].includes("Remove") && !t["studio-1"].includes("New code") && !t["studio-2"].includes("Remove"), n + ": a Mac of .env has no Remove");
    const hangar = m => flat(p.locator(`section.hang[aria-label="${m}"]`));
    expect((await flat(p.locator(".mach", { has: box(p, "mini-4") }))).includes("The VM image is not on this Mac") && (await hangar("mini-2")).startsWith("mini-2 Waits") && !(await hangar("mini-2")).includes("Is the Mac on?") && (await hangar("mini-1")).startsWith("mini-1 Connected macOS. The build VM is off. Free place"), n + ": the state of the Macs: " + await hangar("mini-2"));
    const same = await p.evaluate(() => { const l = [...document.querySelectorAll("[id]")].map(e => e.id); return l.filter((x, i) => l.indexOf(x) !== i); });
    expect(!same.length, n + ": the same ID two times: " + same.join());
    await p.waitForFunction(() => document.querySelector("video").readyState > 0);
    await shot(p, n);
  });
  for (const [size, o] of two) await check("macs-empty-" + size, "#machines", { ...o, prep: x => { on(list)(x); x.onb.parts = { multica: "no" }; } }, async (p, n) => {
    const t = await flat(p.locator("#page"));
    expect(t.includes("There are no Macs An agent sends a test plan and gets a report with films.") && !t.includes("add-mac.sh"), n + ": the text: " + t);
    await shot(p, n);
    await p.click("#mac-add");
    expect(await focusId(p) === "mac-name", n + ": the focus: " + await focusId(p));
    await p.fill("#mac-name", "mini-1");
    await p.check("#mac-agent-claude");
    await shot(p, n + "-form");
    await p.click("#mac-save");
    await p.waitForSelector("#mac-copy-mini-1");
    await settle(p);
    expect(await focusId(p) === "mac-copy-mini-1" && await p.locator("dialog[open]").count() === 0, n + ": the command: " + await focusId(p));
    await shot(p, n + "-command");
  });
  for (const [size, o] of sizes) await check("macs-change-" + size, "#machines", { ...o, prep: on(one("done", { limits: { ...zero, memory_mb: 7000 }, base: { ...zero, memory_mb: 8192, plans: 3 } })) }, async (p, n) => {
    await p.click("#mac-change-mini-1");
    expect(await focusId(p) === "mac-agent-claude", n + ": the focus: " + await focusId(p));
    expect(await p.inputValue("#mac-memory") === "6.8359375" && await p.getAttribute("#mac-plans", "placeholder") === "3" && await p.getAttribute("#mac-cpu", "placeholder") === "As the base image", n + ": the values: " + await p.inputValue("#mac-memory"));
    await p.fill("#mac-plans", "9");
    await p.click("#mac-save");
    await settle(p);
    expect(await p.innerText("#mac-plans-error") === "Give a whole number from 1 to 4, or no number." && await focusId(p) === "mac-plans" && !w().calls.length, n + ": a bad number: " + await focusId(p));
    await shot(p, n);
    await p.fill("#mac-plans", "2");
    await p.fill("#mac-memory", "");
    await p.fill("#mac-disk", "120");
    await p.check("#mac-agent-claude");
    await reload(p);
    expect(await p.inputValue("#mac-plans") === "2" && await p.inputValue("#mac-memory") === "" && await p.isChecked("#mac-agent-claude"), n + ": the text stays");
    await p.click("#mac-save");
    await p.waitForSelector("#mac-change-mini-1");
    await settle(p);
    expect(w().calls.join() === '/api/macs/mini-1 {"agents":["codex","claude"],"disk_gb":120,"plans":2}' && await focusId(p) === "mac-change-mini-1", n + ": the request: " + w().calls.join() + " " + await focusId(p));
    expect((await flat(box(p, "mini-1"))).includes("Agents Claude Code, Codex Limits"), n + ": the new agents");
  });
  // The Mac goes away while its form is open: the text of the person stays.
  await check("macs-change-removed", "#machines", { width: 400, prep: on(one("done")) }, async (p, n) => {
    await p.click("#mac-change-mini-1");
    await p.check("#mac-agent-claude");
    w().macs = list();
    await p.click("#mac-save");
    await settle(p);
    const t = await flat(p.locator("#page"));
    expect(t.includes("The Mac mini-1 is not in the list now. It was removed in a different window."), n + ": the text: " + t);
    await shot(p, n);
    await p.click("#mac-again");
    expect(await p.inputValue("#mac-name") === "mini-1" && await p.isChecked("#mac-agent-claude") && await p.isChecked("#mac-agent-codex"), n + ": the new form has the values");
    await p.click("#mac-save");
    await p.waitForSelector("#mac-copy-mini-1");
  });
  for (const [size, o] of two) await check("macs-remove-" + size, "#machines", { ...o, prep: on(one("done")) }, async (p, n) => {
    await p.focus("#mac-remove-mini-1");
    await p.keyboard.press("Enter");
    expect(await focusId(p) === "mac-keep" && (await flat(p.locator(".ask"))).includes("bash ~/.config/gc-host/install-host-agent.sh --uninstall") && !w().calls.length, n + ": the question: " + await focusId(p));
    await reload(p);
    expect(await focusId(p) === "mac-keep", n + ": the question stays");
    await shot(p, n);
    await p.keyboard.press("Escape");
    expect(await p.locator(".ask").count() === 0 && await focusId(p) === "mac-remove-mini-1", n + ": Escape: " + await focusId(p));
    w().macFault = [409, "A macOS job runs on mini-1. Wait for its end, or cancel it."];
    await p.click("#mac-remove-mini-1");
    await p.click("#mac-sure");
    await settle(p);
    expect((await flat(box(p, "mini-1"))).includes("Not done: A macOS job runs on mini-1.") && await focusId(p) === "mac-remove-mini-1", n + ": 409: " + await focusId(p));
    w().macFault = null;
    await p.click("#mac-remove-mini-1");
    await p.click("#mac-sure");
    await p.waitForSelector("text=There are no Macs");
    await settle(p);
    expect(w().calls[1] === "DELETE /api/macs/mini-1 1" && await focusId(p) === "mac-add", n + ": removed: " + w().calls.join() + " " + await focusId(p));
  });
  await check("macs-env", "#machines", { width: 1200, prep: on(() => { const l = all(); l.macs = l.macs.slice(4); return l; }) }, async (p, n) => {
    await p.click("#mac-code-studio-2");
    await p.waitForSelector("#mac-copy-studio-2");
    await reload(p);
    expect(await shown(p, CODE), n + ": the command");
    w().calls.length = 0;
    await p.click("#mac-remove-studio-2");
    expect((await flat(p.locator(".ask"))).includes("Use only the values of .env for the Mac studio-2?"), n + ": the question: " + await flat(p.locator(".ask")));
    await p.click("#mac-sure");
    await settle(p);
    expect(!(await shown(p, CODE)), n + ": the command goes with the values of the page");
    expect(!(await flat(box(p, "studio-2"))).includes("This page") && await p.locator("#mac-remove-studio-2").count() === 0, n + ": the values of .env: " + await flat(box(p, "studio-2")));
    // A Mac of .env can have no agent of its own.
    await p.click("#mac-change-studio-1");
    await p.fill("#mac-plans", "1");
    await shot(p, n);
    await p.click("#mac-save");
    await p.waitForSelector("#mac-change-studio-1");
    expect(w().calls[1] === '/api/macs/studio-1 {"agents":[],"plans":1}', n + ": the request: " + w().calls[1]);
    await p.click("#mac-try-studio-1");
    await settle(p);
    expect(w().calls[2] === '/api/macs/studio-1/check {"step":"image"}' && await focusId(p) === "macbox-studio-1", n + ": Start the check: " + w().calls[2] + " " + await focusId(p));
  });
  // A new code for a Mac that works: the command stays until the Mac used it.
  await check("macs-new-code", "#machines", { width: 1200, prep: on(one("done")) }, async (p, n) => {
    await p.click("#mac-code-mini-1");
    await p.waitForSelector("#mac-copy-mini-1");
    await reload(p);
    expect(await shown(p, CODE) && await focusId(p) === "mac-copy-mini-1", n + ": the command: " + await focusId(p));
    await shot(p, n);
    used(w().macs.macs[0]);
    await reload(p);
    expect(!(await shown(p, CODE)) && await p.locator("#mac-code-mini-1").count() === 1, n + ": the code goes when the Mac used it");
    await p.click("#mac-code-mini-1");
    await p.waitForSelector("#mac-copy-mini-1");
    await reload(p);
    w().macs = list();
    await reload(p);
    expect(!(await shown(p, CODE)) && !(await p.evaluate(() => portal.memory())).includes(CODE), n + ": the code of a removed Mac goes");
  });
  await check("macs-list-error", "#machines", { width: 1200, prep: x => { on(one("done"))(x); x.macsDown = true; }, gives500: true }, async (p, n) => {
    expect((await flat(p.locator("#page"))).includes("The broker cannot read the settings of the machines: the list is not readable"), n + ": the error");
  });
  await check("macs-check-job", "#machines", { width: 1200, prep: x => { on(one("job"))(x); x.macJobs = { "mini-1": [job("job-7", "running", { started: at(-1), cmd: "xcodebuild -version", label: { kind: "mac_check", agent: "mini-1" } })] }; } }, async (p, n) => {
    const t = await flat(p.locator("#page"));
    expect(t.includes("Check job Groundcrew checks the Mac mini-1 xcodebuild -version"), n + ": the job: " + t);
    await p.click("[id='b:api/jobs/job-7/cancel']");
    expect((await flat(p.locator(".ask"))).includes("The check of the Mac fails. You can start it again."), n + ": the question: " + await flat(p.locator(".ask")));
    await shot(p, n);
  });
  // -- The Linux machines, on the same page --
  const boxes = () => ({ env_agents: ["ada"], macs: [mac("mini-1", "done"), linux("tests-1", "done", { limits: { ...zero, jobs: 2 } }), linux("tests-2", "job"), linux("tests-3", "away")] });
  for (const [size, o] of sizes) await check("linux-list-" + size, "#machines", { ...o, prep: x => { on(boxes)(x); x.macJobs = { "tests-2": [job("job-8", "running", { os: "linux", started: at(-1), cmd: "docker version", label: { kind: "mac_check", agent: "tests-2" } })] }; } }, async (p, n) => {
    await p.waitForSelector("#macbox-tests-1");
    const a = await flat(box(p, "tests-1")), t = (await Promise.all(["tests-1", "tests-2", "tests-3"].map(m => flat(p.locator(".mach", { has: box(p, m) }))))).join(" ");
    for (const x of ["tests-2 Connected Linux.", "Agents Codex Limits", "At the same time: 2 jobs.", "The job docker version passed.", "Check again", "Groundcrew checks the Linux machine tests-2 docker version", "The broker has no connection to this Linux machine. Is the Linux machine on?"]) expect(t.includes(x), n + ": no text “" + x + "” in: " + t);
    expect(!/\bMacs?\b|macOS|\bVM\b|virtual machine is|ada/.test(t), n + ": a word of the Macs: " + t);
    expect(!a.includes("Start the check"), n + ": the check: " + a);
    expect((await p.locator(".hang h2").allInnerTexts()).join() === "mini-1,tests-1,tests-2,tests-3", n + ": the Macs are first: " + await p.locator(".hang h2").allInnerTexts());
    await shot(p, n);
  });
  for (const [size, o] of two) await check("linux-add-" + size, "#machines", { ...o, prep: on(list) }, async (p, n) => {
    const t = await flat(p.locator("#page"));
    expect(t.includes("There are no Linux machines. An agent sends work that needs Docker"), n + ": the text: " + t);
    await p.click("#mac-add-linux");
    expect(await focusId(p) === "mac-name", n + ": the focus: " + await focusId(p));
    const f = await flat(p.locator(".macform"));
    expect(f.includes("Name of the Linux machine") && f.includes("Agents that can send Linux jobs") && f.includes("Add the Linux machine"), n + ": the form: " + f);
    await p.fill("#mac-name", "tests-1");
    await p.check("#mac-agent-claude");
    await shot(p, n + "-form");
    await p.click("#mac-save");
    await p.waitForSelector("#mac-copy-tests-1");
    await settle(p);
    const c = await flat(box(p, "tests-1"));
    expect(w().calls[0] === '/api/macs {"os":"linux","name":"tests-1","agents":["claude"],"address":"192.168.1.20"}' && c.includes("/join-linux.sh | bash -s -- ") && c.includes("On the Linux machine, as the user who will run the jobs (not root):") && c.includes("It can use sudo one time"), n + ": the command: " + w().calls[0] + " " + c);
    expect(await focusId(p) === "mac-copy-tests-1", n + ": the focus: " + await focusId(p));
    await shot(p, n + "-command");
  });
  await check("linux-change", "#machines", { width: 1200, prep: on(() => list(linux("tests-1", "done"))) }, async (p, n) => {
    await p.click("#mac-change-tests-1");
    expect(await p.locator("#mac-jobs").count() === 1 && await p.locator("#mac-plans,#mac-memory").count() === 0, n + ": the fields");
    await p.fill("#mac-jobs", "2");
    await shot(p, n);
    await p.click("#mac-save");
    await p.waitForSelector("#mac-change-tests-1");
    await p.click("#mac-try-tests-1");
    await settle(p);
    expect(w().calls.join() === '/api/macs/tests-1 {"agents":["codex"],"jobs":2},/api/macs/tests-1/check {"step":"job"}', n + ": the requests: " + w().calls.join());
    await p.click("#mac-remove-tests-1");
    const q = await flat(p.locator(".ask"));
    expect(q.includes("bash ~/.config/gc-host/join.sh --uninstall") && !q.includes("Mac"), n + ": the question: " + q);
    await p.click("#mac-sure");
    await p.waitForSelector("text=There are no Linux machines.");
  });
  // A Linux machine with no TPM started again: one click brings it back.
  const askID = "3f2a" + "0".repeat(28), asks = [{ id: askID, code: "3F2A", since: at(-1) }];
  const asking = () => list(linux("tests-1", "done"));
  const waits = (l, a) => () => { const v = l(); v.macs[0].asks = a; v.macs[0].steps[2].detail = "tests-1 is not connected now."; return v; };
  for (const [size, width] of [["1280", 1280], ["390", 390]]) {
    await check("gc8-linux-asks-now-" + size, "#now", { width, prep: on(waits(asking, asks)) }, async (p, n) => {
      const row = p.locator('[data-need="ask:tests-1"]');
      expect((await flat(row)).includes("tests-1 waits for your permission It started again, and its token was only in its memory."), n + ": the text: " + await flat(row));
      await shot(p, n);
      await row.locator("button").click();
      await p.waitForSelector("text=Allowed. The machine connects in a few seconds.");
      expect(w().calls.join().trim() === "/api/macs/tests-1/allow/" + askID + " {}", n + ": the request: " + w().calls.join());
      await p.waitForFunction(() => !document.querySelector('[data-need="ask:tests-1"]'));
    });
    await check("gc8-linux-asks-machines-" + size, "#machines", { width, prep: on(waits(asking, asks)) }, async (p, n) => {
      const text = await flat(p.locator(".asks"));
      expect(text.includes("tests-1 started again and waits for your permission.") && text.includes("Code 3F2A") && !text.includes("computers ask"), n + ": the text: " + text);
      await shot(p, n);
      await p.locator(".asks button").click();
      await p.waitForFunction(() => !document.querySelector(".asks"));
      expect(w().calls.join().trim() === "/api/macs/tests-1/allow/" + askID + " {}", n + ": the request: " + w().calls.join());
      await shot(p, n + "-after");
    });
  }
  await check("gc8-linux-two-ask", "#machines", { width: 1280, prep: on(waits(asking, [...asks, { ...asks[0], id: "9c01" + "1".repeat(28), code: "9C01" }])) }, async (p, n) => {
    const text = await flat(p.locator(".asks"));
    expect(text.includes("2 computers ask with this name.") && await p.locator(".asks button").count() === 2, n + ": the text: " + text);
    await shot(p, n);
  });
  await check("gc8-token-on-disk", "#machines", { width: 1280, prep: on(() => list(mac("mini-1", "done", { token_on_disk: true }))) }, async (p, n) => {
    expect((await flat(p.locator("#macbox-mini-1"))).includes("It is in a file on the disk of this Mac. A new join command moves it to the keychain"), n + ": the text");
    await shot(p, n);
  });
  // A Mac that did not join is no problem of the health.
  for (const [stage, text, bad] of [["waits", "It did not connect for the first time yet", false], ["away", "The broker has no connection to this Mac. Is the Mac on?", true]]) await check("mac-health-" + stage, "#settings/health", { prep: on(one(stage)) }, async (p, n) => {
    const s = p.locator("section", { hasText: "Machines, backups and the health check" });
    await p.waitForFunction(t => document.body.innerText.includes(t), text);
    expect((await flat(s)).includes(text) && await s.evaluate(e => e.classList.contains("problem")) === bad, n + ": " + await flat(s));
  });
}
module.exports = { api, checks, onb, stateMacs, mac, list };
