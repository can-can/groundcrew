// The checks of generic platform cards (page/cards.js) and the version-change
// notice (page/app.js), with a sample platform "acme". run.js sends /api/platforms
// and /api/platforms/{name}/act to api() and calls checks().

const AWAY_AT = "2026-12-09T07:30:00Z";

function acmeCardTokens(more) {
  return Object.assign({
    id: "tokens", title: "Address and secret", who: "person", state: "todo", tag: "Not connected", rev: "1",
    say: "Give the server address and a secret token for Acme.",
    lines: [{ text: "Give the server address and a secret token for Acme.", kind: "sub" }],
    fields: [
      { id: "server", label: "Address of Acme", help: "Host name of the Acme server.", placeholder: "acme.example" },
      { id: "api_token", label: "API token", help: "Starts with acme_.", secret: true, placeholder: "acme_…" },
    ],
    actions: [{ id: "save", text: "Connect", look: "main", form: true, ends_runs: true }],
  }, more);
}

function acmeConnected(more) {
  return acmeCardTokens(Object.assign({
    state: "done", tag: "Connected", rev: "2",
    lines: [{ text: "https://acme.example" }, { text: "Connected with 2 workspaces.", kind: "sub" }],
    fields: [
      { id: "server", label: "Address of Acme", value: "https://acme.example" },
      { id: "api_token", label: "API token", secret: true, value: "MUST-NOT-SHOW", placeholder: "The saved token stays, if empty" },
    ],
    actions: [
      { id: "save", text: "Connect", look: "main", form: true, ends_runs: true },
      { id: "remove", text: "Remove", look: "danger", ends_runs: true, confirm: "Do you want to remove Acme?" },
    ],
  }, more));
}

function acmeCardSync() {
  return {
    id: "sync", title: "Runtime online", who: "groundcrew", state: "running",
    say: "Read the status again after some seconds.",
    lines: [{ text: "Acme starts the worker and waits for it." }],
  };
}

function acmeCardPlan(more) {
  return Object.assign({
    id: "plan", title: "Workspace plan", who: "person", state: "todo", rev: "p1",
    lines: [
      { text: "Open Acme and check the agents.", kind: "step" },
      { text: "Apply the plan below.", kind: "step" },
      { text: "Open Acme", url: "https://acme.example/app" },
      { text: "Unsafe link text", url: "javascript:alert(1)" },
    ],
    tables: [{
      title: "Agent plan",
      heads: ["Agent", "Gets", "Loses"],
      rows: [
        { cells: ["Leo\nDemo", "connector, usage", "none"] },
        { cells: ["Mia\nDemo", "connector", "audio"], note: "Your own skill stays unchanged." },
        { cells: ["Tim\nOther", "none", "none"], bad: true, note: "Apply does not change this agent. No permission." },
      ],
    }],
    actions: [{ id: "apply", text: "Apply plan", look: "main", confirm: "Do you want to apply the plan?" }],
  }, more);
}

function acmePlatform(more) {
  return Object.assign({
    name: "acme", title: "Acme", connected: true, runs: 0,
    page: { cards: [acmeCardTokens(), acmeCardSync(), acmeCardPlan()] },
  }, more);
}

