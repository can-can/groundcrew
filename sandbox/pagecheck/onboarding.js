// The checks of the onboarding (#onboarding): one step on each screen, over the picture of
// an apron. run.js uses signIn() for the fake sign-ins, and checks().

const code = require("./code.js");
const claudeLink = "https://claude.com/cai/oauth/authorize?code=true&state=sample";
const codexLink = "https://auth.openai.com/codex/device";
const SAID = "I am Claude Code, and I work in a sandbox.";

// The states of a sign-in, as the broker gives them in GET /api/state.
const starts = { state: "missing", signing_in: true };
const opened = {
  claude: { ...starts, sign_in_link: claudeLink, sign_in_paste: true },
  codex: { ...starts, sign_in_link: codexLink, sign_in_code: "ABCD-12345" },
};
// signIn answers as the broker for w.signIns. The check says when the next state comes.
function signIn(w, p, json, fail) {
  const [, program, act] = p.match(/^\/api\/logins\/([a-z]+)\/(connect|code|cancel)$/) || [];
  if (!program) return fail(404, "no such path");
  if (act === "cancel") w.logins = { ...w.logins, [program]: { state: "missing" } };
  else if (act === "connect") w.logins = { ...w.logins, [program]: { ...starts } };
  else if (!json().code) return fail(400, "the code is empty");
  return { status: 202 };
}

