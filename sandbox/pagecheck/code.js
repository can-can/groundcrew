// The checks of the code accounts: the list on the page Sign-ins and keys, the form that
// connects an account, the page of one account, and the note on the page Now. run.js starts them.
const now = new Date("2026-12-09T08:00:00Z");
const ago = h => new Date(now - h * 3600e3).toISOString();
const days = n => new Date(+now + n * 864e5).toISOString();

// ---- The sample data ----
const all = () => ({ all: true, scopes: [], agents: [] });
const nobody = () => ({ all: false, scopes: [], agents: [] });
const repo = (name, push = "yes", selected = false) => ({ name, push, selected });
const account = more => {
  const a = { platform: "github", way: "token", state: "ok", source: "page", ends: null, ends_soon: false, added: ago(24 * 12), more_repos: false, repos_known: true, access: all(), repos: [], ...more };
  return { repo_count: a.repos.length, ...a };
};
const accounts = () => [
  account({ id: "github", owner: "acme", login: "acme-bot", ends: days(78), repos: [repo("acme/shop-app"), repo("acme/shop-api"), repo("acme/handbook", "no")] }),
];
const app = more => account({ id: "9c41f0", way: "app", owner: "ada", access: { all: false, scopes: [{ platform: "multica", scope: "ws-app" }], agents: [] }, added: ago(3), repos: [repo("ada/tool"), repo("ada/site")],
  app: { name: "groundcrew-7f3a", manage: "https://github.com/settings/installations/501", settings: "https://github.com/settings/apps/groundcrew-7f3a" }, ...more });
const files = () => account({ id: "file-0a1b2c3d4e5f", source: "agents", owner: "ada", added: null, access: nobody(), agents: ["app-leo", "web-zoe", "8f1c2a9e-4b7d"], repos: [repo("ada/tool", "no")] });
const need = more => ({ id: "n1", repo: "ada/tool", owner: "ada", agent: "Leo", at: ago(0.2), ...more });

// api answers for the code accounts, as the broker does. w.code has the accounts.
function api(w, p, method, json, fail) {
  if (p === "/api/code-accounts" && method === "GET") return w.codeDown ? fail(502, "the broker starts") : { body: { accounts: w.code, problem: w.codeProblem } };
  if (p === "/api/code-accounts/token") {
    const { token, read_only } = json();
    if (w.codeOff) return fail(502, "GitHub did not answer");
    if (token === "sample-token-reads" && !read_only) return fail(422, "This token can read ada/tool, but it cannot push to it.");
    if (!token.startsWith("sample-token")) return fail(400, "GitHub refused the token (HTTP 401).");
    w.code.push(account({ id: "5d20aa", owner: "ada", added: now.toISOString(), access: nobody(), repos: [repo("ada/tool", token.endsWith("reads") ? "no" : "yes")] }));
    return { status: 201, body: { id: "5d20aa" } };
  }
  if (p === "/api/code-accounts/app") return json().org === "gone" ? fail(400, "The name of the organization is not correct.") : { body: { url: "/oauth-start?github=app" } };
  if (/^\/api\/code-accounts\/needs\/\w+\/hide$/.test(p)) { w.codeNeeds = []; return {}; }
  const m = p.match(/^\/api\/code-accounts\/([\w-]+)(\/\w+)?$/), a = m && w.code.find(x => x.id === m[1]);
  if (!a) return fail(404, "This account is not here now.");
  if (method === "DELETE") { w.code = w.code.filter(x => x !== a); return {}; }
  if (m[2] === "/access") { const { was, ...access } = json(); a.access = access; return {}; }
  if (m[2] === "/repo") { const { repo: name, on } = json(); for (const x of w.code) for (const r of x.repos) if (r.name === name) r.selected = on && x === a; return {}; }
  if (m[2] === "/check") { for (const r of a.repos) if (r.name === "acme/handbook") r.push = "yes"; return { body: a }; }
  if (m[2] === "/token") return json().token.startsWith("sample-token") ? {} : fail(400, "GitHub refused the token (HTTP 401).");
  return fail(404, "no such path");
}