function api(w, p, method, json, fail) {
  const list = w.platforms || [];
  if (p === "/api/platforms" && method === "GET") return { body: list };
  const work = p.match(/^\/api\/platforms\/([^/]+)\/adapter$/);
  if (work) return adapterWork(w, list, work[1], method, fail);
  const m = p.match(/^\/api\/platforms\/([^/]+)\/act$/);
  if (!m || method !== "POST") return null;
  const plat = list.find(x => x.name === decodeURIComponent(m[1]));
  if (!plat) return fail(404, "unknown platform");
  if (w.actError) return fail(w.actError.status || 502, w.actError.error || "adapter error");
  const q = json();
  const card = plat.page && plat.page.cards && plat.page.cards.find(c => c.id === q.card);
  if (!card) return fail(400, "unknown card");
  if (w.staleNext) {
    const next = w.staleNext;
    w.staleNext = null;
    Object.assign(card, next);
    return { status: 409, body: { error: "The card changed. Look at it again.", stale: true } };
  }
  if (q.card === "tokens" && q.action === "save") {
    const f = q.fields || {};
    if (!f.server) return { status: 400, body: { error: "Give the server address.", field: "server" } };
    if (!f.api_token && card.state !== "done") return { status: 400, body: { error: "Give an API token.", field: "api_token" } };
    if (/bad/.test(f.api_token || "")) return { status: 400, body: { error: "Acme refused this token.", field: "api_token" } };
    if (plat.runs > 0 && !q.force) return fail(409, plat.runs + " runs of Acme are active. This change ends them.");
    const i = plat.page.cards.indexOf(card);
    plat.page.cards[i] = acmeConnected({ rev: String(Number(card.rev || 1) + 1) });
    return { body: { text: "Acme settings saved." } };
  }
  if (q.card === "tokens" && q.action === "remove") {
    if (plat.runs > 0 && !q.force) return fail(409, plat.runs + " runs of Acme are active. This change ends them.");
    const i = plat.page.cards.indexOf(card);
    plat.page.cards[i] = acmeCardTokens({ rev: String(Number(card.rev || 1) + 1) });
    return { body: { text: "Acme settings removed." } };
  }
  if (q.card === "plan" && q.action === "apply") {
    const i = plat.page.cards.indexOf(card);
    plat.page.cards[i] = acmeCardPlan({ state: "done", rev: "p3", lines: [{ text: "Plan applied." }], tables: [], actions: [] });
    return { body: { text: "Plan applied." } };
  }
  return fail(400, "unknown action");
}

// The setup helper takes the job, as in the real broker. The check says what comes next.
const adds = (detail, more) => ({ id: "acme_add", who: "groundcrew", state: "running", detail, ...more });
function adapterWork(w, list, id, method, fail) {
  if (w.adapterError) return fail(409, w.adapterError);
  if (method === "POST") Object.assign(w.onb, { parts: { ...w.onb.parts, [id]: "yes" }, more: { ...w.onb.more, [id]: [adds("Waiting for the setup helper")] } });
  else {
    w.removed = id;
    w.onb.removes = { [id]: "Waiting for the setup helper" };
    Object.assign(list.find(x => x.name === id), { can_remove: false, adapter: { action: "remove", state: "running", text: "Waiting for the setup helper" } });
  }
  return { status: 202 };
}

