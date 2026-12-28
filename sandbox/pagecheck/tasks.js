// The checks of the page of one task (page/tasks.js): the issues of Multica,
// the transcript and the boxes. run.js starts them.
const WS = "11111111-1111-4111-8111-111111111111", ISSUE = "22222222-2222-4222-8222-222222222222", ISSUE2 = "33333333-3333-4333-8333-333333333333";
const PATH = "/api/platforms/multica/tasks/" + WS + "/" + ISSUE, HASH = "#tasks/multica/" + WS + "/" + ISSUE, OLD_HASH = "#tasks/" + WS + "/" + ISSUE;
const now = new Date("2026-12-09T08:00:00Z"), at = s => new Date(+now - s * 1000).toISOString();

const say = (n, s, text) => ({ n, at: at(s), kind: "say", text }), use = (n, tool, text) => ({ n, at: at(0), kind: "tool", tool, text });
// The runs of the sample issue, newest first, and the steps of each one.
const runs = () => [
  { id: "run-c", agent: "Leo", status: "running", from: "macos", text: "macOS jobs finished (1 job(s)). Inspect the results and artifacts below and continue your work.", queued: at(70), started: at(65) },
  { id: "run-b", agent: "Builder", status: "completed", from: "artifact", text: "Make the button larger.\nAnd **green**.", queued: at(3600), started: at(3599), ended: at(3577) },
  { id: "run-a", agent: "Builder", status: "failed", from: "comment", text: "@Builder do this task.", error: "the program ended with exit code 1", queued: at(26 * 3600), started: at(26 * 3600), ended: at(26 * 3600 - 104) },
];
const steps = () => ({
  "run-c": [say(2, 60, "I read the result of the job.")],
  "run-b": [use(1, "Bash", "Read the comment"), use(3, "Read", "/work/shots/390.png"), say(5, 3590, "## Result\nThe button is larger: [the page](https://example.com/a/1), see `src/button.css` and https://example.com/x.\n```css\n.button { padding: 12px }\n```\nDone."), use(6, "Bash", "npm test")],
  "run-a": [say(1, 93000, "<img src=x onerror=alert(1)> [bad](javascript:alert(1))")],
});

function api(w, p, u, fail) {
  const x = w.issue || (w.issue = { runs: runs(), steps: steps(), jobs: [] });
  if (p === PATH) {
    if (x.gone) return fail(404, "This task is not in Multica.");
    return { body: { label: x.label || w.issueLabel || { kind: "issue" }, runs: x.error ? [] : x.runs, jobs: x.jobs, error: x.error } };
  }
  const id = p.slice(PATH.length + "/runs/".length), after = Number(u.searchParams.get("after"));
  if (x.stepsDown) return fail(502, "Multica does not answer, so there is no transcript now.");
  const all = x.steps[id];
  return all ? { body: { last: all.length ? Math.max(after, all[all.length - 1].n) : after, steps: all.filter(s => s.n > after) } } : fail(502, "no such run");
}

