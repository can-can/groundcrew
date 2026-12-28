import assert from "node:assert/strict";
import { test } from "node:test";
import type { KeyRow } from "../api/types.ts";
import { byEnd, endMarks, endText } from "./ends.ts";

const now = "2026-12-09T08:00:00Z";
const key = (id: string, days: number | null, more: Partial<KeyRow> = {}): KeyRow => ({
  id,
  title: id,
  who: "",
  kept: "store",
  state: "ok",
  ends: days === null ? null : new Date(+new Date(now) + days * 864e5).toISOString(),
  since: null,
  page: "access",
  ...more,
});

test("a key tells when it ends", () => {
  assert.equal(endText(key("a", 3, { state: "ending" }), now), "Ends in 3 days");
  assert.equal(endText(key("a", 1, { state: "ending" }), now), "Ends in 1 day");
  assert.match(endText(key("a", 80), now), /^Ends \S/);
  assert.match(endText(key("a", 400), now), /2028/);
  assert.equal(endText(key("a", null, { ends_text: "No end date" }), now), "No end date");
  assert.equal(endText(key("a", null), now), "Not known");
  assert.equal(endText(key("a", null, { state: "ended" }), now), "Ended");
  assert.equal(endText(key("a", -2), now), "Ended");
  assert.equal(endText(key("a", null, { state: "fault" }), now), "Fault");
});

test("the keys that need the person are first, and keys with no end are last", () => {
  const list = [
    key("none", null),
    key("late", 300),
    key("soon", 3, { state: "ending" }),
    key("old", null, { state: "ended" }),
    key("mid", 80),
  ];
  assert.deepEqual(
    byEnd(list).map((k) => k.id),
    ["old", "soon", "mid", "late", "none"],
  );
});

test("the line has a mark for each end that has room for its text", () => {
  const marks = endMarks(
    [key("a", 3), key("b", 80), key("c", 200), key("d", 330), key("gone", -1), key("none", null)],
    now,
    14,
  );
  assert.deepEqual(
    marks.map((m) => [m.id, m.high]),
    [
      ["a", true],
      ["b", false],
      ["c", true],
      ["d", false],
    ],
  );
  assert.ok(marks.every((m) => m.at > 0 && m.at < 100));
  // Three keys on one day: two texts, one above and one below the line. The third name is with the second.
  const near = endMarks([key("a", 100), key("b", 100), key("c", 101)], now, 14);
  assert.deepEqual(
    near.map((m) => m.names),
    [["a"], ["b", "c"]],
  );
  // One key needs no line.
  assert.deepEqual(endMarks([key("a", 3)], now, 14), []);
});
