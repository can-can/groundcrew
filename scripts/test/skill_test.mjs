// skill_test.mjs: tests the scripts of the skill groundcrew (api.sh and send.sh) with a
// fake keychain and a fake broker, and with the real git and curl. Run it in a container,
// from the repository root, also with bash 3.2, which is /bin/sh of macOS:
//
//   docker run --rm -v "$PWD":/gc:ro alpine:3 sh -c 'apk add -q git nodejs curl && node --test /gc/scripts/test/skill_test.mjs'
import assert from "node:assert/strict";
import { execFileSync, spawn } from "node:child_process";
import crypto from "node:crypto";
import fs from "node:fs";
import http from "node:http";
import os from "node:os";
import path from "node:path";
import { after, test } from "node:test";

const skill = path.resolve(import.meta.dirname, "../../skills/groundcrew");
const root = fs.mkdtempSync(path.join(os.tmpdir(), "skill-"));
after(() => fs.rmSync(root, { recursive: true, force: true }));
const TOKEN = `gco_${crypto.randomBytes(32).toString("base64url")}`;
const JOB = "0123456789abcdef";

// The fake keychain: it writes its arguments to a log, and keeps the password in a file.
const bin = path.join(root, "bin");
fs.mkdirSync(bin);
fs.writeFileSync(path.join(bin, "security"), `#!/bin/sh
echo "security $*" >> "$FAKE/args"
case "$1" in
  -i) [ ! -f "$FAKE/locked" ] || exit 0
    sed -n 's/.*-w "\\([^"]*\\)".*/\\1/p' > "$FAKE/keychain" ;;
  find-generic-password) [ -s "$FAKE/keychain" ] || { echo "The specified item could not be found in the keychain." >&2; exit 44; }; cat "$FAKE/keychain" ;;
esac
`, { mode: 0o755 });
// The real curl, with its arguments in the log.
const curl = execFileSync("sh", ["-c", "command -v curl"], { encoding: "utf8" }).trim();
fs.writeFileSync(path.join(bin, "curl"), `#!/bin/sh\necho "curl $*" >> "$FAKE/args"\nexec ${curl} "$@"\n`, { mode: 0o755 });

const git = (dir, ...args) => execFileSync("git", ["-C", dir, "-c", "user.name=Test", "-c", "user.email=test@example.com", "-c", "commit.gpgsign=false", ...args], { encoding: "utf8", stdio: ["ignore", "pipe", "pipe"] });

