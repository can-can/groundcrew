import assert from "node:assert/strict";
import { test } from "node:test";
import { ApiError, call } from "./client.ts";

const answer = (body: BodyInit | null, status: number) => {
  globalThis.fetch = async () => new Response(body, { status });
};
const fault = async () => {
  try {
    await call("api/state");
  } catch (e) {
    assert.ok(e instanceof ApiError);
    return [e.status, e.message];
  }
  return "no fault";
};

/** An answer whose connection breaks after its first part. */
const cut = (first: string) =>
  new ReadableStream({
    pull(c) {
      if (first) c.enqueue(new TextEncoder().encode(first));
      else c.error(new TypeError("network error"));
      first = "";
    },
  });

test("an answer that did not arrive complete is a fault, not empty data", async () => {
  const text = [0, "The answer of the broker did not arrive complete."];
  answer(cut('{"version":"1","sandboxes":['), 200);
  assert.deepEqual(await fault(), text);
  answer('{"version":"1","sandboxes":[', 200);
  assert.deepEqual(await fault(), text);
  answer(cut('{"error":"The broker'), 502);
  assert.deepEqual(await fault(), [502, "The broker gave the status 502."]);
});

test("an accepted request can have no data", async () => {
  answer("", 202);
  assert.deepEqual(await call("api/macs/mini/check", { body: {} }), {});
  answer(null, 204);
  assert.equal(await call("api/sign-out", { body: {} }), null);
});

test("a good answer gives its data, and a refusal gives its status and text", async () => {
  answer('{"version":"1"}', 200);
  assert.deepEqual(await call("api/state"), { version: "1" });
  answer('{"error":"The key is wrong."}', 401);
  assert.deepEqual(await fault(), [401, "The key is wrong."]);
  answer("<html>Bad gateway</html>", 502);
  assert.deepEqual(await fault(), [502, "The broker gave the status 502."]);
});