async function checks({ world, check, expect, reload, full, focusId, flat, setupTab, onb, cutBoxes: cut, OUT }) {
  const w = () => world();
  const sizes = [["1200-light", { width: 1200, scheme: "light" }], ["1200-dark", { width: 1200, scheme: "dark" }], ["400-light", { width: 400, scheme: "light" }], ["400-dark", { width: 400, scheme: "dark" }]];
  const two = [sizes[0], sizes[3]];
  const shot = async (p, name) => { const bad = await cut(p); expect(!bad.length, name + ": cut or wider than its box: " + bad.join(", ")); await full(p, name); };
  const post = async (p, id) => { await Promise.all([p.waitForResponse(r => r.url().endsWith("/api/platforms/acme/act") && r.request().method() === "POST"), p.click("#" + id)]); await p.waitForTimeout(150); };
  const leaks = (p, text) => p.evaluate(t => {
    const out = [];
    if (document.documentElement.outerHTML.includes(t)) out.push("DOM");
    if ([...document.querySelectorAll("input,textarea")].some(e => e.value.includes(t))) out.push("field");
    if (portal.memory().includes(t)) out.push("variable");
    if (location.href.includes(t)) out.push("URL");
    return out;
  }, text);
  const prep = (plat, more) => x => { onb("first-run-done")(x); x.platforms = [plat]; if (more) more(x); };

  // -- Setup: form, secret field, field error, running card, table with note & bad row, safe & unsafe links --
  for (const [size, o] of sizes) await check("cards-setup-" + size, "#settings/setup", { ...o, prep: prep(acmePlatform()) }, async (p, n) => {
    await p.waitForSelector("#pf-acme-tokens-server");
    const t = await flat(p.locator("#page"));
    for (const want of ["Address and secret", "Runtime online", "Workspace plan", "Acme starts the worker and waits for it.", "Leo Demo connector, usage none", "Your own skill stays unchanged.", "Apply does not change this agent. No permission.", "Open Acme", "acme.example", "Unsafe link text"]) {
      expect(t.includes(want), n + ": no text “" + want + "” in: " + t);
    }
    // Safe link has rel and shows host; javascript: never becomes a link.
    const safe = p.locator("a", { hasText: "Open Acme" });
    expect(await safe.getAttribute("href") === "https://acme.example/app" && await safe.getAttribute("rel") === "noopener noreferrer", n + ": safe link attrs");
    expect(await p.locator('a[href^="javascript:"]').count() === 0, n + ": javascript: became a link");
    // Table has note and bad rows; running card has spinner icon.
    expect(await p.locator("#step-acme_plan tr.note").count() === 2 && await p.locator("#step-acme_plan tr.bad").count() === 2, n + ": table note & bad rows");
    expect(await p.locator("#step-acme_sync .icon.turn").count() === 1, n + ": running card spinner");
    // Secret field is password with autocomplete off.
    const kind = await p.evaluate(() => { const e = document.getElementById("pf-acme-tokens-api_token"); return e.type + " " + e.autocomplete; });
    expect(kind === "password off", n + ": secret field: " + kind);
    // Typed text and focus stay across a poll redraw.
    await p.fill("#pf-acme-tokens-server", "acme.example");
    await p.fill("#pf-acme-tokens-api_token", "acme_secret_bad");
    await reload(p);
    expect(await p.inputValue("#pf-acme-tokens-server") === "acme.example" && await p.inputValue("#pf-acme-tokens-api_token") === "acme_secret_bad" && await focusId(p) === "pf-acme-tokens-api_token", n + ": text and focus kept on redraw");
    // Field error: focuses field, sets aria-invalid, clears secret with no leaks.
    await post(p, "pf-acme-tokens-save");
    expect(await p.innerText("#pf-acme-tokens-api_token-error") === "Acme refused this token." && await p.getAttribute("#pf-acme-tokens-api_token", "aria-invalid") === "true" && await focusId(p) === "pf-acme-tokens-api_token", n + ": field error");
    expect(await p.inputValue("#pf-acme-tokens-server") === "acme.example" && !(await leaks(p, "acme_secret_bad")).length, n + ": secret cleared after error: " + await leaks(p, "acme_secret_bad"));
    expect((await flat(p.locator("#step-acme_tokens"))).includes("Nothing is saved. Type the secret again"), n + ": lost secret hint");
    await shot(p, n);
    // A second field error on the same field replaces the first error text.
    await post(p, "pf-acme-tokens-save");
    expect(await p.innerText("#pf-acme-tokens-api_token-error") === "Give an API token.", n + ": second field error: " + await p.innerText("#pf-acme-tokens-api_token-error"));
    // Good save transitions card to done with Change button and no leaked secret.
    await p.fill("#pf-acme-tokens-api_token", "acme_secret_good");
    await post(p, "pf-acme-tokens-save");
    await p.waitForSelector("#pf-acme-tokens-change");
    expect(!(await leaks(p, "acme_secret_good")).length, n + ": secret cleared after save: " + await leaks(p, "acme_secret_good"));
  });

  // A card with a null in a list, or with a part of a kind that has no good shape, does not stop the portal.
  await check("cards-null-lists", "#settings/setup", { prep: prep(acmePlatform({ page: { cards: [acmeCardPlan({ lines: null, actions: null, tables: [{ title: "Agent plan", heads: null, rows: null }] })] } })) }, async (p, n) => {
    const t = await flat(p.locator("#page"));
    expect(t.includes("Agent plan") && !t.includes("This page has a fault"), n + ": " + t);
  });
  await check("cards-fault", "#settings/setup", { prep: prep(acmePlatform({ page: { cards: [acmeCardPlan({ tables: [{ title: "Agent plan", heads: ["Agent"], rows: [null] }] })] } })), leaves: true, faulty: true }, async (p, n) => {
    await p.waitForSelector("text=This page has a fault");
    expect(await p.locator("nav[aria-label=Pages] a:visible").count() > 5, n + ": the navigation goes away with the page");
    await p.click('nav[aria-label=Pages] a[href="#access"]:visible');
    await p.waitForSelector("#usage-claude");
    expect(await p.locator("text=This page has a fault").count() === 0, n + ": the fault stays on the next page");
  });

  // -- Settings: Change/Cancel on done card, confirm question, ends_runs with 2 active runs --
  for (const [size, o] of two) await check("cards-settings-" + size, "#settings/platform", { ...o, prep: prep(acmePlatform({ runs: 2, page: { cards: [acmeConnected(), acmeCardSync()] } })) }, async (p, n) => {
    await p.waitForSelector("#pf-acme-tokens-change");
    const sec = p.locator("section", { has: p.locator("h2", { hasText: /^Acme$/ }) });
    // Settings shows only cards with fields (tokens, not sync).
    expect((await flat(sec)).includes("Address and secret") && !(await flat(sec)).includes("Runtime online"), n + ": only cards with fields in Settings");
    // Change opens form; secret value from server is never put into the field.
    await p.click("#pf-acme-tokens-change");
    expect(await focusId(p) === "pf-acme-tokens-server" && await p.inputValue("#pf-acme-tokens-api_token") === "" && !(await leaks(p, "MUST-NOT-SHOW")).length, n + ": Change opens form with empty secret");
    // Cancel closes form and restores focus.
    await p.click("#pf-acme-tokens-cancel");
    expect(await p.locator("#pf-acme-tokens-server").count() === 0 && await focusId(p) === "pf-acme-tokens-change", n + ": Cancel closes form");
    // ends_runs with 2 active runs asks before saving, Escape closes, confirm sends force:true.
    await p.click("#pf-acme-tokens-change");
    await p.fill("#pf-acme-tokens-api_token", "acme_secret_2");
    await p.click("#pf-acme-tokens-save");
    const ask = sec.locator(".ask");
    expect(!w().calls.length && (await flat(ask)).includes("2 runs of Acme are active. This change ends them.") && await p.innerText("#pf-acme-tokens-sure") === "End 2 runs and connect" && await focusId(p) === "pf-acme-tokens-keep", n + ": ends_runs question: " + await flat(ask));
    await shot(p, n);
    await p.keyboard.press("Escape");
    expect(await ask.count() === 0 && await focusId(p) === "pf-acme-tokens-save", n + ": Escape closes ask");
    await p.click("#pf-acme-tokens-save");
    await post(p, "pf-acme-tokens-sure");
    expect(w().calls.length === 1 && w().calls[0].includes('"force":true') && w().calls[0].includes('"rev":"2"') && !(await leaks(p, "acme_secret_2")).length, n + ": forced save: " + w().calls.join());
    // Action with both ends_runs and confirm question.
    await p.click("#pf-acme-tokens-remove");
    expect((await flat(ask)).includes("2 runs of Acme are active. This change ends them. Do you want to remove Acme?") && await p.innerText("#pf-acme-tokens-sure") === "End 2 runs and remove", n + ": remove with runs: " + await flat(ask));
    // With 0 runs, only the confirm question shows.
    w().platforms[0].runs = 0;
    await reload(p);
    expect((await flat(ask)).includes("Do you want to remove Acme?") && !(await flat(ask)).includes("runs of Acme") && await p.innerText("#pf-acme-tokens-sure") === "Remove", n + ": remove with 0 runs: " + await flat(ask));
    await post(p, "pf-acme-tokens-sure");
    expect(await p.locator("#pf-acme-tokens-server").count() === 1, n + ": removed card opens todo form");
  });

  // -- Stale answer (409) reloads page and updates rev --
  await check("cards-stale", "#settings/setup", { prep: prep(acmePlatform(), x => { x.staleNext = { rev: "p2", lines: [{ text: "Updated plan from another tab." }] }; }) }, async (p, n) => {
    await p.waitForSelector("#pf-acme-plan-apply");
    await p.click("#pf-acme-plan-apply");
    expect((await flat(p.locator("#step-acme_plan .ask"))).includes("Do you want to apply the plan?"), n + ": confirm ask");
    await post(p, "pf-acme-plan-sure");
    const t = await flat(p.locator("#step-acme_plan"));
    expect(t.includes("Not done: The card changed. Look at it again.") && t.includes("Updated plan from another tab."), n + ": stale reloads card: " + t);
    await p.click("#pf-acme-plan-apply");
    await post(p, "pf-acme-plan-sure");
    expect(w().calls.length === 2 && w().calls[1].includes('"rev":"p2"') && (await flat(p.locator("#step-acme_plan"))).includes("Plan applied."), n + ": retry sends new rev: " + w().calls.join());
  });

  // -- Away platform: no old cards, no buttons, away message on Setup and Settings --
  for (const [size, o] of two) await check("cards-away-" + size, "#settings/setup", { ...o, prep: prep({ name: "acme", title: "Acme", connected: false, away_since: AWAY_AT, runs: 0 }) }, async (p, n) => {
    await p.waitForSelector("#step-acme");
    const t = await flat(p.locator("#step-acme"));
    expect(t.includes("The adapter of Acme does not answer since") && t.includes("The tasks continue.") && await p.locator("#step-acme button").count() === 0, n + ": away on Setup: " + t);
    await shot(p, n);
    await p.click('.settings > nav a[href="#settings/platform"]');
    await p.waitForSelector('section h2:has-text("Acme")');
    const sec = p.locator("section", { has: p.locator("h2", { hasText: /^Acme$/ }) });
    const st = await flat(sec);
    expect(st.includes("The adapter of Acme does not answer since") && st.includes("The tasks continue.") && await sec.locator("button").count() === 0, n + ": away on Settings: " + st);
    await shot(p, n + "-settings");
  });

  // -- New version: with typed text shows banner and blocks actions; with no typed text reloads itself --
  for (const [size, o] of two) await check("cards-version-" + size, "#settings/setup", { ...o, prep: prep(acmePlatform()) }, async (p, n) => {
    await p.waitForSelector("#pf-acme-tokens-server");
    await p.evaluate(() => { window._reloaded = 0; portal.browser.reload = () => { window._reloaded++; }; });
    await p.fill("#pf-acme-tokens-server", "acme.example");
    w().version = "new9999";
    await reload(p);
    expect(await p.evaluate(() => window._reloaded) === 0, n + ": must not auto-reload while field has text");
    expect((await flat(p.locator("#page"))).includes("Groundcrew has a new version. Reload the page."), n + ": version banner missing");
    await shot(p, n);
    w().calls.length = 0;
    await p.click("#pf-acme-tokens-save");
    await p.waitForTimeout(150);
    expect(w().calls.length === 0 && (await flat(p.locator("#step-acme_tokens"))).includes("Groundcrew has a new version. Reload the page."), n + ": action blocked after version change");
  });
  await check("cards-version-autoreload", "#settings/platform", { prep: prep(acmePlatform({ page: { cards: [acmeConnected()] } })) }, async (p, n) => {
    await p.waitForSelector("#pf-acme-tokens-change");
    await p.evaluate(() => { window._reloaded = 0; portal.browser.reload = () => { window._reloaded++; }; });
    w().version = "new9999";
    await reload(p);
    expect(await p.evaluate(() => window._reloaded) === 1, n + ": must auto-reload when no field has text");
  });

  // -- Generic optional part on Setup: question, head from the next card, Not now hidden when done --
  const acmeSteps = cards => cards.map(c => ({ id: "acme_" + c.id, who: c.who, state: c.state, detail: "", say: c.say || "" }));
  for (const [size, o] of two) await check("cards-setup-part-" + size, "#settings/setup", {
    ...o,
    prep: x => {
      const p = acmePlatform();
      onb("first-run-done", { partList: ["acme", "macos"], parts: { macos: "no" }, more: { acme: acmeSteps(p.page.cards) } })(x);
      x.platforms = [p];
    },
  }, async (p, n) => {
    await p.waitForSelector("#onb-yes-acme");
    expect((await flat(p.locator(".nowbar"))).includes("One question about the optional parts."), n + ": question head");
    await p.click("#onb-yes-acme");
    await p.waitForSelector("#pf-acme-tokens-server");
    const head1 = await flat(p.locator(".nowbar"));
    expect(head1 === "Your step Acme: Address and secret", n + ": head from next card: " + head1);
    expect(await p.locator("#onb-no-acme").count() === 1, n + ": Not now present while todo");
    await shot(p, n);
    // Once tokens is done, head moves to running card sync and Not now disappears.
    w().platforms[0].page.cards[0] = acmeConnected();
    w().onb.more.acme = acmeSteps(w().platforms[0].page.cards);
    await reload(p);
    const head2 = await flat(p.locator(".nowbar"));
    expect(head2 === "Runs Acme: Runtime online There is no step for you.", n + ": running card head: " + head2);
    expect(await p.locator("#onb-no-acme").count() === 0, n + ": Not now hidden while card with fields is done");
  });

  // -- An adapter that is not installed: one click, the progress, then its cards in the same place --
  const ABOUT = "Agents start from a ticket of Acme. You need a token of Acme.";
  const where = "Paste this into a terminal on the computer that runs Groundcrew:";
  const command = "docker exec groundcrew groundcrew platform add acme";
  // step: the step acme_add. None: the person did not answer the question.
  const addable = (step, more) => x => {
    onb("first-run-done", { partList: ["acme", "macos"], adds: { acme: ABOUT }, parts: { macos: "no", ...(step && { acme: "yes" }) }, more: { acme: step ? [step] : [] }, ...more })(x);
    x.titles = { acme: "Acme" };
    x.platforms = [];
  };
  const isAdded = more => {
    const plat = acmePlatform({ can_remove: true, ...more });
    w().platforms = [plat];
    Object.assign(w().onb, { files: ["acme"], more: { acme: acmeSteps(plat.page.cards) } });
  };
  const failedStep = { id: "acme_add", who: "person", state: "failed", act: "add_adapter", do: command, detail: "The disk of the Docker host is full: 1.1 GB is free, and this needs 3 GB. Nothing was changed.", output: "Getting the adapter\nonboard: The disk of the Docker host is full" };
  for (const [size, o] of sizes) await check("cards-adapter-add-" + size, "#settings/setup", { ...o, prep: addable() }, async (p, n) => {
    await p.waitForSelector("#adapter-add-acme");
    const part = p.locator("#step-acme"), q = await flat(part);
    expect(q === "Acme adapter " + ABOUT + " Add adapter Not now", n + ": the question: " + q);
    expect((await flat(p.locator(".nowbar"))).includes("One question about the optional parts."), n + ": the top line of the question");
    await shot(p, n + "-question");
    await p.click("#adapter-add-acme");
    await p.waitForSelector("#step-acme:has-text('Adding')");
    expect(w().calls.join() === "/api/platforms/acme/adapter {}", n + ": one request: " + w().calls.join(" | "));
    expect((await flat(part)).endsWith("Waiting for the setup helper. You can close this page.") && await part.locator("button, code").count() === 0, n + ": the wait: " + await flat(part));
    expect(await focusId(p) === "step-acme", n + ": the focus after the click: " + await focusId(p));
    const head = await flat(p.locator(".nowbar"));
    expect(head === "Runs Acme: Groundcrew adds the adapter. There is no step for you.", n + ": the top line: " + head);
    // The download has a bar, a build has none. The page can close: a new one shows the same state.
    w().onb.more.acme = [adds("Getting the adapter", { progress: { done: 1.2e9, total: 2.5e9 } })];
    await p.reload();
    await p.waitForSelector("#step-acme progress");
    expect((await flat(part)).includes("Getting the adapter: 48%. You can close this page.") && await part.locator("progress").evaluate(e => e.value / e.max) === 0.48, n + ": the progress: " + await flat(part));
    await shot(p, n);
    isAdded();
    await reload(p);
    await p.waitForSelector("#pf-acme-tokens-server");
    const next = await flat(part);
    expect(/^Acme .*0 of 3 steps are done/.test(next) && !next.includes("Acme adapter"), n + ": the part of the platform is in the same place: " + next);
    expect(await p.locator("#step-acme_add, #adapter-add-acme, #onb-no-acme").count() === 0, n + ": no button to add it again");
    await shot(p, n + "-form");
  });
  for (const [size, o] of two) await check("cards-adapter-failed-" + size, "#settings/setup", { ...o, prep: addable(failedStep) }, async (p, n) => {
    await p.waitForSelector("#adapter-add-acme");
    const part = p.locator("#step-acme"), t = await flat(part);
    expect(t.includes("Not added") && t.includes(failedStep.detail) && t.includes("Getting the adapter") && await p.innerText("#adapter-add-acme") === "Try again" && await p.locator("#onb-no-acme").count() === 1, n + ": the cause and the button: " + t);
    expect(await flat(setupTab(p)) === "Settings 1", n + ": it is a step of the person: " + await flat(setupTab(p)));
    await shot(p, n);
    w().adapterError = "The setup helper removes the adapter of Other now.";
    await p.click("#adapter-add-acme");
    await p.waitForSelector("#step-acme >> text=Not done");
    expect((await flat(part)).includes("Not done: " + w().adapterError), n + ": the broker refuses the job: " + await flat(part));
    w().adapterError = null;
    await p.click("#adapter-add-acme");
    await p.waitForSelector("#step-acme:has-text('Adding')");
    expect(!(await flat(part)).includes("Not done"), n + ": the old error goes");
  });
  await check("cards-adapter-again", "#settings/setup", { prep: addable(null, { parts: { macos: "no", acme: "no" } }) }, async (p, n) => {
    await p.waitForSelector("#adapter-add-acme");
    const t = await flat(p.locator("#step-acme"));
    expect(t.includes("Skipped. You said not now.") && await p.innerText("#adapter-add-acme") === "Add adapter", n + ": a skipped part has the button: " + t);
    await p.click("#adapter-add-acme");
    await p.waitForSelector("#step-acme:has-text('Adding')");
  });
  await check("cards-adapter-reads-old", "#settings/setup", { prep: x => { addable(adds("Starting the adapter"), { files: ["acme"] })(x); x.platforms = [acmePlatform({ connected: false, away_since: AWAY_AT, page: undefined, adapter: { action: "add", state: "running", text: "Starting the adapter" } })]; } }, async (p, n) => {
    await p.waitForSelector("#step-acme:has-text('Adding')");
    const t = await flat(p.locator("#step-acme"));
    expect(t.includes("Starting the adapter. You can close this page.") && !t.includes("does not answer") && !t.includes("is installed"), n + ": an adapter that starts is not a fault: " + t);
  });

  // -- With no setup helper, the same part gives one complete command --
  const typed = { id: "acme_add", who: "terminal", state: "todo", do: command, where: "the Docker host", detail: "This starts the adapter of Acme. Then the next steps come here." };
  for (const [size, o] of two) await check("cards-adapter-command-" + size, "#settings/setup", { ...o, prep: addable(null, { noHelper: true, more: { acme: [typed] } }) }, async (p, n) => {
    await p.waitForSelector("#onb-yes-acme");
    const part = p.locator("#step-acme"), q = await flat(part);
    expect(q === "Acme adapter " + ABOUT + " Add adapter Not now", n + ": the question: " + q);
    await p.click("#onb-yes-acme");
    await p.waitForSelector("#onb-copy-acme");
    const t = await flat(part), head = await flat(p.locator(".nowbar"));
    expect(t.includes(where) && await part.locator("code").innerText() === command && !t.includes("Docker host"), n + ": the command: " + t);
    expect(head.startsWith("Your step Acme: Add the adapter."), n + ": head: " + head);
    expect(await p.locator("#onb-no-acme").count() === 1, n + ": Not now is there before the adapter");
    expect(await flat(setupTab(p)) === "Settings 1", n + ": the command counts as a step of the person: " + await flat(setupTab(p)));
    await shot(p, n);
    isAdded();
    await reload(p);
    await p.waitForSelector("#pf-acme-tokens-server");
    expect(await p.locator("#onb-copy-acme").count() === 0 && await p.locator("#onb-no-acme").count() === 0, n + ": the cards replace the command");
  });
  await check("cards-adapter-command-folder", "#settings/setup", { prep: addable({ ...typed, do: "sh scripts/onboard.sh platform add acme" }, { noHelper: true }) }, async (p, n) => {
    await p.waitForSelector("#onb-copy-acme");
    const t = await flat(p.locator("#step-acme"));
    expect(t.includes("Paste this into a terminal on the computer that runs Groundcrew, in the Groundcrew folder:"), n + ": this command needs its folder: " + t);
  });

  // -- The same in Settings, and the way back: Remove adapter --
  const settings = p => p.locator("section", { has: p.locator("h2", { hasText: /^Task platforms$/ }) });
  const own = p => p.locator("section", { has: p.locator("h2", { hasText: /^Acme$/ }) });
  for (const [size, o] of two) await check("cards-adapter-settings-" + size, "#settings/platform", { ...o, prep: addable() }, async (p, n) => {
    await p.waitForSelector("#adapter-add-acme");
    const t = await flat(settings(p));
    expect(t.includes("Acme adapter " + ABOUT + " Add adapter") && !t.includes("There are none."), n + ": the adapter that is not there: " + t);
    await shot(p, n + "-add");
    await p.click("#adapter-add-acme");
    await p.waitForSelector("#adapter-acme:has-text('Adding')");
    expect((await flat(p.locator("#adapter-acme"))).endsWith("Waiting for the setup helper. You can close this page."), n + ": it runs: " + await flat(p.locator("#adapter-acme")));
    await shot(p, n + "-adds");
    w().onb.more.acme = [failedStep];
    await reload(p);
    expect((await flat(p.locator("#adapter-acme"))).includes("Not added") && await p.innerText("#adapter-add-acme") === "Try again", n + ": it failed: " + await flat(p.locator("#adapter-acme")));
    await shot(p, n + "-failed");
    isAdded();
    await reload(p);
    await p.waitForSelector("#adapter-remove-acme");
    const one = await flat(settings(p));
    expect(one.includes('Acme See "Address and secret" below Not connected') && !one.includes(" Connected") && await p.locator("#adapter-acme").count() === 0, n + ": it is there, and its settings are missing: " + one);
    await shot(p, n + "-open");
    w().platforms[0].page.cards[0] = acmeConnected();
    await reload(p);
    expect((await flat(settings(p))).includes("Acme 0 agents Connected"), n + ": it has its settings: " + await flat(settings(p)));
  });
  await check("cards-adapter-core-open", "#settings/platform", { prep: x => { onb("connect")(x); x.platforms = []; } }, async (p, n) => {
    const t = await flat(settings(p));
    expect(t.includes("There are none. Tasks come from this portal and from a terminal. You can add one when the core part in Setup is complete."), n + ": the way to an adapter before the core part is complete: " + t);
    await shot(p, n);
    await p.click("section a:has-text('Setup')");
    expect(p.url().endsWith("#settings/setup"), n + ": the link goes to Setup: " + p.url());
  });
  for (const [size, o] of two) await check("cards-adapter-remove-" + size, "#settings/platform", { ...o, prep: x => { onb("first-run-done", { partList: ["acme", "macos"], parts: { macos: "no" }, files: ["acme"] })(x); x.titles = { acme: "Acme" }; x.platforms = [acmePlatform({ can_remove: true, page: { cards: [acmeConnected()] } })]; } }, async (p, n) => {
    await p.waitForSelector("#adapter-remove-acme");
    await p.click("#adapter-remove-acme");
    const q = await flat(own(p).locator(".ask"));
    expect(q === "Remove the adapter of Acme? Acme gives no tasks to Groundcrew then. Its settings stay for the next time. Remove adapter Keep", n + ": the question: " + q);
    expect(await focusId(p) === "keep" && !w().calls.length, n + ": nothing is sent before the answer");
    await shot(p, n + "-question");
    await p.click("#keep");
    expect(await own(p).locator(".ask").count() === 0 && await focusId(p) === "adapter-remove-acme", n + ": Keep closes the question: " + await focusId(p));
    await p.click("#adapter-remove-acme");
    await p.click("#sure");
    await p.waitForSelector("section:has-text('Removing')");
    const t = await flat(settings(p));
    expect(w().removed === "acme" && t.includes("Acme Waiting for the setup helper. You can close this page. Removing") && await p.locator("#adapter-remove-acme").count() === 0, n + ": it runs: " + t);
    await shot(p, n);
    await p.click('.settings > nav a[href="#settings/setup"]');
    await p.waitForSelector("#step-acme:has-text('Removing')");
    const s = await flat(p.locator("#step-acme"));
    expect(s.includes("Waiting for the setup helper. You can close this page.") && await p.locator("#step-acme button").count() === 0, n + ": Setup shows it too: " + s);
    // It failed: the platform works as before, and the person can try it again.
    Object.assign(w().platforms[0], { can_remove: true, adapter: { action: "remove", state: "failed", text: "1 run of Acme must end first.", output: "onboard: 1 run of Acme must end first." } });
    delete w().onb.removes;
    await p.click('.settings > nav a[href="#settings/platform"]');
    await reload(p);
    await p.waitForSelector("#adapter-remove-acme");
    expect((await flat(own(p))).includes("The adapter is not removed: 1 run of Acme must end first."), n + ": the cause: " + await flat(own(p)));
    await shot(p, n + "-failed");
  });
  await check("cards-adapter-remove-runs", "#settings/platform", { prep: prep(acmePlatform({ can_remove: true, runs: 2, page: { cards: [acmeConnected()] } })) }, async (p, n) => {
    await p.waitForSelector("#adapter-remove-acme");
    expect(await p.locator("#adapter-remove-acme").isDisabled() && (await flat(own(p))).includes("You can remove the adapter when its 2 runs end."), n + ": tasks run: " + await flat(own(p)));
  });
  await check("cards-adapter-remove-no-helper", "#settings/platform", { prep: prep(acmePlatform({ can_remove: false, page: { cards: [acmeConnected()] } })) }, async (p, n) => {
    await p.waitForSelector("#pf-acme-tokens-change");
    expect(await p.locator("#adapter-remove-acme").count() === 0, n + ": no button with no setup helper");
  });
}

module.exports = { api, checks };
