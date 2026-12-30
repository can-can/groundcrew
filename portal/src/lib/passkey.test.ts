import assert from "node:assert/strict";
import test from "node:test";
import {
  fromBytes,
  isPasskeyHost,
  passkeyLabel,
  prepareCreationOptions,
  prepareRequestOptions,
  toBytes,
} from "./passkey.ts";

test("isPasskeyHost allows only localhost or https hostnames", () => {
  assert.equal(isPasskeyHost("http:", "localhost"), true);
  assert.equal(isPasskeyHost("https:", "localhost"), true);
  assert.equal(isPasskeyHost("https:", "crew.example.com"), true);
  assert.equal(isPasskeyHost("http:", "crew.example.com"), false);
  assert.equal(isPasskeyHost("http:", "192.0.2.10"), false);
  assert.equal(isPasskeyHost("https:", "192.0.2.10"), false);
  assert.equal(isPasskeyHost("http:", "127.0.0.1"), false);
  assert.equal(isPasskeyHost("http:", "[::1]"), false);
  assert.equal(isPasskeyHost("https:", ""), false);
});

test("base64url helpers round-trip arbitrary bytes", () => {
  const sample = new Uint8Array([0, 1, 251, 252, 253, 254, 255]);
  const enc = fromBytes(sample.buffer);
  assert.equal(enc.includes("+"), false);
  assert.equal(enc.includes("/"), false);
  assert.equal(enc.includes("="), false);
  assert.deepEqual(new Uint8Array(toBytes(enc)), sample);
});

test("prepareCreationOptions and prepareRequestOptions decode binary fields", () => {
  const creation = prepareCreationOptions({
    challenge: "AQID",
    rp: { id: "localhost", name: "Groundcrew" },
    user: { id: "BAUG", name: "owner@localhost", displayName: "Groundcrew owner" },
    pubKeyCredParams: [{ type: "public-key", alg: -7 }],
    excludeCredentials: [{ type: "public-key", id: "BwgJ" }],
  });
  assert.deepEqual(new Uint8Array(creation.challenge as ArrayBuffer), new Uint8Array([1, 2, 3]));
  assert.deepEqual(new Uint8Array(creation.user.id as ArrayBuffer), new Uint8Array([4, 5, 6]));
  assert.deepEqual(new Uint8Array(creation.excludeCredentials?.[0].id as ArrayBuffer), new Uint8Array([7, 8, 9]));

  const req = prepareRequestOptions({ challenge: "AQID", rpId: "localhost" });
  assert.deepEqual(new Uint8Array(req.challenge as ArrayBuffer), new Uint8Array([1, 2, 3]));
});

test("passkeyLabel adapts to platform", () => {
  assert.equal(passkeyLabel("Mozilla/5.0 (iPhone; CPU iPhone OS 18_1)").button, "Face ID");
  assert.equal(passkeyLabel("Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7)").button, "Touch ID");
  assert.equal(passkeyLabel("Mozilla/5.0 (X11; Linux x86_64)").button, "a passkey");
});