async function checks({ world, check, expect, reload, focusId, focusSet, flat, posts, onb, firstRun, mac, multica, OUT }) {
  const w = () => world();
  const title = p => p.locator("#onboarding h1");
  const heading = async p => (await title(p).innerText()).replace(/\s+/g, " ").trim();
  const sheet = p => flat(p.locator(".sheet .stage"));
  const place = p => p.evaluate(() => location.hash);
  const comes = (p, text) => p.waitForFunction(t => (document.querySelector("#onboarding h1") || {}).textContent === t, text);
  const settle = async p => { await p.waitForFunction(() => portal.settled()); await focusSet(p); await p.waitForTimeout(100); };
  // now changes what the broker knows, and the page reads it.
  const now = async (p, change) => { change(w()); await reload(p); await settle(p); };

  // The samples of the broker. flow: the onboarding is open.
  const start = more => x => { onb("connect", { flow: true, ...more })(x); x.logins = { claude: { state: "missing" }, codex: { state: "missing" } }; x.signIns = true; };
  const agent = more => x => { onb("github", { flow: true, ...more })(x); x.signIns = true; };
  const token = more => agent({ github: "done", ...more });
  const passed = more => token({ first: firstRun(), said: SAID, ...more });
  const signs = (program, l) => x => { start()(x); x.logins[program] = l; };
  const part = (steps, more) => x => { passed({ parts: { multica: "yes" }, more: { multica: steps } })(x); Object.assign(x, more); };
  const withMac = (macs, more) => x => { passed({ parts: { macos: "yes" } })(x); Object.assign(x, { macs: mac.list(...macs) }, more); };
  // An adapter that is not installed. step: the step acme_add, when the person said yes.
  const ABOUT = "Agents start from a ticket of Acme. You need a token of Acme.";
  const adds = (step, more) => x => { passed({ partList: ["acme", "macos"], adds: { acme: ABOUT }, parts: step ? { acme: "yes" } : {}, more: { acme: step ? [step] : [] }, ...more })(x); x.titles = { acme: "Acme" }; x.platforms = []; };
  const wait = { state: "todo", detail: "Groundcrew waits for the Multica settings." };
  const todo = { state: "todo" }, done = { state: "done" };
  const click = id => p => p.click("[id='" + id + "']");
  const running = more => firstRun({ state: "running", seconds: 4, exit_code: null, output: [], ...more });

  // -- Each screen: its title, its texts and its picture --
  const T = "Which repositories can it use?", C = "Sign in to Claude Code";
  const screens = {
    welcome: ["welcome", start(), null, "Let’s get your agent ready", ["Two things need you", "Start", "Docker", "Sandbox", "This computer is ready.", "Skip to the portal"]],
    "welcome-checks": ["welcome", start({ check: "running" }), null, "Let’s get your agent ready", ["Groundcrew checks the sandbox. You can start now."]],
    "welcome-download": ["welcome", start({ download: { percent: 62, state: "running" } }), null, "Let’s get your agent ready", ["The sandbox downloads: 62%. You can start now.", "Start"]],
    "welcome-programs": ["welcome", start({ download: { percent: 100, state: "running" } }), null, "Let’s get your agent ready", ["The programs go into the sandbox. You can start now."]],
    program: ["program", start(), null, "Who does the work?", ["Claude Code", "With your Claude subscription", "Codex", "With your ChatGPT subscription"]],
    "program-one": ["program", agent(), null, "Who does the work?", ["Signed in", "Continue"]],
    "program-missing": ["program", x => { start({ prefix: "groundcrew" })(x); x.logins.claude = { state: "missing", missing: true, can_sign_in: false }; }, null, "Who does the work?", ["Not in the sandbox. On the Docker host, run: groundcrew update", "With your ChatGPT subscription"]],
    "signin-missing": ["signin/claude", x => { start({ prefix: "groundcrew" })(x); x.logins.claude = { state: "missing", missing: true, can_sign_in: false }; }, null, C, ["The install could not get Claude Code. Run this command on the Docker host:", "groundcrew update"]],
    "signin-download": ["signin/claude", start({ download: { percent: 62, state: "running" } }), null, C, ["The sandbox downloads: 62%", "Then the sign-in starts by itself.", "Choose the repositories now"]],
    "signin-programs": ["signin/claude", start({ download: { percent: 100, state: "running" } }), null, C, ["The programs go into the sandbox", "On an old computer this takes some minutes.", "Then the sign-in starts by itself."]],
    "signin-start": ["signin/claude", start(), null, C, ["Each task of Claude Code uses this sign-in in its sandbox.", "Start the sign-in"]],
    "signin-wait": ["signin/claude", signs("claude", starts), null, C, ["Groundcrew prepares a separate sandbox"]],
    "signin-open": ["signin/claude", signs("claude", opened.claude), null, C, ["Open the Claude sign-in page", "I have the code"]],
    "signin-code": ["signin/claude", signs("claude", opened.claude), click("onb-have"), C, ["Code from the sign-in page", "It continues by itself after you paste."]],
    "signin-device": ["signin/codex", signs("codex", opened.codex), null, "Sign in to Codex", ["ABCD-12345", "Copy the code and open the page"]],
    "signin-fault": ["signin/claude", signs("claude", { state: "missing", sign_in_error: "the code is not correct" }), null, "The sign-in did not work", ["The code is not correct. Nothing is changed: try it again.", "Try again"]],
    "signin-kept": ["signin/claude", x => { agent()(x); x.logins = { claude: { state: "ending", sign_in_error: "the program ended with exit code 1" } }; }, null, "The last sign-in did not work", ["The program ended with exit code 1. Claude Code works with the sign-in from before.", "Continue", "Sign in again"]],
    "signin-done": ["signin/claude", agent(), null, "Claude Code is signed in", ["Continue", "Sign in again"]],
    github: ["github", agent(), null, T, ["Connect GitHub", "For an organization", "Use a token", "Skip for now", "a token shows only GitHub Actions and commit statuses", "it can read only public repositories, and it cannot push"]],
    "github-field": ["github", agent(), click("onb-have"), T, ["GitHub token", "The broker keeps the token. The sandbox of a task cannot see it."]],
    "github-refused": ["github", agent({ github: "failed" }), null, T, ["GitHub refused the token (HTTP 401).", "Create a new token on GitHub"]],
    "github-check": ["github", agent({ github: "running" }), null, T, ["Groundcrew asks GitHub"]],
    "github-app-half": ["github", x => { agent()(x); x.code = [code.app({ state: "pending", repos: [], repos_known: false })]; }, null, "Select the repositories", ["GitHub made the app.", "Continue on GitHub", "Start again", "Use a token", "Skip for now"]],
    "github-app-done": ["github", token({ token: { way: "app", login: "ada", ends: null, ends_soon: false, repos_known: true, repos: ["ada/tool"], repo_count: 1, more_repos: false } }), null, "GitHub is connected", ["Groundcrew can use 1 repository.", "ada/tool", "The broker keeps the key of the app.", "Continue"]],
    "github-done": ["github", token(), null, "GitHub accepts the token", ["Continue"]],
    "github-repos": ["github", token({ token: { login: "ada", ends: "2027-02-25T08:00:00Z", ends_soon: false, repos_known: true, repos: ["ada/shop-app", "ada/shop-api"], repo_count: 2, more_repos: false } }), null, "GitHub accepts the token",
      ["Groundcrew can use 2 repositories. The token ends on", "ada/shop-app", "ada/shop-api", "The broker keeps the token. The sandbox of a task cannot see it.", "Continue"]],
    "github-many-repos": ["github", token({ token: { ends: null, ends_soon: false, repos_known: true, repos: Array.from({ length: 20 }, (x, i) => "ada/repository-" + (i + 1)), repo_count: 100, more_repos: true } }), null, "GitHub accepts the token",
      ["Groundcrew can use 100 repositories or more.", "ada/repository-20", "and more", "Continue"]],
    task: ["task", token(), null, "Give it the first task", ["Write the file hello.txt", "Start the task", "Claude Code does it in a new sandbox. This uses a small part of your subscription."]],
    "task-two": ["task", x => { token()(x); x.onb.programs = ["claude", "codex"]; }, null, "Give it the first task", ["Claude Code", "Codex"]],
    run: ["run", token({ first: running() }), null, "Claude Code works", ["The sandbox starts", "The agent writes its answer", "The result comes back", "4 s"]],
    "run-writes": ["run", token({ first: running({ seconds: 19, output: ["I make the file hello.txt."] }) }), null, "Claude Code works", ["The sandbox starts : done", "I make the file hello.txt."]],
    "run-failed": ["run", token({ first: firstRun({ state: "failed", exit_code: 1, error: "", output: ["Error: the model does not answer"] }) }), null, "The first task did not end well", ["Exit code 1. You can start it again.", "Error: the model does not answer", "Run it again"]],
    done: ["done", passed(), null, SAID, ["These are the first words of Claude Code. They are in hello.txt.", "It took 38 s.", "Give the next task", "Connect more"]],
    "done-no-file": ["done", passed({ noFile: true, said: "" }), null, "Your first task is done", ["Claude Code wrote the file hello.txt in a sandbox."]],
    more: ["more", passed(), null, "What else do you want to connect?", ["Connectors", "Multica", "Its tasks run in Groundcrew", "A Mac", "Agents test iPhone and iPad apps", "Open the portal"]],
    tools: ["tools", x => { passed()(x); for (const s of x.services) s.connected = s.way === "ready"; }, null, "Which tools does it need?", ["Linear", "Notion", "Slack", "Groundcrew keeps the key."]],
    "tools-connected": ["tools", passed(), null, "Which tools does it need?", ["Connected"]],
    "tools-search": ["tools", passed(), async p => { await p.fill("#onb-find", "sample"); await p.waitForSelector("#onb-tool-samplecrm"); }, "Which tools does it need?", ["Sample CRM", "Sample Desk", "One more step"]],
    "tools-none": ["tools", passed(), async p => { await p.fill("#onb-find", "zzz"); await p.waitForSelector("text=No service matches"); }, "Which tools does it need?", ["No service matches “zzz”."]],
    "tools-off": ["tools", x => { passed()(x); x.noConnectors = true; }, null, "Which tools does it need?", ["The connector of this installation is off."]],
    "tool-key": ["tools/notion", passed(), null, "Connect Notion", ["Make an internal integration in Notion", "Integration token", "Groundcrew checks it after you paste."]],
    "tool-account": ["tools/samplecrm", passed(), null, "Connect Sample CRM", ["Connect with Service account", "Private key", "Connect"]],
    "tool-app": ["tools/sampledesk", passed(), null, "Connect Sample Desk", ["Sample Desk takes no key.", "/oauth/callback", "Make an app of the type public client.", "Open the page of Sample Desk", "I have the app"]],
    "tool-app-values": ["tools/sampledesk", passed(), click("onb-have"), "Connect Sample Desk", ["Client ID", "Subdomain", "Save"]],
    "tool-app-go": ["tools/slack", passed(), null, "Sign in at Slack", ["Groundcrew has the values of your app.", "Sign in at Slack", "Change the app"]],
    "tool-level": ["tools/linear", passed(), null, "Linear is connected", ["What can agents do here?", "Read only", "2 actions", "Read and write", "+2 actions", "All", "+1 action", "Done"]],
    "tool-try": ["tools/linear/try", passed(), null, "Connected. Now try it", ["Look at the issues in Linear", "Give this task", "Connect one more tool"]],
    "tool-ready": ["tools/hackernews", passed(), null, "Hacker News is ready", ["What can agents do here?", "Done"]],
    "tool-reads-only": ["tools/googlecalendar", x => { passed()(x); Object.assign(x.services.find(s => s.service === "googlecalendar"), { connected: true, access: { all: true, scopes: [], agents: [] } }); }, null, "Connected. Now try it", ["Use Google Calendar to look up something", "Give this task"]],
    "tool-for-nobody": ["tools/googlecalendar", x => { passed()(x); x.services.find(s => s.service === "googlecalendar").connected = true; }, null, "Google Calendar is connected", ["What can agents do here?", "All your agents get it.", "Done"]],
    "tool-gone": ["tools/nothing", passed(), null, "Connect a service", ["there is no service nothing", "Try again"]],
    "part-question": ["part/multica", passed(), null, "Connect Multica", ["Connect Multica so its tasks run in Groundcrew sandboxes."]],
    "part-form": ["part/multica", part(multica.states(todo, wait, todo)), null, "Address and tokens", ["Multica: step 1 of 3", "Address of the Multica backend", "Connect"]],
    "part-waits": ["part/multica", part(multica.states(done, { state: "running", detail: "The Multica daemon starts." }, todo), { multica: multica.view() }), null, "Runtime online", ["Multica: step 2 of 3", "The Multica daemon starts.", "There is no step for you."]],
    "part-person": ["part/multica", part(multica.states(done, done, todo), { multica: multica.view() }), null, "First issue", ["Multica: step 3 of 3", "Give an issue to this agent.", "Open Multica"]],
    "part-done": ["part/multica", part(multica.states(done, done, done), { multica: multica.view() }), null, "Multica is connected", ["Its tasks run in Groundcrew now.", "Open the portal", "Connect more"]],
    "part-add": ["part/acme", adds(), null, "Add the Acme adapter", [ABOUT, "Add adapter"]],
    "part-adds": ["part/acme", adds({ id: "acme_add", who: "groundcrew", state: "running", detail: "Getting the adapter", progress: { done: 1.2e9, total: 2.5e9 } }), null, "Groundcrew adds the adapter", ["Getting the adapter: 48%. You can close this page.", "This screen continues when the adapter answers."]],
    "part-add-failed": ["part/acme", adds({ id: "acme_add", state: "failed", act: "add_adapter", detail: "The disk of the Docker host is full: 1.1 GB is free, and this needs 3 GB.", output: "Getting the adapter" }), null, "The adapter is not added", ["1.1 GB is free, and this needs 3 GB.", "Getting the adapter", "Try again"]],
    "part-add-command": ["part/acme", adds({ id: "acme_add", who: "terminal", state: "todo", do: "docker exec groundcrew groundcrew platform add acme" }, { noHelper: true }), null, "Add the Acme adapter", ["Paste this into a terminal on the computer that runs Groundcrew:", "docker exec groundcrew groundcrew platform add acme", "Copy", "This screen continues when the command ends."]],
    "mac-question": ["mac", passed(), null, "Add a Mac", ["You need an Apple silicon Mac"]],
    "mac-form": ["mac", withMac([]), null, "Which Mac?", ["Name of the Mac", "Address of the Docker host", "Add the Mac"]],
    "mac-join": ["mac", withMac([mac.mac("mini-1", "waits")]), async p => { await p.click("#mac-code-mini-1"); await p.waitForSelector("#mac-copy-mini-1"); }, "Run this command on the Mac", ["curl", "The code works one time", "Groundcrew waits for the Mac"]],
    "mac-works": ["mac", withMac([mac.mac("mini-1", "image")]), null, "The Mac is connected", ["It does the rest alone.", "Mac online : done", "VM image", "One hour or more", "Open the portal"]],
    "mac-failed": ["mac", withMac([mac.mac("mini-1", "image-failed")]), null, "VM image: failed", ["150 GB are necessary.", "Try again"]],
    "mac-ready": ["mac", withMac([mac.mac("mini-1", "done")]), null, "The Mac is ready", ["Agents can test apps on it now.", "The film is of the check"]],
    "fault-images": ["welcome", start({ images: "failed" }), null, "The images are not ready", ["The build of the images failed.", "in the Groundcrew folder", "sh scripts/onboard.sh install", "This screen continues when the command ends."]],
    "fault-images-release": ["welcome", start({ images: "failed", prefix: "groundcrew" }), null, "The images are not ready", ["Run the install command again on the Docker host. It repairs only", "groundcrew install"]],
    "fault-download": ["program", start({ download: { percent: 40, state: "stopped" }, prefix: "groundcrew" }), null, "The download stopped", ["The download of the sandbox stopped at 40%. Run the install command again on the Docker host. It continues where it stopped.", "groundcrew install", "This screen continues when the command runs."]],
    "fault-sandbox": ["task", token({ check: "failed" }), null, "The sandbox did not start", ["Codex: no answer.", "Check again"]],
  };
  const sizes = [["computer-light", { width: 1280, height: 800 }], ["computer-dark", { width: 1440, scheme: "dark" }], ["phone-light", { width: 390, height: 844 }], ["phone-dark", { width: 360, height: 640, scheme: "dark" }]];
  for (const [name, [address, prep, act, head, texts]] of Object.entries(screens)) for (const [size, o] of sizes) await check("onboarding-" + name + "-" + size, "#onboarding/" + address, { ...o, prep, onboarding: true, calm: true }, async (p, n) => {
    await settle(p);
    if (act) await act(p);
    await comes(p, head).catch(() => {});
    expect(await heading(p) === head, n + ": the title: " + await heading(p));
    expect(await p.locator("#onboarding h1").count() === 1, n + ": one title");
    const text = await flat(p.locator("#onboarding"));
    for (const x of texts) expect(text.includes(x), n + ": no text “" + x + "” in: " + text);
    expect(!/undefined|null|NaN|\[object/.test(text), n + ": a bad text: " + text);
    // One main button at most, no text that is cut, and no side scroll in the sheet.
    expect(await p.locator(".stage .big, .stage button.main").count() < 2, n + ": more than one main button");
    const bad = await p.evaluate(() => [...document.querySelectorAll(".sheet *")].filter(e => !e.closest(".cmd, .runlog, svg, .unseen, .lastline") && e.tagName !== "OPTION" && getComputedStyle(e).display !== "inline" && (e.scrollWidth > e.clientWidth + 1 || e.getBoundingClientRect().right > innerWidth)).map(e => e.tagName + "." + e.className));
    expect(!bad.length, n + ": cut or wider than its box: " + bad.join(", "));
    const small = await p.evaluate(() => [...document.querySelectorAll(".sheet *")].filter(e => [...e.childNodes].some(x => x.nodeType === 3 && x.textContent.trim()) && e.getClientRects().length && parseFloat(getComputedStyle(e).fontSize) < 13).map(e => e.tagName + "." + e.className));
    expect(!small.length, n + ": text below 13 px: " + small.join(", "));
    await p.waitForTimeout(250);
    await p.screenshot({ path: `${OUT}/${n}.png` });
  });

  // -- The complete way, with the keyboard only --
  // key goes with Tab to the control id and presses Enter there.
  const key = async (p, id) => {
    for (let i = 0; i < 14 && await focusId(p) !== id; i++) await p.keyboard.press("Tab");
    expect(await focusId(p) === id, "the keyboard does not come to " + id + ", but to " + await focusId(p));
    await p.keyboard.press("Enter");
  };
  const paste = (p, text) => p.evaluate(t => {
    const e = document.activeElement;
    e.dispatchEvent(new ClipboardEvent("paste", { bubbles: true }));
    document.execCommand("insertText", false, t);
  }, text);
  const leaks = (p, text) => p.evaluate(t => {
    const out = [];
    if (document.documentElement.outerHTML.includes(t)) out.push("DOM");
    if ([...document.querySelectorAll("input,textarea")].some(e => e.value.includes(t))) out.push("field");
    if (portal.memory().includes(t)) out.push("variable");
    if (location.href.includes(t)) out.push("URL");
    if (JSON.stringify({ ...localStorage, ...sessionStorage }).includes(t)) out.push("storage");
    return out.join(", ");
  }, text);
  await check("onboarding-way", "", { prep: x => { start()(x); for (const s of x.services) s.connected = s.way === "ready"; }, onboarding: true }, async (p, n) => {
    await p.context().route(/claude\.com|github\.com/, r => r.fulfill({ body: "the page of the service" }));
    await comes(p, "Let’s get your agent ready");
    expect(await place(p) === "#onboarding/welcome", n + ": a new installation opens the onboarding: " + await place(p));
    expect(await focusId(p) === "" && await p.evaluate(() => document.activeElement.tagName) === "H1", n + ": the title has the focus");
    await key(p, "onb-start");
    await comes(p, "Who does the work?");
    await key(p, "onb-pick-claude");
    await comes(p, "Sign in to Claude Code");
    await settle(p);
    expect(posts() === "/api/logins/claude/connect {}", n + ": the sign-in starts one time: " + posts());
    expect((await sheet(p)).includes("Groundcrew prepares a separate sandbox"), n + ": the wait for the sign-in");
    await now(p, x => { x.logins.claude = opened.claude; });
    const link = p.locator("#onb-open");
    expect(await link.getAttribute("href") === claudeLink && await link.getAttribute("rel") === "noopener noreferrer", n + ": the link to Claude");
    await key(p, "onb-open"); // a new tab
    await p.bringToFront();
    await p.waitForSelector("#send-claude-in");
    expect(await focusId(p) === "send-claude-in", n + ": the field of the code has the focus");
    await paste(p, "sample-code-1234");
    await p.waitForSelector("text=Groundcrew checks the code");
    expect(posts().endsWith('/api/logins/claude/code {"code":"sample-code-1234"}'), n + ": a paste sends the code: " + posts());
    await now(p, x => { x.logins.claude = { state: "ok" }; x.onb.programs = ["claude"]; });
    await comes(p, "Claude Code is signed in");
    await comes(p, "Which repositories can it use?"); // by itself
    expect(await place(p) === "#onboarding/github", n + ": the address of GitHub");
    await key(p, "onb-have");
    await p.waitForSelector("#onb-save-in");
    const page = new URL(await p.locator("#onb-open-again").getAttribute("href"));
    expect(page.pathname === "/settings/personal-access-tokens/new" && page.searchParams.get("contents") === "write" && page.searchParams.get("pull_requests") === "write", n + ": the page of GitHub has the two permissions: " + page);
    await paste(p, "sample-token-bad");
    await p.waitForSelector("#onb-save-in-error");
    expect((await sheet(p)).includes("GitHub refused the token (HTTP 401).") && await focusId(p) === "onb-save-in", n + ": a bad token stays on the screen, and the field has the focus: " + await focusId(p));
    expect(await p.inputValue("#onb-save-in") === "" && !await leaks(p, "sample-token-bad"), n + ": the page keeps the token: " + await leaks(p, "sample-token-bad"));
    await p.keyboard.type("sample-token-good");
    expect(!posts().includes("sample-token-good"), n + ": typed text is sent before Enter");
    await p.keyboard.press("Enter");
    await comes(p, "GitHub accepts the token");
    expect(!await leaks(p, "sample-token-good"), n + ": the page keeps the token: " + await leaks(p, "sample-token-good"));
    await comes(p, "Give it the first task");
    await key(p, "onb-run");
    await comes(p, "Claude Code works");
    expect(posts().endsWith('/api/onboarding/first-run {"program":"claude"}') && await place(p) === "#onboarding/run", n + ": the first task: " + posts());
    await now(p, x => { x.onb.first = running({ seconds: 9, output: ["I make the file."] }); });
    expect(await p.locator(".marks .ok").count() === 1 && (await sheet(p)).includes("I make the file."), n + ": the marks of the run");
    await now(p, x => { x.onb.first = firstRun(); x.onb.said = SAID; });
    await comes(p, SAID);
    expect(await place(p) === "#onboarding/done", n + ": the address of the result");
    await key(p, "onb-more");
    await comes(p, "What else do you want to connect?");
    await settle(p);
    expect(posts().endsWith('/api/onboarding/flow {"open":false}'), n + ": the end of the onboarding: " + posts());
    await key(p, "onb-tools");
    await comes(p, "Which tools does it need?");
    await key(p, "onb-tool-notion");
    await comes(p, "Connect Notion");
    await p.waitForSelector("[id='do:conn-key:notion-in']");
    expect(await focusId(p) === "do:conn-key:notion-in", n + ": the field of the key has the focus: " + await focusId(p));
    await paste(p, "bad-key-");
    await now(p, () => {});
  });

  await check("onboarding-tool-connect", "#onboarding/tools", { prep: x => { passed()(x); for (const s of x.services) s.connected = s.way === "ready"; }, onboarding: true, calm: true }, async (p, n) => {
    await p.click("#onb-tool-notion");
    const field = "[id='do:conn-key:notion-in']";
    await p.waitForSelector(field);
    await p.fill(field, "bad-key");
    await p.keyboard.press("Enter");
    await p.waitForSelector("text=Invalid API key");
    expect(await p.inputValue(field) === "" && !await leaks(p, "bad-key"), n + ": the page keeps the key: " + await leaks(p, "bad-key"));
    await p.focus(field);
    await paste(p, "sample-key-good");
    await comes(p, "Notion is connected");
    expect(!await leaks(p, "sample-key-good"), n + ": the page keeps the key: " + await leaks(p, "sample-key-good"));
    await settle(p);
    expect(await p.locator(".line.on").count() === 2, n + ": the van has its line to the tower: " + await p.locator(".line.on").count());
    expect(await p.locator(".line.writes").count() === 0, n + ": the lights go one way for “Read only”");
    await p.click("label:has-text('Read and write')");
    expect(await p.locator(".line.writes").count() === 2, n + ": the lights go both ways for “Read and write”");
    await p.click("[id='do:conn-level:notion']");
    await comes(p, "Connected. Now try it");
    expect(posts().endsWith('/api/connectors/notion/level {"level":"write"}') && await place(p) === "#onboarding/tools/notion/try", n + ": the level: " + posts());
    await p.click("#onb-back");
    await comes(p, "Notion is connected");
    await p.click("#onb-back");
    await comes(p, "Which tools does it need?");
    expect((await flat(p.locator("#onb-tool-notion"))).includes("Connected"), n + ": the tile tells that it is connected");
    await p.goto(p.url().replace(/#.*/, "#onboarding/tools/notion/try"));
    await p.click("#onb-give");
    await p.waitForSelector("#task-prompt");
    expect((await p.inputValue("#task-prompt")).startsWith("Read the product notes in Notion."), n + ": the task is in the field: " + await p.inputValue("#task-prompt"));
    // The text stays when the person closes the form, until the task starts.
    await p.keyboard.press("Escape");
    await p.waitForFunction(() => !document.querySelector("dialog[open]"));
    await p.click('nav[aria-label=Pages] a[href="#tasks"]:visible');
    await p.click("#new-task:visible, .new-task:visible");
    expect((await p.inputValue("#task-prompt")).startsWith("Read the product notes in Notion."), n + ": the text stays: " + await p.inputValue("#task-prompt"));
  });

  await check("onboarding-tool-app", "#onboarding/tools/sampledesk", { prep: passed(), onboarding: true, calm: true, leaves: true }, async (p, n) => {
    await p.click("#onb-have");
    await p.fill("[id='onb-app-:id']", "client-1");
    await p.click("[id='do:conn-cid:sampledesk']");
    await p.waitForSelector("text=the field “Subdomain” is necessary");
    await p.fill("#onb-app-subdomain", "acme");
    await p.fill("#onb-app-signingKey", "sample-signing-key");
    await p.keyboard.press("Enter");
    await comes(p, "Sign in at Sample Desk");
    expect(posts().includes('"extra":{"subdomain":"acme"},"secret_extra":{"signingKey":"sample-signing-key"}') && !await leaks(p, "sample-signing-key"), n + ": the values of the app: " + posts());
    await p.click("[id='do:oauth:sampledesk']");
    await p.waitForURL(/oauth-start/);
    expect(posts().endsWith('/api/connectors/sampledesk/connect {"from":"onboarding"}'), n + ": the service sends the browser back here: " + posts());
  });

  // -- The state is that of the broker: a new load of the page stays at the screen --
  for (const [name, [address, prep, act, head]] of Object.entries(screens)) if (!act) await check("onboarding-reload-" + name, "#onboarding/" + address, { prep, onboarding: true, calm: true }, async (p, n) => {
    await p.reload();
    await comes(p, head).catch(() => {});
    expect(await heading(p) === head && await place(p) === "#onboarding/" + address, n + ": after a new load: " + await heading(p) + " at " + await place(p));
  });
  for (const [name, address, prep, want] of [
    ["run-too-early", "run", start(), "program"], ["task-too-early", "task", start(), "program"], ["tools-too-early", "tools/linear", agent(), "github"], ["no-such-screen", "abc", token(), "task"],
    ["open-sign-in", "", signs("codex", opened.codex), "signin/codex"], ["passed", "", passed({ flow: false }), "more"], ["result", "", passed(), "done"],
  ]) await check("onboarding-address-" + name, "#onboarding" + (address && "/" + address), { prep, onboarding: true, calm: true }, async (p, n) => {
    await settle(p);
    expect(await place(p) === "#onboarding/" + want, n + ": the first step that can be open: " + await place(p));
  });

  // -- Who sees it --
  await check("onboarding-link", "#link=good-code", { prep: x => { start()(x); x.signedIn = false; }, onboarding: true }, async (p, n) => {
    await comes(p, "Let’s get your agent ready");
    expect(await place(p) === "#onboarding/welcome" && !(await p.content()).includes("good-code"), n + ": the link of a new installation: " + await place(p));
  });
  await check("onboarding-not-for-old", "", { prep: onb("first-run-done") }, async (p, n) => {
    expect(await p.locator("#onboarding").count() === 0 && /^(1 agent works|No agent works)/.test(await p.innerText("#page h1")), n + ": a complete installation opens the page Now: " + await p.innerText("#page h1"));
    await p.click('nav[aria-label=Pages] a[href="#settings"]:visible');
    await p.click("#setup-onboarding");
    await comes(p, "What else do you want to connect?");
  });
  await check("onboarding-leave", "", { prep: start(), onboarding: true, leaves: true }, async (p, n) => {
    await p.click("#onb-leave");
    await p.waitForSelector("nav[aria-label=Pages]:visible");
    await settle(p);
    expect(posts() === '/api/onboarding/flow {"open":false}' && await place(p) === "#settings/setup", n + ": Skip opens Setup: " + posts() + " at " + await place(p));
    await p.goto(p.url().replace(/#.*/, ""));
    await p.reload();
    await p.waitForSelector("nav[aria-label=Pages]:visible");
    expect(await p.locator("#onboarding").count() === 0, n + ": it does not come back by itself");
    await p.click('nav[aria-label=Pages] a[href="#settings"]:visible');
    await p.click("#setup-onboarding");
    await comes(p, "Let’s get your agent ready");
  });

  // -- Small things that hold a person --
  await check("onboarding-back", "#onboarding/program", { prep: agent(), onboarding: true, calm: true }, async (p, n) => {
    await p.click("#onb-pick-claude");
    await comes(p, "Claude Code is signed in");
    await p.waitForTimeout(2600);
    expect(await place(p) === "#onboarding/signin/claude", n + ": a person who comes back stays there: " + await place(p));
    await p.click("#onb-back");
    await comes(p, "Who does the work?");
    expect(await p.locator(".stage.back").count() === 1 && await p.evaluate(() => document.activeElement.tagName) === "H1", n + ": the screen comes from the left, and its title has the focus");
    expect(!posts(), n + ": a look at a step changes nothing: " + posts());
    await p.click("#onb-continue");
    await comes(p, "Which repositories can it use?");
  });
  await check("onboarding-github-app", "#onboarding/github", { prep: agent(), onboarding: true, calm: true, leaves: true }, async (p, n) => {
    await p.click("#onb-org-on");
    await p.click("#onb-app");
    await p.waitForSelector("text=Give the name of the organization.");
    await p.fill("#onb-org", "globex");
    await p.click("#onb-app");
    await p.waitForURL(/oauth-start\?github=app/);
    expect(posts() === '/api/code-accounts/app {"org":"globex","from":"onboarding"}', n + ": " + posts());
  });
  // The person selected the wrong account at GitHub: there is a way back.
  await check("onboarding-github-again", "#onboarding/github", { prep: x => { agent()(x); x.code = [code.app({ state: "pending", repos: [], repos_known: false })]; }, onboarding: true, calm: true }, async (p, n) => {
    await p.click("#onb-again");
    await p.waitForSelector("#onb-app");
    expect(await p.locator("#onb-org-on, #onb-have, #onb-skip").count() === 3, n + ": all ways are there");
  });
  await check("onboarding-skip-github", "#onboarding/github", { prep: agent(), onboarding: true, calm: true }, async (p, n) => {
    await p.click("#onb-skip");
    await comes(p, "Give it the first task");
    expect(posts() === '/api/onboarding/github {"skip":true}', n + ": " + posts());
    await p.click("#onb-back");
    await comes(p, "Which repositories can it use?");
    await p.click("#onb-skip");
    await comes(p, "Give it the first task");
    expect(w().calls.length === 1, n + ": the step is skipped one time: " + posts());
  });
  await check("onboarding-adapter", "#onboarding/more", { prep: adds(), onboarding: true, calm: true }, async (p, n) => {
    await settle(p);
    const choice = await flat(p.locator("#onb-yes-acme"));
    expect(choice === "Acme Its tasks run in Groundcrew", n + ": the choice: " + choice);
    await p.click("#onb-yes-acme");
    await comes(p, "Add the Acme adapter");
    expect(!w().calls.length, n + ": the choice alone does not add it: " + posts());
    await p.click("#adapter-add-acme");
    await comes(p, "Groundcrew adds the adapter");
    expect(posts() === "/api/platforms/acme/adapter {}" && (await sheet(p)).includes("Waiting for the setup helper. You can close this page."), n + ": one click adds it: " + posts());
    await p.goto(p.url().replace(/#.*/, "#onboarding/more"));
    await comes(p, "What else do you want to connect?");
    expect(await flat(p.locator("#onb-yes-acme")) === "Acme Groundcrew adds the adapter", n + ": the choice shows the work: " + await flat(p.locator("#onb-yes-acme")));
    await p.click("#onb-yes-acme");
    await comes(p, "Groundcrew adds the adapter");
    await now(p, x => { x.platforms = [{ name: "acme", title: "Acme", connected: true, runs: 0, page: { cards: [{ id: "tokens", title: "Address and secret", who: "person", state: "todo", rev: "1", fields: [{ id: "server", label: "Address of Acme" }], actions: [{ id: "save", text: "Connect", look: "main", form: true }] }] } }]; Object.assign(x.onb, { files: ["acme"], more: { acme: [{ id: "acme_tokens", state: "todo" }] } }); });
    await comes(p, "Address and secret");
    expect((await sheet(p)).includes("Acme: step 1 of 1"), n + ": the form comes by itself: " + await sheet(p));
  });
  await check("onboarding-code-again", "#onboarding/signin/claude", { prep: signs("claude", opened.claude), onboarding: true, calm: true }, async (p, n) => {
    await p.click("#onb-have");
    await p.keyboard.type("wrong");
    await p.keyboard.press("Enter");
    await p.click("#onb-code-again"); // the program asks for the code again
    await p.waitForSelector("#send-claude-in");
    await now(p, x => { x.logins.claude = { state: "missing", sign_in_error: "the program ended with exit code 1" }; });
    await comes(p, "The sign-in did not work");
    await p.click("#login-claude");
    await p.waitForSelector("text=Groundcrew prepares a separate sandbox");
  });
  await check("onboarding-cancel", "#onboarding/signin/claude", { prep: signs("claude", starts), onboarding: true, calm: true }, async (p, n) => {
    await p.click("#onb-cancel"); // the program gives no link
    await p.waitForSelector("#login-claude");
    expect(posts() === "/api/logins/claude/cancel {}", n + ": " + posts());
    await p.click("#login-claude");
    await p.waitForSelector("text=Groundcrew prepares a separate sandbox");
  });
  // A new sign-in that does not work is no success, and the one from before stays.
  await check("onboarding-sign-in-again", "#onboarding/signin/claude", { prep: agent(), onboarding: true, calm: true }, async (p, n) => {
    await p.click("#onb-sign-in-again");
    await p.waitForSelector("text=Groundcrew prepares a separate sandbox");
    await now(p, x => { x.logins.claude = { state: "ok", sign_in_error: "the program ended with exit code 1" }; });
    await comes(p, "The last sign-in did not work");
    await p.waitForTimeout(2600);
    expect(await place(p) === "#onboarding/signin/claude", n + ": the person reads the reason: " + await place(p));
  });
  // hold keeps the answer to a POST back until the call of its result.
  const hold = async (p, path) => {
    let release;
    const held = new Promise(done => { release = done; });
    await p.route("**" + path, async r => { const response = await r.fetch(); await held; await r.fulfill({ response }); });
    return async () => { release(); await settle(p); await p.waitForTimeout(200); };
  };
  await check("onboarding-late-answer", "#onboarding/task", { prep: token(), onboarding: true, calm: true }, async (p, n) => {
    const run = await hold(p, "/api/onboarding/first-run");
    await p.click("#onb-run");
    await p.click("#onb-back");
    await run();
    expect(await place(p) === "#onboarding/github", n + ": the end of the action pulls the person: " + await place(p));
    await p.goto(p.url().replace(/#.*/, "#onboarding/more"));
    await now(p, x => { x.onb.first = firstRun(); });
    await p.goto(p.url().replace(/#.*/, "#onboarding/more"));
    const part = await hold(p, "/api/onboarding/parts");
    await p.click("#onb-yes-multica");
    await p.click("#onb-leave");
    await p.waitForSelector("nav[aria-label=Pages]:visible");
    await part();
    expect(await place(p) === "#now", n + ": the end of the choice pulls the person back: " + await place(p));
  });
  await check("onboarding-other-program", "#onboarding/run", { prep: x => { token({ first: firstRun({ state: "failed", exit_code: 1, output: ["You are at your limit."] }) })(x); x.onb.programs = ["claude", "codex"]; }, onboarding: true, calm: true }, async (p, n) => {
    await comes(p, "The first task did not end well");
    await p.click("#onb-back");
    await comes(p, "Give it the first task");
    await p.goto(p.url().replace(/#.*/, "#onboarding/run"));
    await p.selectOption("#onb-program", "codex");
    await p.click("#onb-run");
    await comes(p, "Codex works");
    expect(posts() === '/api/onboarding/first-run {"program":"codex"}', n + ": " + posts());
  });
  // After a start of the broker, it checks the GitHub token again. This does not move the person.
  await check("onboarding-token-again", "#onboarding/tools/linear", { prep: passed({ github: "running" }), onboarding: true, calm: true }, async (p, n) => {
    await comes(p, "Linear is connected");
    await now(p, x => { x.onb.github = "failed"; });
    expect(await place(p) === "#onboarding/tools/linear", n + ": " + await place(p));
  });
  // A long name of one word stays in one piece on a phone, and each button of the GitHub screen is visible.
  for (const width of [360, 390]) await check("onboarding-phone-" + width, "#onboarding/tools", { prep: passed(), onboarding: true, calm: true, width, height: width === 360 ? 740 : 844 }, async (p, n) => {
    const lines = await p.locator("#onb-tool-linear b").evaluate(e => { const one = e.getBoundingClientRect().height; e.textContent = "AccuWeather"; return e.getBoundingClientRect().height / one; });
    expect(lines === 1, n + ": the name has " + lines + " lines");
    await now(p, x => { agent()(x); });
    await p.goto(p.url().replace(/#.*/, "#onboarding/github"));
    await comes(p, T);
    const low = await p.locator("#onb-skip").evaluate(e => e.closest(".stage").getBoundingClientRect().bottom - e.getBoundingClientRect().bottom);
    expect(low > 20, n + ": Skip for now is " + low + " px above the end of the sheet");
  });
  await check("onboarding-leave-fails", "#onboarding/task", { prep: token(), onboarding: true, calm: true, gives500: true }, async (p, n) => {
    await p.route("**/api/onboarding/flow", r => r.fulfill({ status: 500, contentType: "application/json", body: '{"error":"the disk is full"}' }));
    await p.click("#onb-leave");
    await p.waitForSelector("nav[aria-label=Pages]:visible");
    await p.waitForFunction(() => document.querySelector("#message").textContent === "Not done: the disk is full");
  });
  // The person signs in before the sandbox is there: the sign-in waits, and starts by itself.
  await check("onboarding-download", "#onboarding/program", { prep: start({ download: { percent: 10, state: "running" } }), onboarding: true, calm: true }, async (p, n) => {
    await p.click("#onb-pick-claude");
    await comes(p, "Sign in to Claude Code");
    await settle(p);
    expect(posts() === "" && (await sheet(p)).includes("The sandbox downloads: 10%"), n + ": no sign-in while it downloads: " + posts() + " " + await sheet(p));
    expect(await p.locator("[role=progressbar]").getAttribute("aria-valuenow") === "10", n + ": the bar");
    await now(p, x => { x.onb.download = { percent: 80, state: "running" }; });
    expect(await p.locator("[role=progressbar]").getAttribute("aria-valuenow") === "80", n + ": the bar moves");
    await p.click("#onb-github-first");
    await comes(p, "Which repositories can it use?");
    await p.click("#onb-back");
    await p.click("#onb-pick-claude");
    await comes(p, "Sign in to Claude Code");
    await now(p, x => { delete x.onb.download; });
    await p.waitForFunction(() => document.querySelector(".stage").innerText.includes("Groundcrew prepares a separate sandbox"));
    expect(posts() === "/api/logins/claude/connect {}", n + ": the sign-in starts one time: " + posts());
  });
  // A person who only looks at the address of a sign-in did not ask for it.
  await check("onboarding-download-reload", "#onboarding/signin/claude", { prep: start(), onboarding: true, calm: true }, async (p, n) => {
    await comes(p, "Sign in to Claude Code");
    await settle(p);
    expect(posts() === "" && await p.locator("#login-claude").innerText() === "Start the sign-in", n + ": " + posts());
  });
  await check("onboarding-fault-ends", "#onboarding/program", { prep: start({ images: "failed" }), onboarding: true, calm: true }, async (p, n) => {
    await comes(p, "The images are not ready");
    expect(await p.locator(".lamp.bad").count() === 1, n + ": one red lamp");
    await now(p, x => { delete x.onb.images; });
    await comes(p, "Who does the work?");
    expect(await p.locator(".lamp.on:not(.blue)").count() === 5 && await p.locator(".lamp.bad").count() === 0, n + ": all lamps are on");
  });
  await check("onboarding-sandbox-check", "#onboarding/task", { prep: x => { token({ check: "failed" })(x); }, onboarding: true, calm: true }, async (p, n) => {
    await p.click("#onb-check");
    await settle(p);
    expect(posts() === "/api/settings/check {}", n + ": the check starts: " + posts());
    await now(p, x => { x.onb.check = "running"; });
    await comes(p, "Give it the first task");
  });
  await check("onboarding-lost", "#onboarding/github", { prep: agent(), onboarding: true, calm: true }, async (p, n) => {
    await p.click("#onb-have");
    await p.fill("#onb-save-in", "typed");
    await now(p, x => { x.stateDown = true; });
    await p.waitForSelector("text=The broker does not answer. This page tries again.");
    await now(p, x => { x.stateDown = false; x.version = "new5678"; });
    await p.waitForSelector("#onboarding #reload-version");
    expect(await p.locator(".lost").count() === 0 && await p.inputValue("#onb-save-in") === "typed", n + ": the typed text stays");
  });
  await check("onboarding-mac-way", "#onboarding/more", { prep: passed(), onboarding: true, calm: true }, async (p, n) => {
    await now(p, x => { x.macs = mac.list(); });
    await p.click("#onb-yes-macos");
    await comes(p, "Which Mac?");
    expect(posts() === '/api/onboarding/parts {"part":"macos","choice":"yes"}', n + ": the choice: " + posts());
    await p.fill("#mac-name", "mini-1");
    await p.click("label:has-text('Codex')");
    await p.click("#mac-save");
    await comes(p, "Run this command on the Mac");
    await p.waitForSelector("#mac-copy-mini-1");
    expect(await p.locator(".door.lit").count() === 0, n + ": the hangar is closed");
    await now(p, x => { x.macs = mac.list(mac.mac("mini-1", "image")); });
    await comes(p, "The Mac is connected");
    expect(await p.locator(".door.lit").count() === 1, n + ": the hangar is open");
  });
  await check("onboarding-part-refused", "#onboarding/more", { prep: passed({ partFault: "a different window changed this part" }), onboarding: true, calm: true }, async (p, n) => {
    await p.click("#onb-yes-multica");
    await p.waitForSelector("text=Not done: a different window changed this part");
    expect(await place(p) === "#onboarding/more", n + ": the person stays at the choice");
  });

  // -- The picture --
  const loops = p => p.evaluate(() => document.getAnimations().filter(a => a.playState === "running" && a.effect.getTiming().iterations === Infinity).map(a => a.animationName));
  await check("onboarding-calm", "#onboarding/run", { prep: token({ first: running() }), onboarding: true, calm: true }, async (p, n) => {
    const all = [...new Set(await loops(p))];
    expect(all.join() === "turn", n + ": less motion has only the wait circle: " + all.join());
    const at = () => p.locator("[data-part=camera]").getAttribute("transform"), one = await at();
    await p.waitForTimeout(400);
    expect(one === await at(), n + ": the picture does not move");
  });
  await check("onboarding-motion", "#onboarding/run", { prep: token({ first: running() }), onboarding: true }, async (p, n) => {
    const plane = () => p.locator("[data-part=plane]").getAttribute("transform");
    expect((await loops(p)).includes("onb-flow"), n + ": the work moves");
    const before = await plane();
    await now(p, x => { x.onb.first = firstRun(); x.onb.said = SAID; });
    await comes(p, SAID);
    await p.waitForTimeout(3200);
    const moves = await plane();
    expect(moves !== before, n + ": the plane leaves");
    // A person who does not wait: the picture goes on to the next scene.
    await p.click("#onb-more");
    await comes(p, "What else do you want to connect?");
    await p.click("#onb-tools");
    await p.waitForTimeout(300);
    expect((await plane()).includes("-3000"), n + ": the plane is not in the yard of the connectors");
    // The clock stops when nothing moves. Wait until the camera finishes its
    // exponential ease (clamped dt in apron.ts takes > 6 s wall-clock when
    // parallel headless browsers run below 20 fps), then check rAF is idle.
    const cam = () => p.locator("[data-part=camera]").getAttribute("transform");
    let prev = await cam();
    for (let i = 0; i < 60; i++) {
      await p.waitForTimeout(300);
      const cur = await cam();
      if (cur === prev) break;
      prev = cur;
    }
    const still = await p.evaluate(() => new Promise(done => { let n = 0; const real = window.requestAnimationFrame; window.requestAnimationFrame = f => { n++; return real(f); }; setTimeout(() => done(n), 500); }));
    expect(still === 0, n + ": the clock runs with no move: " + still);
  });
}
module.exports = { signIn, checks };
