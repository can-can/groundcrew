import assert from "node:assert/strict";
import { test } from "node:test";
import type { BrokerState, KeyRow, Label, Sandbox } from "../../api/types.ts";
import { needsOf } from "./needs.ts";
import { movesOf, placed, type Seen, standsOf } from "./scene.ts";

const label = (n: number, more: Partial<Label> = {}): Label => ({
  kind: "issue",
  platform: "acme",
  issue: `DEMO-${n}`,
  issue_id: `i${n}`,
  title: `Title ${n}`,
  agent: "Leo",
  workspace: "App",
  ...more,
});
const sandbox = (n: number, runs: Partial<Sandbox["runs"][0]>[] = [{}], more: Partial<Label> = {}): Sandbox => ({
  key_id: `s${n}`,
  label: label(n, more),
  state: "running",
  old: false,
  can_delete: false,
  runs: runs.map((r) => ({
    id: `r${n}`,
    program: "claude",
    state: "running",
    since: new Date(Date.UTC(2026, 11, 9, 8, n)).toISOString(),
    can_stop: true,
    ...r,
  })),
});
const state = (more: Partial<BrokerState>) =>
  ({
    now: "2026-12-09T09:00:00Z",
    sandboxes: [],
    macs: [],
    queue: [],
    last_jobs: [],
    faults: [],
    ...more,
  }) as unknown as BrokerState;

test("a stand is a sandbox with a run, and it tells the last step", () => {
  const s = state({
    sandboxes: [
      sandbox(2, [{ step: "Runs npm test" }]),
      sandbox(1, [{ state: "starting", step: "old" }]),
      sandbox(3, []),
    ],
  });
  assert.deepEqual(
    standsOf(s, []).map((x) => [x.id, x.who, x.code, x.title, x.state, x.says]),
    [
      ["s1", "Leo", "DEMO-1", "Title 1", "starts", "Starts"],
      ["s2", "Leo", "DEMO-2", "Title 2", "works", "Runs npm test"],
    ],
  );
});

test("a task at a usage limit keeps its stand", () => {
  const wait = (n: number) => ({
    key_id: `s${n}`,
    key: { platform: "acme", agent_id: "a", kind: "issue", parent_id: `i${n}` },
    program: "claude",
    since: "2026-12-09T08:30:00Z",
  });
  const s = state({
    sandboxes: [sandbox(1, []), sandbox(2)],
    limits: { blocks: [], waits: [wait(1), wait(2), wait(9)] },
  });
  const got = standsOf(s, []);
  assert.deepEqual(
    got.map((x) => [x.id, x.state, x.code]),
    [
      ["s2", "works", "DEMO-2"], // a run is more than an old wait
      ["s1", "limit", "DEMO-1"],
      ["s9", "limit", "Issue"], // its sandbox is gone
    ],
  );
  assert.equal(got[1].says, "At a usage limit");
  const until = (t: string) =>
    standsOf(
      { ...s, limits: { blocks: [{ program: "claude", reason: "", since: "", until: t }], waits: [wait(1)] } },
      [],
    )
      .filter((x) => x.state === "limit")
      .map((x) => x.says)
      .join();
  assert.match(until("2026-12-09T12:00:00Z"), /^At a limit until \d\d:\d\d$/);
  assert.match(until("2026-12-12T12:00:00Z"), /^At a limit until \S+ \S+, \d\d:\d\d$/); // a different day
});

test("the task of the portal, a chat and a model check have a name", () => {
  const s = state({
    sandboxes: [
      sandbox(1, [{ program: "codex" }], { kind: "task", issue: "", issue_id: "", task: "7f", agent: "" }),
      sandbox(2, [{}], { kind: "chat", issue: "", issue_id: "", title: "" }),
      sandbox(3, [{}], { kind: "probe", issue: "", issue_id: "", agent: "claude" }),
    ],
  });
  const task = { task: "7f", prompt: "Fix\nthe test" } as never;
  assert.deepEqual(
    standsOf(s, [task]).map((x) => [x.who, x.code, x.title]),
    [
      ["Codex", "Task 7f", "Fix the test"],
      ["Leo", "Chat", "App"],
      ["Groundcrew", "", "Model check: Claude"],
    ],
  );
});

