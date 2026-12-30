import test from "node:test";
import assert from "node:assert/strict";
import { select, manifestVersion } from "./catalog.mjs";

test("a new release does not reset the wait for the previous one", () => {
  const first = select("1.1.0", "", "2026-01-01");
  assert.equal(first.wait, "2026-01-04");
  assert.deepEqual(select("1.2.0", first, "2026-01-04"), {version:"1.1.0"});
  assert.deepEqual(select("1.2.0", first, "2026-01-02", "1.2.0"), {version:"1.2.0"});
});
test("no address from a version", () => {
  assert.throws(() => manifestVersion("2.3.0/../../bad"));
  assert.throws(() => manifestVersion("2.3.0-foo"));
  assert.equal(manifestVersion("2.3.0-123"),"2.3.0-123");
});