// world is a fake broker and a repository with a commit on GitHub.
async function world(t, answer) {
  const dir = fs.mkdtempSync(path.join(root, "w "));
  const w = { dir, seen: [], answer: answer || (() => ({ body: { ok: true } })) };
  const srv = http.createServer((q, r) => {
    const parts = [];
    q.on("data", d => parts.push(d));
    q.on("end", () => {
      const one = { method: q.method, url: q.url, head: q.headers, body: Buffer.concat(parts) };
      w.seen.push(one);
      const a = w.answer(one, w);
      if (!a) return q.socket.destroy();
      r.writeHead(a.status || 200, { "content-type": "application/json", ...a.head });
      r.end(a.raw ?? JSON.stringify(a.body));
    });
  });
  await new Promise(done => srv.listen(0, "127.0.0.1", done));
  t.after(() => { srv.closeAllConnections(); srv.close(); });
  w.url = `http://localhost:${srv.address().port}`;
  w.env = { PATH: `${bin}:${process.env.PATH}`, HOME: dir, FAKE: dir, GC_URL: w.url, TMPDIR: dir, GC_POLL: "0.05", http_proxy: "http://127.0.0.1:9", GIT_CONFIG_GLOBAL: "/dev/null" };
  w.keychain = text => fs.writeFileSync(path.join(dir, "keychain"), text);
  w.repo = path.join(dir, "my repo");
  w.run = (script, args, { cwd = w.repo, env = {} } = {}) => new Promise(done => {
    const p = spawn("sh", [path.join(skill, script), ...args], { cwd, env: { ...w.env, ...env } });
    let out = "", err = "";
    p.stdout.on("data", d => { out += d; });
    p.stderr.on("data", d => { err += d; });
    p.on("close", code => done({ code, out, err }));
  });
  // The repository has a remote origin on GitHub, and its branch main is pushed.
  fs.mkdirSync(w.repo);
  git(w.repo, "init", "-q", "-b", "main");
  git(w.repo, "remote", "add", "origin", "git@github.com:octo/app.git");
  w.write = (name, text) => { const f = path.join(w.repo, name); fs.mkdirSync(path.dirname(f), { recursive: true }); fs.writeFileSync(f, text); };
  w.write("a.txt", "one\ntwo\nthree\n");
  w.write("old.txt", "old\n");
  w.write(".gitignore", "*.log\n");
  git(w.repo, "add", "-A");
  git(w.repo, "commit", "-q", "-m", "first");
  w.push = () => git(w.repo, "update-ref", "refs/remotes/origin/main", "HEAD");
  w.push();
  w.head = () => git(w.repo, "rev-parse", "HEAD").trim();
  return w;
}
// noToken: the token is in no argument, no output and no file but the keychain.
function noToken(w, ...results) {
  for (const r of results) assert.ok(!(r.out + r.err).includes(TOKEN), "the token is in the output");
  const walk = d => fs.readdirSync(d, { withFileTypes: true }).flatMap(e => (e.isDirectory() ? walk(path.join(d, e.name)) : [path.join(d, e.name)]));
  for (const f of walk(w.dir)) if (path.basename(f) !== "keychain") assert.ok(!fs.readFileSync(f).includes(TOKEN), `the token is in ${f}`);
}
// form reads a multipart body.
async function form(one) {
  const f = await new Response(one.body, { headers: { "content-type": one.head["content-type"] } }).formData();
  return { spec: JSON.parse(f.get("spec")), patch: f.get("patch") ? Buffer.from(await f.get("patch").arrayBuffer()) : null };
}
const job = (more = {}) => ({ body: { id: JOB, state: "queued", repo: "octo/app", cmd: "x", ...more } });