test("a stand keeps its place", () => {
  assert.deepEqual(placed([], []), [null, null, null, null]);
  assert.deepEqual(placed([], ["a", "b"]), ["a", "b", null, null]);
  assert.deepEqual(placed(["a", "b", "c", null], ["c", "d"]), ["d", null, "c", null]);
  assert.deepEqual(placed(["a", "b", "c", "d", "e"], ["a", "d"]), ["a", null, null, "d"]);
  const many = [..."abcdefghijklmn"];
  assert.deepEqual(placed([], many), many);
  assert.deepEqual(placed(many, ["a", "b", "g"]), ["a", "b", null, null, null, null, "g"]);
});

test("a vehicle shows only what is new", () => {
  const seen = (more: Partial<Seen>): Seen => ({
    stands: standsOf(state({ sandboxes: [sandbox(1)] }), []),
    jobs: [],
    calls: [],
    ...more,
  });
  const call = (at: string, key_id = "s1") => ({ at, key_id, action: "linear.create_issue" });
  const old = seen({ calls: [call("2026-12-09T08:00:00Z")] });
  assert.deepEqual(movesOf(undefined, old), []);
  assert.deepEqual(movesOf(old, old), []);
  assert.deepEqual(
    movesOf(old, seen({ calls: [call("2026-12-09T08:00:05Z"), call("2026-12-09T08:00:06Z", "gone"), ...old.calls] })),
    [{ kind: "call", id: "s1", service: "linear" }],
  );
  // The page read the calls for the first time: they are not new.
  assert.deepEqual(movesOf(seen({ calls: undefined }), old), []);
  const job = { id: "j1", label: label(1) };
  assert.deepEqual(movesOf(seen({}), seen({ jobs: [job, { id: "j2", label: label(1, { agent: "Ivy" }) }] })), [
    { kind: "job", id: "s1" },
  ]);
  const waits = seen({});
  waits.stands = waits.stands.map((x) => ({ ...x, state: "limit" as const }));
  assert.deepEqual(movesOf(waits, seen({})), [{ kind: "resume", id: "s1" }]);
});

test("what needs the person: problems first, and a computer that is off only when a job waits", () => {
  const key = (more: Partial<KeyRow>): KeyRow => ({
    id: "k",
    title: "Key",
    who: "",
    kept: "store",
    state: "ok",
    ends: null,
    since: null,
    page: "access",
    ...more,
  });
  const mac = { name: "mac-1", online: false } as never;
  assert.deepEqual(needsOf(state({ macs: [mac] }), [key({})], undefined), []);
  const got = needsOf(
    state({
      macs: [mac],
      queue: [{ id: "j", label: label(1) } as never],
      faults: [{ id: "f", at: "2026-12-09T08:00:00Z", label: label(11), text: "No branch main." }],
    }),
    [
      key({ id: "crm", state: "ending", page: "tools/crm", warn: "The key of CRM ends in 3 days. Make a new one." }),
      key({ id: "grok", state: "ended", warn: "The Grok sign-in ended. The tasks of Grok cannot start." }),
    ],
    undefined,
  );
  assert.deepEqual(
    got.map((n) => [n.kind, n.title, n.to?.[0]]),
    [
      ["bad", "DEMO-11: Leo did not start", undefined],
      ["bad", "The Grok sign-in ended", "#access"],
      ["bad", "1 job waits for a Mac", "#machines"],
      ["wait", "The key of CRM ends in 3 days", "#tools/crm"],
    ],
  );
  assert.equal(got[2].text, "mac-1 is not connected. Is the computer on?");
});