async function checks({ world, check, expect, reload, full, focusId, flat, sizes, posts, OUT }) {
  const w = world;
  const two = x => { x.code.push(app()); };
  const list = p => p.locator("section.codes"), line = (p, id) => p.locator(`[data-account="${id}"]`);
  const drawer = p => p.locator("dialog.drawer[open]");
  const section = (p, title) => p.locator("#page section", { has: p.locator("h2", { hasText: new RegExp("^" + title + "$") }) });

  // ---- The list ----
  for (const [size, o] of sizes) await check("code-list-" + size, "#access", { ...o, prep: x => { two(x); x.code.push(app({ id: "77", owner: "globex", state: "pending", repos: [], repos_known: false, access: nobody() }), files()); } }, async (p, n) => {
    await line(p, "github").waitFor();
    await p.waitForFunction(() => document.querySelector(".codes").innerText.includes("All of App"));
    const row = async id => flat(line(p, id));
    expect(await row("github") === "acme Token, 3 repositories All agents Can push", n + ": the token: " + await row("github"));
    expect(await row("9c41f0") === "ada GitHub App, 2 repositories All of App Can push", n + ": the app: " + await row("9c41f0"));
    expect(await row("77") === "globex GitHub App Nobody yet Not finished", n + ": the app that is not finished: " + await row("77"));
    expect(await row("file-0a1b2c3d4e5f") === "ada Token in a file, 1 repository Leo in App Zoe in Website 8f1c2a9e-4b7d Read only", n + ": the token files: " + await row("file-0a1b2c3d4e5f"));
    // The keys have the other things only.
    expect(await p.locator('[id="key-github-token"]').count() === 0 && await p.locator('[id="key-connector:linear"]').count() === 1, n + ": the list of the keys");
    await full(p, n);
  });
  await check("code-none", "#access", { width: 390, prep: x => { x.code = []; x.codeProblem = "GitHub does not know this code (HTTP 404)."; } }, async (p, n) => {
    await p.waitForSelector("text=There is no account.");
    expect((await flat(list(p))).includes("The GitHub App is not connected: GitHub does not know this code (HTTP 404)."), n + ": the cause: " + await flat(list(p)));
    await full(p, n);
  });
  await check("code-no-answer", "#access", { prep: x => { x.codeDown = true; } }, async p => { await p.waitForSelector("text=The broker cannot read the accounts: the broker starts"); });

  // ---- Connect ----
  for (const [size, o] of sizes.slice(0, 2)) await check("code-connect-app-" + size, "#access", { ...o, leaves: true }, async (p, n) => {
    await p.click("#code-add");
    await drawer(p).waitFor();
    expect((await flat(drawer(p))).includes("You copy nothing, and it has no end date."), n + ": the form: " + await flat(drawer(p)));
    expect((await flat(drawer(p))).includes("a token shows only GitHub Actions and commit statuses."), n + ": the difference for checks: " + await flat(drawer(p)));
    await p.waitForTimeout(400);
    await p.screenshot({ path: OUT + "/" + n + ".png" });
    await p.click("#code-org");
    await p.click('[id="do:code-app"]');
    expect(!w().calls.length && (await flat(drawer(p))).includes("Give the name of the organization"), n + ": an organization needs its name: " + posts());
    await p.fill("#code-org-name", "gone");
    await p.click('[id="do:code-app"]');
    await p.waitForSelector("text=Not done: The name of the organization is not correct.");
    await p.fill("#code-org-name", "globex");
    await p.click('[id="do:code-app"]');
    await p.waitForURL(/oauth-start\?github=app/);
    expect(posts().endsWith('/api/code-accounts/app {"org":"globex"}'), n + ": the request: " + posts());
  });
  for (const [size, o] of sizes.slice(0, 2)) await check("code-connect-token-" + size, "#access/connect/ada", o, async (p, n) => {
    await drawer(p).waitFor();
    expect((await flat(drawer(p))).includes("The repository is of ada."), n + ": the owner of the repository: " + await flat(drawer(p)));
    await p.click("#code-token");
    const page = new URL(await p.locator("#code-token-page").getAttribute("href")).searchParams;
    expect(page.get("contents") === "write" && page.get("pull_requests") === "write", n + ": the page of GitHub has the two permissions: " + page);
    expect((await flat(drawer(p))).includes("also set Actions and Commit statuses to “Read-only”."), n + ": the permissions for checks: " + await flat(drawer(p)));
    await p.waitForTimeout(300);
    await p.screenshot({ path: OUT + "/" + n + "-form.png" });
    const box = p.locator("#code-token-in");
    expect(await box.getAttribute("type") === "password" && await box.getAttribute("autocomplete") === "off", n + ": the field");
    await box.fill("bad");
    await p.keyboard.press("Enter");
    await p.waitForSelector("text=Not done: GitHub refused the token (HTTP 401).");
    expect(await box.inputValue() === "", n + ": a refused token stays in the field");
    // A token that can only read is not saved. The owner corrects it on GitHub and checks it again.
    // The page does not know if ada is a person or an organization.
    if (size.startsWith("computer")) {
      await p.click("#code-app");
      await p.click('[id="do:code-app"]');
      await p.waitForSelector("text=Select if ada is your own account or an organization.");
      expect(!posts().includes("code-accounts/app"), n + ": it does not go to GitHub");
      await p.click("#code-own");
      await p.click("#code-token");
    }
    await box.fill("sample-token-reads");
    await p.keyboard.press("Enter");
    await p.waitForSelector("text=This token can read ada/tool, but it cannot push to it.");
    await p.waitForTimeout(300);
    await p.screenshot({ path: OUT + "/" + n + "-cannot-push.png" });
    expect(w().code.length === 1, n + ": the token is saved");
    // GitHub does not answer the second time: the token stays, and the page tells why.
    w().codeOff = true;
    await p.click('[id="do:code-token"]');
    await p.locator(".error", { hasText: "GitHub did not answer" }).waitFor();
    w().codeOff = false;
    await p.click('[id="do:code-token"]');
    await p.locator(".error", { hasText: "GitHub did not answer" }).waitFor({ state: "detached" });
    await p.waitForSelector("text=This token can read ada/tool, but it cannot push to it.");
    await p.click("#code-other-token");
    await box.fill("sample-token-good");
    await p.keyboard.press("Enter");
    await p.waitForSelector("text=ada is connected.");
    expect((await flat(drawer(p))).includes("ada/tool Clone and push") && (await flat(drawer(p))).includes("Nobody can use ada yet."), n + ": the new account: " + await flat(drawer(p)));
    expect(!(await p.content()).includes("sample-token") && !(await p.evaluate(() => portal.memory())).includes("sample-token"), n + ": the page keeps the token");
    await p.click("[aria-label='All of App']");
    await p.waitForFunction(() => !document.querySelector("dialog.drawer[open] .nobody"));
    await p.waitForTimeout(200);
    await p.screenshot({ path: OUT + "/" + n + "-connected.png" });
    await p.click("#code-done");
    await p.waitForFunction(() => location.hash === "#access" && !document.querySelector("dialog.drawer[open]"));
    expect(w().code[1].access.scopes[0].scope === "ws-app" && (await flat(line(p, "5d20aa"))).includes("ada Token, 1 repository All of App Can push"), n + ": the list: " + await flat(list(p)));
  });
  await check("code-read-only", "#access/connect", {}, async (p, n) => {
    await p.click("#code-token");
    await p.fill("#code-token-in", "sample-token-reads");
    await p.keyboard.press("Enter");
    await p.click("#code-read-only");
    await p.waitForSelector("text=ada is connected.");
    expect(posts().endsWith('{"token":"sample-token-reads","read_only":true}') && (await flat(drawer(p))).includes("ada/tool Clone only"), n + ": " + posts());
    await p.keyboard.press("Escape");
    await p.waitForFunction(() => location.hash === "#access");
  });

  // ---- One account ----
  for (const [size, o] of sizes) await check("code-account-" + size, "#access/github", { ...o, prep: two }, async (p, n) => {
    const repos = section(p, "Repositories");
    await repos.waitFor();
    expect((await flat(repos)).includes("acme/shop-app Clone and push") && (await flat(repos)).includes("acme/handbook Clone only"), n + ": the repositories: " + await flat(repos));
    const c = await flat(section(p, "Connection"));
    expect(c.includes("The token is in the secret store. No sandbox gets it.") && c.includes("The token ends on") && c.includes("Replace the token Remove"), n + ": the connection: " + c);
    await full(p, n);
    await p.click('[id="do:code-check:github"]');
    await p.waitForFunction(() => !document.querySelector("#page").innerText.includes("Clone only"));
    // Who can use it.
    await p.click('[id="who-some:code:github"]');
    await p.waitForSelector(".access .ws");
    await p.click("[aria-label='All of Website']");
    await p.waitForTimeout(200);
    expect(w().code[0].access.all === false && w().code[0].access.scopes.map(s => s.scope).join() === "ws-app,local", n + ": the list of the agents: " + JSON.stringify(w().code[0].access));
  });
  await check("code-app", "#access/9c41f0", { prep: two }, async (p, n) => {
    const t = await flat(p.locator("#page"));
    for (const want of ["groundcrew-7f3a", "A GitHub App that you own.", "The broker makes a new token each hour.", "Connected 3 h ago.", "You select the repositories on GitHub."]) expect(t.includes(want), n + ": no text '" + want + "' in: " + t);
    expect(await p.locator("#code-manage").getAttribute("href") === "https://github.com/settings/installations/501" && await p.locator("#code-change").count() === 0, n + ": the page of GitHub, and no token to replace");
    await p.waitForSelector(".access .ws");
    await full(p, n);
    await p.click('[id="do:code-remove:9c41f0"]');
    expect(!w().calls.length && await focusId(p) === "keep" && (await flat(p.locator(".ask"))).includes("The app stays on GitHub until you delete it there."), n + ": it asks first: " + await flat(p.locator(".ask")));
    await p.click("#sure");
    await p.waitForFunction(() => location.hash === "#access");
    expect(posts() === "DELETE /api/code-accounts/9c41f0 1" && await line(p, "github").count() === 1 && await line(p, "9c41f0").count() === 0, n + ": it is removed: " + posts());
  });
  await check("code-app-not-finished", "#access/9c41f0", { width: 390, scheme: "dark", prep: x => { x.code.push(app({ state: "pending", repos: [], repos_known: false, access: nobody() })); } }, async (p, n) => {
    await p.waitForSelector("#code-finish");
    await full(p, n);
    // The person selected the repositories: the page shows them by itself.
    Object.assign(w().code[1], app());
    await reload(p);
    expect((await flat(section(p, "Repositories"))).includes("ada/tool Clone and push"), n + ": the page goes on: " + await flat(p.locator("#page")));
  });
  await check("code-ended", "#access/github", { prep: x => { Object.assign(x.code[0], { state: "ended", detail: "GitHub refused the token. Give a new token.", repos: [], repo_count: 0, repos_known: false }); } }, async (p, n) => {
    await p.waitForSelector("text=GitHub refused the token. Give a new token.");
    await p.click("#code-change");
    await p.fill("#code-token-in", "sample-token-good");
    await full(p, n);
    await p.keyboard.press("Enter");
    await p.waitForSelector("#code-token-in", { state: "detached" });
    expect(posts() === '/api/code-accounts/github/token {"token":"sample-token-good","read_only":false}', n + ": the new token: " + posts());
  });
  await check("code-two-can-push", "#access/9c41f0", { prep: x => { two(x); x.code[0].repos.push(repo("ada/tool")); } }, async (p, n) => {
    const row = p.locator(".repo", { hasText: "ada/tool" });
    await row.waitFor();
    expect((await flat(row)).includes("acme can push here too.") && await p.locator(".repo button").count() === 1, n + ": the choice: " + await flat(row));
    await full(p, n);
    await row.locator("button").click();
    await p.waitForSelector("text=You selected this account for this repository.");
    expect(posts() === '/api/code-accounts/9c41f0/repo {"repo":"ada/tool","on":true}', n + ": " + posts());
  });
  await check("code-files", "#access/file-0a1b2c3d4e5f", { width: 390, prep: x => { x.code.push(files()); } }, async (p, n) => {
    await p.waitForSelector("text=Leo in App");
    expect(await p.locator(".access, #page button.danger, #code-change").count() === 0, n + ": the portal cannot change a file of the owner");
    await full(p, n);
  });
  await check("code-gone", "#access/abc", {}, async p => { await p.waitForSelector("text=This account is not here now."); });

  // ---- The page Now ----
  for (const [size, o] of sizes.slice(0, 2)) await check("code-need-" + size, "#now", { ...o, prep: x => { x.codeNeeds = [need()]; } }, async (p, n) => {
    const box = p.locator('[data-need="code:n1"]');
    await box.waitFor();
    expect(await flat(box) === "No account can push to ada/tool Leo tried to push. Connect an account that can push there, and select who can use it. The next push uses it. Connect ada Hide", n + ": " + await flat(box));
    await full(p, n);
    await box.locator("a").click();
    await drawer(p).waitFor();
    expect(await p.evaluate(() => location.hash) === "#access/connect/ada", n + ": the form opens");
  });
  await check("code-need-closed", "#now", { prep: x => { two(x); x.codeNeeds = [need({ account: "9c41f0" })]; } }, async (p, n) => {
    const box = p.locator('[data-need="code:n1"]');
    expect((await flat(box)).startsWith("Leo cannot use the account for ada/tool"), n + ": " + await flat(box));
    await box.locator("button").click();
    await p.waitForFunction(() => !document.querySelector('[data-need="code:n1"]:not(.gone)'));
    expect(posts() === "/api/code-accounts/needs/n1/hide {}", n + ": Hide: " + posts());
  });
}
module.exports = { accounts, api, checks, account, app };