async function checks({ world, check, expect, reload, full, focusId, flat, currentPlace, job, issue, task, OUT }) {
  const label = Object.assign({}, issue, { url: "https://multica.example/demo/issues/1", agent: undefined });
  const art = (id, title, l, more) => Object.assign({ id, title, type: "page", url: "http://localhost/a/" + id, changed: at(900), working: false, waiting: 0, kind: l.task ? "task" : "issue", label: l }, more);
  const prep = more => x => {
    x.issueLabel = label;
    x.issue = { runs: runs(), steps: steps(), jobs: [job("job-9", "running", { host: "mini", started: at(120) }), job("job-8", "failed", { host: "studio", ended: at(4000), exit_code: 65 }), job("job-7", "lost", {})] };
    x.artifacts = [art("art_1", "Export button", issue), art("art_2", "Of another task", { kind: "task", task: "3f9a1c22" }, { waiting: 1 })];
    if (more) more(x);
  };
  const run = (p, i) => p.locator(".turn").nth(i);
  const sizes = [["1360-light", { width: 1360 }], ["1360-dark", { width: 1360, scheme: "dark" }], ["390-light", { width: 390 }], ["390-dark", { width: 390, scheme: "dark" }]];

  for (const [size, o] of sizes) await check("issue-" + size, HASH, { ...o, prep: prep() }, async (p, name) => {
    await p.waitForSelector(".turn .say");
    const t = await flat(p.locator("#page"));
    for (const want of ["Add the export button Leo, Builder, Claude. DEMO-12. 3 runs, 3 min 11 s in total. Issue: in_progress Works 18:00 Open in Multica Stop run", "Transcript Newest run first Run 1 Run 2 Run 3",
      "07:58. Jobs ended Works Leo works for 1 min 5 s", "I read the result of the job.", "07:00. From an artifact Done Builder worked for 22 s", "Dec 8, 06:00. Comment in Multica Failed Builder worked for 1 min 44 s",
      "Artifacts 1 Export button Page, changed 15 min ago", "Sandboxes 1 Builder Works", "Jobs 3 On mini xcodebuild test -scheme App Works For 2 min", "On studio xcodebuild test -scheme App Failed 1 h 6 min ago Exit code 65", "macOS job xcodebuild test -scheme App No result Sent 24 min ago"]) expect(t.includes(want), name + ": no text '" + want + "' in: " + t);
    expect(!t.includes("Of another task") && !t.includes("Chat"), name + ": only the things of this task: " + t);
    expect(await currentPlace(p) === "Tasks", name + ": the place");
    expect(await p.locator("text=Open in Multica").getAttribute("href") === label.url, name + ": the link to Multica");
    await run(p, 1).locator("summary").first().click();
    await p.waitForSelector(".turn pre");
    const b = run(p, 1);
    expect(await b.locator(".you").innerText() === "Make the button larger.\nAnd green." && await b.locator(".you b").innerText() === "green", name + ": the words of the person: " + await b.locator(".you").innerText());
    expect((await b.locator(".say a").evaluateAll(a => a.map(x => x.textContent + " " + x.getAttribute("href")))).join() === "the page https://example.com/a/1,https://example.com/x https://example.com/x", name + ": the links");
    expect(await b.locator(".say code").innerText() === "src/button.css" && (await b.locator("pre").innerText()).trim() === ".button { padding: 12px }" && !(await b.locator(".say").innerText()).includes("##"), name + ": the marks: " + await b.locator(".say").innerText());
    const calls = b.locator(".msg details");
    expect((await calls.locator("summary").allInnerTexts()).join() === "2 commands,1 command", name + ": the commands are in groups: " + await calls.locator("summary").allInnerTexts());
    expect(!(await flat(b)).includes("Read the comment"), name + ": a group is closed at first");
    await calls.first().locator("summary").click();
    expect((await flat(calls.first())).includes("Bash Read the comment Read /work/shots/390.png"), name + ": the commands: " + await flat(calls.first()));
    await reload(p);
    expect((await flat(b)).includes("Bash Read the comment"), name + ": an open group stays open after a new draw");
    const small = await p.evaluate(() => innerWidth < 800 ? [...document.querySelectorAll(".turn summary, .side button, .side a.btn, .ttl a.btn")].filter(e => e.getClientRects().length && e.getBoundingClientRect().height < 38).map(e => e.textContent) : []);
    expect(!small.length, name + ": too small for a finger: " + small);
    await full(p, name);
  });
  // The runs on a line of time: a press opens the run and goes to it.
  await check("issue-legs", HASH, { calm: true, prep: prep() }, async (p, name) => {
    await p.waitForSelector(".turn .say");
    const legs = p.locator(".runline button");
    expect((await legs.evaluateAll(a => a.map(e => e.getAttribute("aria-label")))).join("; ") === "Run 1, Dec 8, 06:00: Failed; Run 2, 07:00: Done; Run 3, 07:58: Works", name + ": the runs: " + await legs.evaluateAll(a => a.map(e => e.getAttribute("aria-label"))));
    await legs.first().click();
    await run(p, 2).locator(".say").waitFor();
    expect(await focusId(p) === "run:run-a" && await run(p, 0).evaluate(e => e.open), name + ": the first run opens, and the newest one stays open: " + await focusId(p));
  });
  // The page asks for a run only when it is open, and only for the new steps.
  await check("issue-live", HASH, { prep: prep() }, async (p, name) => {
    const w = world(), asked = () => w.gets.filter(g => g.includes("/runs/")).map(g => g.split("/runs/")[1]);
    await p.waitForSelector(".turn .say");
    expect(asked().join() === "run-c?after=0", name + ": only the newest run: " + asked());
    w.issue.steps["run-c"].push(use(4, "Bash", "git push"), say(6, 5, "The pull request is open."));
    await p.waitForSelector("text=The pull request is open.", { timeout: 4000 });
    expect(asked()[1] === "run-c?after=2" && await run(p, 0).locator(".say").count() === 2, name + ": the new steps, each one time: " + asked());
    await run(p, 0).locator(".say").first().evaluate(e => { e.sample = 1; getSelection().selectAllChildren(e); });
    await reload(p);
    expect(await p.evaluate(() => String(getSelection())) === "I read the result of the job." && await run(p, 0).locator(".say").first().evaluate(e => e.sample) === 1, name + ": the text that the person selected stays");
    await p.evaluate(() => getSelection().removeAllRanges());
    await run(p, 0).locator("summary").first().focus();
    // The run ends, and a new one starts: it opens by itself. The page reads the old one for the last time.
    Object.assign(w.issue.runs[0], { status: "completed", ended: at(0) });
    w.issue.steps["run-c"].push(say(7, 1, "The last words."));
    w.issue.steps["run-d"] = [say(1, 0, "The next run.")];
    w.issue.runs.unshift({ id: "run-d", agent: "Builder", status: "running", from: "issue", text: "", queued: at(0), started: at(0) });
    await reload(p); await reload(p);
    const t = await flat(p.locator(".cols"));
    expect(t.includes("The last words.") && t.includes("The next run."), name + ": both runs: " + t);
    expect(await focusId(p) === "run:run-c", name + ": the focus stays: " + await focusId(p));
    const n = asked().filter(x => x.startsWith("run-c")).length;
    await reload(p);
    expect(asked().filter(x => x.startsWith("run-c")).length === n, name + ": a run that ended is not read again");
    // A run that the person closed stays closed.
    await run(p, 0).locator("summary").first().click();
    await reload(p);
    expect(await run(p, 0).evaluate(e => e.open) === false && await run(p, 1).evaluate(e => e.open) === true, name + ": the person closed the run");
  });
  await check("issue-hostile", HASH, { prep: prep(x => { x.issue.runs = x.issue.runs.slice(2); }) }, async (p, name) => {
    await p.waitForSelector(".say");
    expect(await p.locator(".cols img, .talk a").count() === 0 && (await p.locator(".say").innerText()) === "<img src=x onerror=alert(1)> [bad](javascript:alert(1))", name + ": the text stays text: " + await p.locator(".say").innerText());
    expect((await flat(run(p, 0))).includes("the program ended with exit code 1"), name + ": the error of the run");
  });
  const gone = "Multica does not have this issue now, so there is no transcript.";
  await check("issue-no-transcript", HASH, { width: 390, prep: prep(x => { x.issue.error = gone; x.issue.label = { kind: "issue" }; }) }, async (p, name) => {
    await p.waitForSelector(".cols .error");
    const t = await flat(p.locator("#page"));
    for (const want of ["Add the export button Builder, Claude. DEMO-12.", gone, "Export button", "Builder Works", "On studio"]) expect(t.includes(want), name + ": no text '" + want + "' in: " + t);
    await full(p, name);
  });
  await check("issue-steps-down", HASH, { prep: prep(x => { x.issue.stepsDown = true; }) }, async (p, name) => {
    await p.waitForSelector(".turn .error");
    expect((await flat(run(p, 0))).includes("Multica does not answer"), name + ": the error is in the run: " + await flat(run(p, 0)));
    world().issue.stepsDown = false;
    await p.waitForSelector(".turn .say", { timeout: 4000 });
    expect(await run(p, 0).locator(".error").count() === 0, name + ": the error goes");
  });
  await check("issue-unknown", "#tasks/x/y", { width: 390, prep: prep(x => { x.issue.gone = true; }) }, async (p, name) => {
    await p.route("**/api/platforms/**", r => r.fulfill({ status: 404, contentType: "application/json", body: "{}" }));
    await reload(p);
    await p.waitForSelector("text=There is no task with this address.");
    await p.click("#task-back");
    expect(await p.evaluate(() => location.hash) === "#tasks", name + ": the link back");
  });
  await check("issue-old-link", OLD_HASH, { prep: prep() }, async (p, name) => {
    await p.waitForSelector(".turn .say");
    expect((await flat(p.locator("#page"))).includes("Add the export button Leo, Builder, Claude. DEMO-12."), name + ": old link opens the task");
  });

  // The list: one row for each task, and the ways to a task.
  const all = x => {
    const second = { key_id: "key-9", label: Object.assign({}, issue, { agent: "Leo" }), state: "paused", last: at(7200), old: false, can_delete: true, runs: [] };
    x.tasks = [task({ lines: ["x"] })];
    x.moreSandboxes = [second];
    x.artifacts.push(art("art_3", "Plan", { kind: "issue", issue: "DEMO-3", title: "Plan the release", platform: "multica", workspace_id: WS, issue_id: ISSUE2, agent: "Builder", workspace: "demo" }));
  };
  for (const [size, o] of sizes) await check("tasks-groups-" + size, "#tasks", { ...o, prep: prep(all) }, async (p, name) => {
    await p.waitForSelector("text=Plan the release");
    const rows = (await p.locator(".tasklist .line").allInnerTexts()).map(t => t.replace(/\s+/g, " "));
    const want = ["Add the export button Builder, Leo, DEMO-12, Works", "Fix the failing test and open a pull request Claude Code, Task 3f9a1c22, Done, 12 min ago 1 request", "Plan the release Builder, DEMO-3, 15 min ago"];
    expect(JSON.stringify(rows) === JSON.stringify(want), name + ": the rows: " + JSON.stringify(rows));
    await full(p, name);
    await p.click(".tasklist >> text=Add the export button");
    await p.waitForSelector(".turn .say");
    expect(await p.evaluate(() => location.hash) === HASH && (await flat(p.locator(".side"))).includes("Sandboxes 2 Builder Works"), name + ": the page of the issue: " + await flat(p.locator(".side")));
  });
  await check("tasks-from-artifact", "#artifacts", { prep: prep(all) }, async (p, name) => {
    await p.click("text=DEMO-12 Add the export button");
    await p.waitForSelector(".turn .say");
    await p.goBack();
    await p.click("text=Task 3f9a1c22");
    await p.waitForSelector("#task-log");
    const t = await flat(p.locator(".side"));
    expect(t.includes("Artifacts 1 Of another task") && t.includes("1 request waits") && t.includes("No sandbox now.") && t.includes("No job of this task on a Mac or a Linux machine."), name + ": the boxes of a task of the portal: " + t);
  });
  for (const [size, o] of sizes) await check("task-boxes-" + size, "#runs/3f9a1c22", { ...o, variant: "task-sandboxes", prep: prep(x => { x.tasks = [task({ lines: ["It works."] })]; x.taskJobs = [job("job-5", "passed", { host: "mini", ended: at(300) })]; }) }, async (p, name) => {
    await p.waitForSelector("text=On mini");
    const t = await flat(p.locator(".side"));
    expect(t.includes("Sandboxes 1 Claude Code Idle") && t.includes("On mini xcodebuild test -scheme App Passed 5 min ago"), name + ": an old link, and the boxes: " + t);
    expect(await currentPlace(p) === "Tasks", name + ": the place");
    await full(p, name);
  });
  await check("tasks-old-link", "#runs", {}, async (p, name) => expect(await p.locator("#page h1").innerText() === "Tasks", name + ": the page Tasks"));
  await check("tasks-artifacts-down", HASH, { prep: prep(x => { x.artifactsDown = true; }) }, async (p, name) => {
    await p.waitForSelector("text=The artifact service does not answer.");
    expect((await flat(p.locator("#page"))).includes("I read the result of the job."), name + ": the other parts stay");
  });
  await check("tasks-artifacts-off", HASH, { prep: prep(x => { x.artifactsOn = false; x.artifacts = []; }) }, async (p, name) => {
    await p.waitForSelector(".turn .say");
    expect(!(await p.locator(".side h2").allInnerTexts()).includes("Artifacts"), name + ": no box when artifacts are off");
  });
}
module.exports = { api, checks, WS, ISSUE };
