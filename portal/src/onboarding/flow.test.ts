import assert from "node:assert/strict";
import { test } from "node:test";
import type { Login, Onboarding, Step } from "../api/types.ts";
import {
  addressOf,
  backFrom,
  badLamp,
  faultOf,
  lampsOf,
  legsOf,
  nextStop,
  runPhase,
  signInPhase,
  stop,
  stopOf,
} from "./flow.ts";

const view = (states: Record<string, string> = {}, flow = true) => ({
  flow,
  first_run: null,
  steps: Object.entries({
    engine: "done",
    settings: "done",
    images: "done",
    services: "done",
    sandbox_check: "done",
    sign_in: "todo",
    github: "todo",
    first_run: "todo",
    ...states,
  }).map(([id, state]) => ({ id, part: "core", who: "person", state }) as Step),
});
const login = (more: Partial<Login> = {}): Login => ({
  program: "claude",
  kind: "token",
  state: "missing",
  can_sign_in: true,
  signing_in: false,
  ...more,
});
const none = { logins: [login(), login({ program: "codex" })] };
const at = (address: string, d = view(), s = none) => addressOf(stopOf(address.split("/").filter(Boolean), d, s));

test("a new installation starts at the welcome", () => {
  assert.equal(at(""), "#onboarding/welcome");
  assert.equal(at("nothing"), "#onboarding/welcome");
});

test("a start with no address goes to the first open step", () => {
  assert.equal(at("", view({ sign_in: "done" })), "#onboarding/github");
  assert.equal(at("", view({ sign_in: "done", github: "skipped" })), "#onboarding/task");
  assert.equal(at("", view({ sign_in: "done", github: "done", first_run: "running" })), "#onboarding/run");
  assert.equal(at("", view({ sign_in: "done", github: "done", first_run: "failed" })), "#onboarding/run");
  const signing = { logins: [login(), login({ program: "codex", signing_in: true })] };
  assert.equal(at("", view(), signing), "#onboarding/signin/codex");
});

test("the end of the first task shows its result one time, then the other things to connect", () => {
  const all = { sign_in: "done", github: "done", first_run: "done" };
  assert.equal(at("", view(all)), "#onboarding/done");
  assert.equal(at("", view(all, false)), "#onboarding/more");
});

test("an address whose step cannot be there yet gives the open step", () => {
  assert.equal(at("task"), "#onboarding/program");
  assert.equal(at("run"), "#onboarding/program");
  assert.equal(at("done", view({ sign_in: "done" })), "#onboarding/github");
  assert.equal(at("tools/linear"), "#onboarding/program");
  assert.equal(at("signin/grok"), "#onboarding/program");
});

test("a step that is done stays at its own address", () => {
  const d = view({ sign_in: "done", github: "done" });
  assert.equal(at("github", d), "#onboarding/github");
  assert.equal(at("signin/claude", d), "#onboarding/signin/claude");
  assert.equal(at("task", view({ sign_in: "done", first_run: "running" })), "#onboarding/run");
});

test("the services have their own addresses", () => {
  const d = view({ sign_in: "done", github: "skipped", first_run: "done" });
  assert.equal(at("tools", d), "#onboarding/tools");
  assert.deepEqual(stopOf(["tools", "linear"], d, none), stop("tool", "linear"));
  assert.equal(at("tools/linear/try", d), "#onboarding/tools/linear/try");
  assert.equal(at("part", d), "#onboarding/more");
  // After a start, the broker checks the token of GitHub again. The person stays at the service.
  const checks = view({ sign_in: "done", github: "running", first_run: "done" });
  assert.equal(at("tools/linear", checks), "#onboarding/tools/linear");
  assert.equal(at("mac", checks), "#onboarding/mac");
  assert.deepEqual(backFrom(stop("tool", "linear", "try"), d), stop("tool", "linear"));
  assert.deepEqual(backFrom(stop("tool", "linear"), d), stop("tools"));
  assert.equal(backFrom(stop("run"), d), null);
  assert.deepEqual(backFrom(stop("run"), view({ sign_in: "done", first_run: "failed" })), stop("task"));
});

test("the marks of the way", () => {
  assert.equal(legsOf(stop("welcome"), view()), null);
  assert.deepEqual(legsOf(stop("signin", "claude"), view()), ["now", "", ""]);
  assert.deepEqual(legsOf(stop("task"), view({ sign_in: "done", github: "skipped" })), ["ok", "ok", "now"]);
});

test("a fault of the sandbox stops the screens that need a sandbox", () => {
  const d = view({ sandbox_check: "failed" });
  assert.equal(badLamp(d), 4);
  assert.deepEqual(lampsOf(d), [true, true, true, true, false]);
  assert.equal(faultOf(stop("welcome"), d, none)?.id, "sandbox_check");
  assert.equal(faultOf(stop("signin", "claude"), d, none)?.id, "sandbox_check");
  assert.equal(faultOf(stop("signin", "claude"), d, { logins: [login({ signing_in: true })] }), undefined);
  assert.equal(faultOf(stop("github"), d, none), undefined);
  assert.equal(faultOf(stop("welcome"), view({ images: "old" }), none), undefined);
  assert.equal(nextStop(d, none).place, "program");
});

test("the phases of a sign-in", () => {
  const now = { starts: false, opened: false, sent: false };
  const paste = login({ signing_in: true, sign_in_link: "https://claude.ai/x", sign_in_paste: true });
  assert.equal(signInPhase(login(), now), "start");
  assert.equal(signInPhase(login(), { ...now, starts: true }), "wait");
  assert.equal(signInPhase(login({ signing_in: true }), now), "wait");
  assert.equal(signInPhase(paste, now), "open");
  assert.equal(signInPhase(paste, { ...now, opened: true }), "code");
  assert.equal(signInPhase(paste, { ...now, opened: true, sent: true }), "check");
  assert.equal(signInPhase({ ...paste, sign_in_paste: false, sign_in_code: "ABCD-1" }, now), "device");
  assert.equal(signInPhase(login({ sign_in_error: "no code" }), now), "fault");
  assert.equal(signInPhase(login(), { ...now, notStarted: true }), "fault");
  assert.equal(signInPhase(login({ state: "ok" }), now), "done");
  assert.equal(signInPhase(login({ state: "ending", sign_in_error: "no code" }), now), "kept");
  assert.equal(signInPhase(login({ state: "ok" }), { ...now, notStarted: true }), "kept");
});

test("the marks of the first task come from the sandbox and its output", () => {
  const run = { task: "t1", program: "claude", prompt: "", state: "running", seconds: 1, exit_code: null };
  const d = (more: object) => ({ first_run: { ...run, ...more } }) as Pick<Onboarding, "first_run">;
  const box = (state: "starting" | "running") => ({
    sandboxes: [
      {
        key_id: "k",
        label: { kind: "task", task: "t1" },
        state,
        old: false,
        can_delete: false,
        runs: [{ id: "r", program: "claude", state, since: "", can_stop: false }],
      },
    ],
  });
  assert.equal(runPhase(d({}), { sandboxes: [] }), 0);
  assert.equal(runPhase(d({}), box("starting")), 0);
  assert.equal(runPhase(d({}), box("running")), 1);
  assert.equal(runPhase(d({ output: ["x"] }), { sandboxes: [] }), 1);
  assert.equal(runPhase(d({ state: "done" }), { sandboxes: [] }), 3);
});
