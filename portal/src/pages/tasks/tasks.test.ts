import assert from "node:assert/strict";
import { test } from "node:test";
import type { Label, PageTask, Sandbox } from "../../api/types.ts";
import { taskGroups } from "./groups.ts";
import { outputLines, pullRequest } from "./output.ts";

test("a note stands at the place of lost lines", () => {
  const lines = outputLines([
    { n: 1, text: "a" },
    { n: 4, text: "b" },
    { n: 6, text: "c" },
  ]);
  assert.deepEqual(
    lines.map((l) => l.text),
    ["a", "[... 2 lines are not shown ...]", "b", "[... 1 line is not shown ...]", "c"],
  );
});

test("the link of the pull request is made only from good parts", () => {
  const of = (text: string) => pullRequest([{ n: 1, text }]);
  assert.deepEqual(of("see https://github.com/demo/app/pull/12."), {
    href: "https://github.com/demo/app/pull/12",
    number: "12",
  });
  for (const bad of [
    "https://github.com/demo/../pull/1",
    "https://github.com/demo/app/pull/12x",
    "http://github.com/a/b/pull/1",
  ])
    assert.equal(of(bad), null, bad);
});

test("the things of a task are one row, and a task with a run is first", () => {
  const issue = (id: string, more: Partial<Label> = {}): Label => ({
    kind: "issue",
    platform: "acme",
    issue_id: id,
    issue: `A-${id}`,
    ...more,
  });
  const box = (key_id: string, label: Label, last: string, run = false): Sandbox => ({
    key_id,
    label,
    state: "idle",
    last,
    old: false,
    can_delete: true,
    runs: run ? [{ id: "r", program: "claude", state: "running", since: last, can_stop: true }] : [],
  });
  const task = { task: "3f9a", state: "done", started: "2026-12-09T09:00:00Z" } as PageTask;
  const { groups, other } = taskGroups(
    {
      sandboxes: [
        box("1", issue("1", { agent: "Mia" }), "2026-12-09T08:00:00Z"),
        box("2", issue("2"), "2026-12-09T06:00:00Z", true),
        box("3", issue("1", { agent: "Leo" }), "2026-12-09T07:00:00Z"),
        box("4", { kind: "chat" }, "2026-12-09T07:00:00Z"),
      ],
      macs: [],
      queue: [],
      last_jobs: [],
    },
    [task],
    [],
  );
  assert.deepEqual(
    groups.map((g) => [g.key, g.sandboxes.length, [...g.agents].join()]),
    [
      ["2", 1, ""],
      ["3f9a", 0, ""],
      ["1", 2, "Mia,Leo"],
    ],
  );
  assert.deepEqual(
    other.map((x) => x.key_id),
    ["4"],
  );
});
