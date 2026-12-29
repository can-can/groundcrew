// Run with node sandbox/pagecheck/run_test.js in a Groundcrew sandbox.
const { test } = require("node:test");
const assert = require("node:assert/strict");
const { spawnSync } = require("node:child_process");
const fs = require("node:fs");
const path = require("node:path");
const os = require("node:os");

function run(dir, env) {
  const { PART, PARTS, PORTAL_URL, ...base } = process.env;
  return spawnSync(process.execPath, [path.join(dir, "run.js")], {
    env: { ...base, ONLY: "^setup-connect-400-light$", ...env },
    encoding: "utf8",
  });
}

test("without Chrome, fail with one sentence before the build", () => {
  const result = run(__dirname, { PATH: "" });
  assert.equal(result.status, 1);
  assert.equal(result.stderr.trim(), "Page checks need Chrome or Chromium on PATH.");
});

test("build from source, select one check and report a page error by name", t => {
  const root = fs.mkdtempSync(path.join(os.tmpdir(), "pagecheck-"));
  t.after(() => fs.rmSync(root, { recursive: true, force: true }));
  const dir = path.join(root, "sandbox/pagecheck");
  const portal = path.join(root, "portal");
  fs.cpSync(__dirname, dir, { recursive: true, filter: file => path.basename(file) !== "shots" });
  for (const name of ["package.json", "package-lock.json", "tsconfig.json", "vite.config.ts", "index.html", "src"]) {
    fs.cpSync(path.resolve(__dirname, "../../portal", name), path.join(portal, name), { recursive: true });
  }
  const good = run(dir);
  assert.equal(good.status, 0, good.stdout + good.stderr);
  assert.match(good.stdout, /ALL PASS/);
  assert.deepEqual(fs.readdirSync(path.join(dir, "shots")), ["setup-connect-400-light.png"]);

  // Change only our copy. The next run must see the new page.
  fs.appendFileSync(path.join(portal, "src/main.tsx"), '\nthrow new Error("sample error");\n');
  const bad = run(dir);
  assert.equal(bad.status, 1, bad.stdout + bad.stderr);
  assert.match(bad.stdout, /FAIL setup-connect-400-light: page error: sample error/);
});