test("a machine that started again with no token needs one click", () => {
  const ask = (id: string) => ({ id, code: id.toUpperCase(), since: "2026-12-09T08:00:00Z" });
  const box = (...ids: string[]) => ({ name: "tests-1", os: "linux", online: false, asks: ids.map(ask) }) as never;
  const queue = [{ id: "j", os: "linux", label: label(1) } as never];
  const got = needsOf(state({ macs: [box("ab12")], queue }), [], undefined);
  assert.deepEqual(
    got.map((n) => [n.kind, n.title, n.post?.[0]]),
    [["wait", "tests-1 waits for your permission", "api/macs/tests-1/allow/ab12"]],
  );
  // Two computers with the same name: the page Machines explains it.
  const [two] = needsOf(state({ macs: [box("ab12", "cd34")] }), [], undefined);
  assert.equal(two.post, undefined);
  assert.deepEqual(two.to, ["#machines", "Open Machines"]);
});

test("a push that no account can do needs the person", () => {
  const need = { id: "n1", repo: "ada/tool", owner: "ada", agent: "Tim", at: "2026-12-09T08:00:00Z" };
  const [none, closed] = needsOf(state({ code_needs: [need, { ...need, id: "n2", account: "b1" }] }), [], undefined);
  assert.equal(none.title, "No account can push to ada/tool");
  assert.deepEqual(none.to, ["#access/connect/ada", "Connect ada"]);
  assert.equal(none.hide, "api/code-accounts/needs/n1/hide");
  // An account can push there, but the owner did not permit it for this agent.
  assert.equal(closed.title, "Tim cannot use the account for ada/tool");
  assert.deepEqual(closed.to, ["#access/b1", "Select the agents"]);
});

test("Groundcrew signature refusal, rollback, and owner decision appear in Needs you", () => {
  const got = needsOf(
    state({
      version: "0.2.0",
      upgrades: {
        programs: {},
        offers: { groundcrew: { version: "0.3.0", manual_below: "0.3.0", decide_note: "Back up volumes first." } },
        can: true,
        command: "groundcrew update",
        automatic: false,
        gc_automatic: true,
        gc_refused: "0.2.1",
        gc_returned: "0.2.2",
        gc_needs_decision: true,
      },
    }),
    [],
    undefined,
  );
  assert.deepEqual(
    got.map((n) => [n.id, n.kind, n.title, n.text, n.to?.[1]]),
    [
      ["gc-refused", "bad", "Groundcrew refused an update", "Version 0.2.1 has no valid signature.", "See why"],
      ["update", "bad", "The update did not succeed", "Version 0.2.0 runs again.", "See why"],
      ["gc-decide", "wait", "Groundcrew 0.3.0 needs your decision", "It does not install by itself.", "View update"],
    ],
  );
});

test("a store key still on disk shows a Move the key off the disk need", () => {
  const got = needsOf(
    state({
      lock: {
        locked: false,
        mode: "disk",
        on_disk: true,
        can_type_secret: true,
        setup_command: "groundcrew unlock --setup",
        waits: [],
      },
    }),
    [],
    undefined,
  );
  assert.equal(got.length, 1);
  assert.equal(got[0].id, "move-key");
  assert.equal(got[0].title, "Move the key off the disk");
  assert.equal(got[0].moveKeyCommand, "groundcrew unlock --setup");
});

test("a key only in memory, and old key files, are each one need", () => {
  const of = (mode: string, on_disk: boolean) =>
    needsOf(state({ lock: { locked: false, mode, on_disk, can_type_secret: true, waits: [] } }), [], undefined).map(
      (n) => [n.id, !!n.choosePassphrase],
    );
  assert.deepEqual(of("ephemeral", false), [["save-key", true]]);
  assert.deepEqual(of("mac_keychain", true), [["old-keys", false]]);
  assert.deepEqual(of("passphrase", true), [["old-keys", false]]);
  assert.deepEqual(of("mac_keychain", false), []);
});