test("connect: the page and the code, then the token goes into the keychain", async t => {
  let polls = 0;
  const w = await world(t, q => {
    if (q.url === "/v1/me") return { status: 401, body: { error: "no" } };
    const b = JSON.parse(q.body);
    if (b.agent) return { body: { code: "K7M 4QX", secret: "the-secret", page: "http://localhost:3200/#connect", expires_in: 300 } };
    polls++;
    if (polls === 2) return null; // the broker starts again
    return { body: polls < 4 ? { state: "waiting" } : { state: "allowed", token: TOKEN } };
  });
  const r = await w.run("api.sh", ["connect"]);
  assert.equal(r.code, 0, r.err);
  assert.match(r.out, /http:\/\/localhost:3200\/#connect/);
  assert.match(r.out, /K7M 4QX/);
  assert.match(r.out, /Claude Code is connected\./);
  assert.equal(fs.readFileSync(path.join(w.dir, "keychain"), "utf8").trim(), TOKEN);
  assert.ok(!(r.out + fs.readFileSync(path.join(w.dir, "args"), "utf8")).includes("the-secret"), "the secret of the request is visible");
  assert.equal(JSON.parse(w.seen[0].body).agent, "Claude Code");
  const me = await w.run("api.sh", ["GET", "/v1/me"]);
  assert.equal(w.seen.at(-1).head.authorization, `Bearer ${TOKEN}`);
  noToken(w, r, me);
});

test("connect: refused, late, and a keychain that does not take the token", async t => {
  let state = { state: "refused" };
  const w = await world(t, q => ({ body: JSON.parse(q.body).agent ? { code: "K7M 4QX", secret: "s", page: "p" } : state }));
  let r = await w.run("api.sh", ["connect", 'Co"dex']);
  assert.equal(r.code, 1);
  assert.match(r.err, /the owner refused\. Codex is not connected to Groundcrew/);
  assert.ok(!fs.existsSync(path.join(w.dir, "keychain")));
  state = { state: "expired" };
  r = await w.run("api.sh", ["connect"]);
  assert.equal(r.code, 1);
  assert.match(r.err, /did not answer in 5 minutes/);
  state = { state: "allowed", token: TOKEN };
  fs.writeFileSync(path.join(w.dir, "locked"), "");
  r = await w.run("api.sh", ["connect"]);
  assert.equal(r.code, 1);
  assert.match(r.err, /the keychain did not take the token/);
  noToken(w, r);
});

test("connect: an agent that is connected asks for nothing", async t => {
  const w = await world(t, () => ({ body: {} }));
  w.keychain(TOKEN);
  const r = await w.run("api.sh", ["connect"]);
  assert.equal(r.code, 0);
  assert.match(r.out, /connected already/);
  assert.deepEqual(w.seen.map(x => x.url), ["/v1/me"]);
});

test("api.sh: the request has the token, the task and the body", async t => {
  const w = await world(t);
  w.keychain(TOKEN);
  git(w.repo, "checkout", "-q", "-b", "fix/login");
  const r = await w.run("api.sh", ["POST", "/v1/connector/v1/actions/linear.list_issues", "-d", '{"input":{"q":"a b"}}']);
  assert.equal(r.code, 0, r.err);
  assert.equal(r.out.trim(), '{"ok":true}');
  const q = w.seen[0];
  assert.equal(q.head["x-groundcrew-task"], "octo/app fix/login");
  assert.equal(q.head["content-type"], "application/json");
  assert.equal(String(q.body), '{"input":{"q":"a b"}}');
  await w.run("api.sh", ["GET", "/v1/me"], { env: { GC_TASK: "my task" } });
  assert.equal(w.seen[1].head["x-groundcrew-task"], "my task");
  await w.run("api.sh", ["GET", "/v1/me"], { cwd: w.dir });
  assert.equal(w.seen[2].head["x-groundcrew-task"], path.basename(w.dir));
  // A trace of the shell has no token.
  const p = await new Promise(done => { const x = spawn("sh", ["-x", path.join(skill, "api.sh"), "GET", "/v1/me"], { cwd: w.repo, env: w.env }); let err = ""; x.stderr.on("data", d => { err += d; }); x.on("close", code => done({ code, out: "", err })); });
  assert.equal(p.code, 0);
  noToken(w, r, p);
});

test("api.sh: files go and come complete, and a refusal leaves no file", async t => {
  const film = crypto.randomBytes(3 << 20);
  const w = await world(t, q => (q.method === "PUT" ? { body: { size: q.body.length } } : q.url.endsWith("bad") ? { status: 404, body: { error: "there is no such file" } } : { raw: film }));
  w.keychain(TOKEN);
  w.write("film.mp4", film);
  let r = await w.run("api.sh", ["PUT", "/v1/artifacts/files/proof/film.mp4", "-T", "film.mp4"]);
  assert.equal(r.code, 0, r.err);
  assert.ok(w.seen[0].body.equals(film));
  r = await w.run("api.sh", ["GET", "/v1/jobs/x/files/film.mp4", "-o", "got.mp4"]);
  assert.equal(r.code, 0, r.err);
  assert.ok(fs.readFileSync(path.join(w.repo, "got.mp4")).equals(film));
  r = await w.run("api.sh", ["GET", "/v1/jobs/x/files/bad", "-o", "bad.mp4"]);
  assert.equal(r.code, 1);
  assert.match(r.err, /status 404[\s\S]*there is no such file/);
  assert.deepEqual(fs.readdirSync(w.repo).filter(f => f.startsWith("bad")), []);
});

test("api.sh: the token goes to no other computer", async t => {
  const w = await world(t);
  w.keychain(TOKEN);
  for (const url of ["http://evil.example:3200", "https://localhost:3200", "http://localhost:3200@evil.example:80", "http://localhost.evil.example:3200", "http://localhost:32x0", "http://localhost"]) {
    const r = await w.run("api.sh", ["GET", "/v1/me"], { env: { GC_URL: url } });
    assert.equal(r.code, 2, url);
  }
  for (const args of [["GET", "@evil.example/v1/"], ["GET", "http://evil.example/v1/me"], ["GET"], ["DELETE", "/v1/me"], [], ["GET", "/v1/me", "-x", "y"]]) assert.equal((await w.run("api.sh", args)).code, 2, args.join(" "));
  assert.equal(w.seen.length, 0);
  fs.rmSync(path.join(w.dir, "keychain"));
  const r = await w.run("api.sh", ["GET", "/v1/me"]);
  assert.equal(r.code, 1);
  assert.match(r.err, /not connected to Groundcrew.*api\.sh connect/);
  const gone = await w.run("api.sh", ["GET", "/v1/me"], { env: { GC_URL: "http://localhost:1" } });
  assert.equal(gone.code, 1); // no token for this address too
});

// installed runs the real "groundcrew skill install" for an installation at the port of $url.
// It returns run, which starts a script of the installed skill with no GC_URL.
function installed(w, url, program = ".claude") {
  const gc = path.join(w.dir, "ground crew");
  for (const d of ["scripts", "skills"]) fs.cpSync(path.resolve(import.meta.dirname, "../..", d), path.join(gc, d), { recursive: true });
  fs.writeFileSync(path.join(bin, "docker"), "#!/bin/sh\nexit 1\n", { mode: 0o755 });
  const { GC_URL, ...env } = w.env;
  const groundcrew = (...args) => execFileSync("sh", [path.join(gc, "scripts/groundcrew"), ...args], { cwd: w.repo, env: { ...env, GC_CONTAINER_MARK: "/none" }, encoding: "utf8" });
  const port = to => fs.writeFileSync(path.join(gc, ".env"), to ? `GC_PAGE_PORT=${new URL(to).port}\n` : "");
  port(url);
  groundcrew("skill", "install");
  const folder = path.join(w.dir, program, "skills/groundcrew");
  const run = (script, args, more = {}) => new Promise(done => {
    const p = spawn("sh", [path.join(folder, script), ...args], { cwd: w.repo, env: { ...env, ...more } });
    let out = "", err = "";
    p.stdout.on("data", d => { out += d; });
    p.stderr.on("data", d => { err += d; });
    p.on("close", code => done({ code, out, err }));
  });
  return { folder, groundcrew, port, run };
}
const allow = (q, page) => {
  if (q.url !== "/v1/access") return { body: { ok: true } };
  return { body: JSON.parse(q.body).agent ? { code: "K7M 4QX", secret: "s", page } : { state: "allowed", token: TOKEN } };
};

test("address: the installed skill of Claude Code and of Codex connects to the port of its installation, with no GC_URL", async t => {
  for (const program of [".claude", ".codex"]) {
    const w = await world(t, (q, x) => allow(q, `${x.url}/#connect`));
    fs.mkdirSync(path.join(w.dir, ".codex"));
    const s = installed(w, w.url, program);
    const r = await s.run("api.sh", ["connect"]);
    assert.equal(r.code, 0, r.err);
    assert.ok(r.out.includes(`${w.url}/#connect`), r.out);
    assert.match(r.out, /Claude Code is connected\./);
    const me = await s.run("api.sh", ["GET", "/v1/me"]);
    assert.equal(me.code, 0, me.err);
    assert.equal(w.seen.at(-1).head.authorization, `Bearer ${TOKEN}`);
    // send.sh has the same address.
    w.answer = () => job();
    const sent = await s.run("send.sh", ["linux", "--", "true"]);
    assert.equal(sent.out, `${JOB}\n`, sent.err);
    noToken(w, r, me, sent);
  }
});

test("address: GC_URL comes before the address of the installation", async t => {
  const w = await world(t);
  const other = await world(t);
  w.keychain(TOKEN);
  const s = installed(w, w.url);
  const r = await s.run("api.sh", ["GET", "/v1/me"], { GC_URL: other.url });
  assert.equal(r.code, 0, r.err);
  assert.deepEqual([w.seen.length, other.seen.length], [0, 1]);
  assert.equal((await s.run("api.sh", ["GET", "/v1/me"], { GC_URL: "" })).code, 0); // empty is the same as not set
  assert.equal(w.seen.length, 1);
});

test("address: after a change of the port the skill is old, and a second install corrects it", async t => {
  const w = await world(t);
  const next = await world(t);
  w.keychain(TOKEN);
  const s = installed(w, w.url);
  assert.match(s.groundcrew("skill", "status"), /^Claude Code: installed$/m);
  s.port(next.url);
  assert.match(s.groundcrew("skill", "status"), /^Claude Code: old$/m);
  s.groundcrew("skill", "install");
  assert.match(s.groundcrew("skill", "status"), /^Claude Code: installed$/m);
  assert.equal((await s.run("api.sh", ["GET", "/v1/me"])).code, 0);
  assert.deepEqual([w.seen.length, next.seen.length], [0, 1]);
});

test("address: a saved address of a different computer, or a broken one, gets no request and no token", async t => {
  const w = await world(t);
  w.keychain(TOKEN);
  const s = installed(w, w.url);
  const port = new URL(w.url).port;
  for (const text of ["", "\n", "3300", "http://evil.example:3200", `https://localhost:${port}`, `http://localhost:${port}@evil.example:80`, `http://localhost.evil.example:${port}`, "http://localhost:", "http://localhost:32x0", `${w.url}\nhttp://evil.example:80`, `http://evil.example:80\n${w.url}`, `${w.url}\r\n`, "\x00\xff$(touch ran)"]) {
    fs.writeFileSync(path.join(s.folder, "address"), text);
    fs.rmSync(path.join(w.dir, "args"), { force: true });
    for (const args of [["GET", "/v1/me"], ["connect"]]) {
      const r = await s.run("api.sh", args);
      assert.equal(r.code, 2, JSON.stringify(text));
      assert.match(r.err, /address must be http:\/\/localhost:PORT.*groundcrew skill install/, JSON.stringify(text));
      assert.ok(!r.err.includes("evil"), "the text of the file is in the output");
    }
    assert.ok(!fs.existsSync(path.join(w.dir, "args")), "the keychain or curl started");
  }
  assert.equal(w.seen.length, 0);
});

test("address: the texts for no answer and for no connection have the address, and the way to a different port", async t => {
  const w = await world(t, () => null);
  const way = /groundcrew skill install.*GC_URL=http:\/\/localhost:PORT/;
  // A skill that a person copied has no address: 3200.
  const copy = path.join(w.dir, "copy");
  fs.cpSync(skill, copy, { recursive: true });
  const { GC_URL, ...env } = w.env;
  const copied = (...args) => new Promise(done => { const p = spawn("sh", [path.join(copy, "api.sh"), ...args], { cwd: w.repo, env }); let err = ""; p.stderr.on("data", d => { err += d; }); p.on("close", code => done({ code, err })); });
  // A curl that gives no answer: a real Groundcrew could be at 3200.
  const deaf = path.join(w.dir, "deaf");
  fs.mkdirSync(deaf);
  fs.writeFileSync(path.join(deaf, "curl"), "#!/bin/sh\nexit 7\n", { mode: 0o755 });
  env.PATH = `${deaf}:${env.PATH}`;
  let r = await copied("connect");
  assert.equal(r.code, 3);
  assert.ok(r.err.includes("does not answer at http://localhost:3200."), r.err);
  assert.match(r.err, way);
  r = await copied("GET", "/v1/me");
  assert.equal(r.code, 1);
  assert.ok(r.err.includes("not connected to Groundcrew at http://localhost:3200."), r.err);
  assert.match(r.err, way);
  // The same with the address of the installation, and when a connected agent gets no answer.
  const s = installed(w, w.url);
  r = await s.run("api.sh", ["GET", "/v1/me"]);
  assert.ok(r.err.includes(`not connected to Groundcrew at ${w.url}.`), r.err);
  w.keychain(TOKEN);
  for (const args of [["connect"], ["GET", "/v1/me"]]) {
    r = await s.run("api.sh", args);
    assert.equal(r.code, 3);
    assert.ok(r.err.includes(`not answer at ${w.url}.`), r.err);
    assert.match(r.err, way);
  }
  r = await s.run("send.sh", ["wait", JOB], { GC_LOST: "0" });
  assert.equal(r.code, 3);
  assert.ok(r.err.includes(`not answer at ${w.url}.`), r.err);
  // With GC_URL, a new install would not help.
  r = await s.run("api.sh", ["connect"], { GC_URL: "http://localhost:1" });
  assert.ok(r.err.includes("not answer at http://localhost:1.") && /correct GC_URL/.test(r.err) && !r.err.includes("skill install"), r.err);
});

// state has all that a job must not change.
const state = w => {
  const files = execFileSync("sh", ["-c", "find .git -type f -exec cksum {} + | sort; ls -lA; git --no-optional-locks status --porcelain"], { cwd: w.repo, encoding: "utf8", env: { ...w.env, PATH: process.env.PATH } });
  return files;
};
// applied makes the tree of the job: the commit of GitHub with the patch.
function applied(w, base, patch) {
  const to = fs.mkdtempSync(path.join(w.dir, "vm "));
  git(w.dir, "clone", "-q", "--no-checkout", w.repo, to);
  git(to, "checkout", "-q", base);
  fs.writeFileSync(path.join(w.dir, "p"), patch);
  git(to, "apply", "--index", "--binary", path.join(w.dir, "p"));
  return to;
}

test("send.sh: the patch has the commits, the changes and the new files, and the repository does not change", async t => {
  const w = await world(t, () => job());
  w.keychain(TOKEN);
  const base = w.head();
  w.write("committed.txt", "a local commit\n");
  git(w.repo, "add", "-A");
  git(w.repo, "commit", "-q", "-m", "local");
  w.write("a.txt", "one\nTWO\nthree\n");
  git(w.repo, "add", "a.txt"); // in the index
  w.write("a.txt", "one\nTWO\nthree\nfour\n"); // and one more change
  fs.rmSync(path.join(w.repo, "old.txt"));
  w.write("new dir/ünï \"x\".bin", crypto.randomBytes(5000));
  w.write("run.sh", "#!/bin/sh\n");
  fs.chmodSync(path.join(w.repo, "run.sh"), 0o755);
  w.write("secret.log", "git ignores this\n");
  // Settings of the person that change the form of a patch.
  for (const [k, v] of [["diff.noprefix", "true"], ["diff.mnemonicPrefix", "true"], ["color.ui", "always"], ["diff.external", "false"], ["diff.context", "0"]]) git(w.repo, "config", k, v);
  fs.writeFileSync(path.join(w.repo, ".git/hooks/post-index-change"), "#!/bin/sh\ntouch hook-ran\n", { mode: 0o755 });
  const before = state(w);
  const r = await w.run("send.sh", ["run", "--artifact", "build/out.txt", "--timeout", "5", "--", "make test && echo \"a\tb\" \\ 'c'"], { cwd: path.join(w.repo, "new dir") });
  assert.equal(r.code, 0, r.err);
  assert.equal(r.out, `${JOB}\n`);
  assert.equal(state(w), before, "the repository changed");
  assert.match(r.err, /these files, which are not in git:/);
  assert.ok(!r.err.includes("secret.log"));
  const { spec, patch } = await form(w.seen[0]);
  assert.deepEqual(spec, { repo: "octo/app", base, cmd: "make test && echo \"a\tb\" \\ 'c'", artifacts: ["build/out.txt"], timeout_s: 300 });
  const vm = applied(w, base, patch);
  for (const f of ["a.txt", "committed.txt", "new dir/ünï \"x\".bin", "run.sh"]) assert.ok(fs.readFileSync(path.join(vm, f)).equals(fs.readFileSync(path.join(w.repo, f))), f);
  assert.ok(!fs.existsSync(path.join(vm, "old.txt")) && !fs.existsSync(path.join(vm, "secret.log")));
  assert.ok(fs.statSync(path.join(vm, "run.sh")).mode & 0o100);
  noToken(w, r);
});

test("send.sh: the base is a commit that is on GitHub, also after a merge", async t => {
  const w = await world(t, () => job());
  w.keychain(TOKEN);
  const first = w.head();
  // Nothing is new: no patch.
  await w.run("send.sh", ["linux", "--", "docker", "build", "-t", "it's", "."]);
  const one = await form(w.seen[0]);
  assert.deepEqual([one.spec.base, one.spec.os, one.spec.cmd, one.patch], [first, "linux", "docker build -t 'it'\\''s' .", null]);
  git(w.repo, "checkout", "-q", "-b", "work");
  w.write("mine.txt", "mine\n");
  git(w.repo, "add", "-A");
  git(w.repo, "commit", "-q", "-m", "mine");
  git(w.repo, "checkout", "-q", "main");
  w.write("theirs.txt", "theirs\n");
  git(w.repo, "add", "-A");
  git(w.repo, "commit", "-q", "-m", "theirs");
  w.push();
  git(w.repo, "checkout", "-q", "work");
  git(w.repo, "merge", "-q", "--no-edit", "main");
  const r = await w.run("send.sh", ["run", "--", "true"]);
  assert.equal(r.code, 0, r.err);
  const { spec, patch } = await form(w.seen[1]);
  assert.equal(spec.base, first);
  const vm = applied(w, spec.base, patch);
  assert.ok(fs.existsSync(path.join(vm, "mine.txt")) && fs.existsSync(path.join(vm, "theirs.txt")));
});

test("send.sh: a repository that a job cannot have", async t => {
  const w = await world(t, () => job());
  w.keychain(TOKEN);
  let r = await w.run("send.sh", ["run", "--", "true"], { cwd: w.dir });
  assert.equal(r.code, 2);
  git(w.repo, "update-ref", "-d", "refs/remotes/origin/main");
  r = await w.run("send.sh", ["run", "--", "true"]);
  assert.equal(r.code, 2);
  assert.match(r.err, /no commit of this branch is on GitHub/);
  for (const url of ["https://gitlab.com/a/b.git", "https://github.com.evil.example/a/b", "/some/folder"]) {
    git(w.repo, "remote", "set-url", "origin", url);
    r = await w.run("send.sh", ["run", "--", "true"]);
    assert.match(r.err, /not a repository of github\.com/, url);
  }
  w.push();
  for (const url of ["https://github.com/octo/app", "https://user:pw@github.com/octo/app.git", "ssh://git@github.com/octo/app.git", "git@github.com:octo/app.git"]) {
    git(w.repo, "remote", "set-url", "origin", url);
    r = await w.run("send.sh", ["run", "--", "true"]);
    assert.equal(r.code, 0, url + r.err);
    assert.equal((await form(w.seen.at(-1))).spec.repo, "octo/app");
    assert.ok(!r.err.includes("pw"));
  }
});

const plan = `version: 1
app: com.example.app
checks:
  - { name: lint, run: "true" }
tests:
  - xctest: AppUITests/Tempo/test_one   # the first
    on: [ipad, iphone]
  - xctest: "AppUITests/Login"
    scenarios:
      - "name: not a name"
    env:
      name: not a name
    name: Sign in
  - maestro: maestro/quick.yaml
  - { name: pay, xctest: AppTests/Pay, on: [iphone] }
`;
test("send.sh test: the full plan, one test, one method, and only the failed tests", async t => {
  const w = await world(t, () => job());
  w.keychain(TOKEN);
  w.write("tests/plan.yml", plan);
  git(w.repo, "add", "-A");
  git(w.repo, "commit", "-q", "-m", "plan");
  const send = async (...args) => { const r = await w.run("send.sh", ["test", ...args], { cwd: path.join(w.repo, "tests") }); assert.equal(r.code, 0, r.err); return { ...(await form(w.seen.at(-1))).spec, note: /not evidence/.test(r.err) }; };
  let s = await send("plan.yml");
  assert.deepEqual([s.timeout_s, s.test, s.note], [7200, { plan: "tests/plan.yml", commit: w.head(), dirty: false }, false]);
  for (const [name, want] of [
    ["AppUITests/Tempo/test_one", { entry: "AppUITests/Tempo/test_one" }],
    ["AppUITests/Login/test_open()", { entry: "Sign in", methods: ["AppUITests/Login/test_open"] }],
    ["Sign in", { entry: "Sign in" }],
    ["maestro/quick.yaml", { entry: "maestro/quick.yaml" }],
    ["AppTests/Pay/test_a", { entry: "pay", methods: ["AppTests/Pay/test_a"] }],
  ]) assert.deepEqual((await send("tests/plan.yml", "--only", name)).test.select, [want], name);
  s = await send("--only", "pay", "plan.yml", "--only", "Sign in");
  assert.deepEqual([s.test.select, s.note], [[{ entry: "pay" }, { entry: "Sign in" }], true]);
  w.write("a.txt", "a change\n");
  s = await send("plan.yml", "--failed-of", JOB);
  assert.deepEqual([s.test.failed_of, s.test.dirty, s.note], [JOB, true, true]);
  assert.equal((await send("plan.yml", "--full-because", 'a "new" test')).test.full_because, 'a "new" test');
  assert.equal((await send("plan.yml", "--build-only", "--timeout", "10")).test.build_only, true);
  const sent = w.seen.length;
  for (const [args, words] of [[["none.yml"], "there is no plan"], [["plan.yml", "--only", "App"], "the plan has no test App"], [["plan.yml", "--failed-of", "../x"], "not the ID"], [["plan.yml", "--failed-of", JOB, "--only", "pay"], "use only one"], [["plan.yml", "--timeout", "x"], "must be minutes"]]) {
    const r = await w.run("send.sh", ["test", ...args], { cwd: path.join(w.repo, "tests") });
    assert.equal(r.code, 2, args.join(" "));
    assert.ok(r.err.includes(words), r.err);
  }
  assert.equal(w.seen.length, sent, "a wrong command sent a job");
});

test("send.sh wait: it waits while the broker updates, and the exit code is the one of the job", async t => {
  const w = await world(t, (q, x) => {
    const n = x.seen.length;
    if (n === 1) return job({ state: "running" });
    if (n === 2 || n === 3) return null;
    if (n === 4) return { status: 502, body: { error: "starts" } };
    return job({ state: x.end, cmd: '{"state":"queued"}', next: 'run only what failed: "send.sh test"', error: undefined });
  });
  w.keychain(TOKEN);
  w.end = "failed";
  let r = await w.run("send.sh", ["wait", JOB]);
  assert.equal(r.code, 1);
  assert.match(r.out, /The job 0123456789abcdef: failed\nnext: run only what failed: "send\.sh test"/);
  assert.deepEqual([w.seen.length, w.seen[0].url], [5, `/v1/jobs/${JOB}?wait=300`]);
  w.end = "passed";
  r = await w.run("send.sh", ["wait", JOB]);
  assert.equal(r.code, 0);
  assert.equal((await w.run("send.sh", ["wait", "x/y"])).code, 2);
  w.answer = () => null;
  r = await w.run("send.sh", ["wait", JOB], { env: { GC_LOST: "1" } });
  assert.equal(r.code, 3);
  assert.match(r.err, /The job can still run/);
  w.answer = () => ({ status: 401, body: { error: "the owner removed its access" } });
  r = await w.run("send.sh", ["wait", JOB]);
  assert.equal(r.code, 1);
  assert.match(r.err, /removed its access/);
});

test("send.sh files: all files of the job, and no file outside of the folder", async t => {
  const files = { "log.txt": "the log", "artifacts/test/videos/my film #1.mp4": "film", "../evil": "x", "a/../../evil": "x" };
  const w = await world(t, q => {
    const name = decodeURIComponent(q.url.split("/files/")[1]);
    return name ? { raw: files[name] } : { body: { files: Object.entries(files).map(([p, x]) => ({ path: p, size: x.length })), more: false } };
  });
  w.keychain(TOKEN);
  const to = path.join(w.dir, "got it");
  const r = await w.run("send.sh", ["files", JOB, to]);
  assert.equal(r.code, 0, r.err);
  assert.equal(fs.readFileSync(path.join(to, "artifacts/test/videos/my film #1.mp4"), "utf8"), "film");
  assert.equal(fs.readFileSync(path.join(to, "log.txt"), "utf8"), "the log");
  assert.ok(!fs.existsSync(path.join(w.dir, "evil")) && /a file with a bad name/.test(r.err));
});
