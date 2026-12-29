import assert from "node:assert/strict";
import { test } from "node:test";
import type { CodeAccount } from "../api/types.ts";
import { countText, endText, isOwnerName, othersFor, stateOf, tokenPage } from "./code.ts";

const account = (more: Partial<CodeAccount> = {}): CodeAccount => ({
  id: "github",
  platform: "github",
  way: "token",
  owner: "acme",
  state: "ok",
  source: "page",
  ends: null,
  ends_soon: false,
  added: null,
  repos: [{ name: "acme/shop", push: "yes", selected: false }],
  repo_count: 1,
  more_repos: false,
  repos_known: true,
  access: { all: true, scopes: [], agents: [] },
  ...more,
});
const repos = (push: "yes" | "no" | "unknown") => [{ name: "acme/shop", push, selected: false }];

test("the state of a code account is what an agent can do with it", () => {
  const word = (more: Partial<CodeAccount>) => stateOf(account(more))[1];
  assert.equal(word({}), "Can push");
  assert.equal(word({ repos: repos("no") }), "Read only");
  // One of the repositories that are not in the list can permit a push.
  assert.equal(word({ repos: repos("no"), more_repos: true }), "Connected");
  assert.equal(word({ repos: repos("unknown") }), "Checks");
  assert.equal(word({ repos: [], repo_count: 0 }), "No repository");
  assert.equal(word({ state: "pending", way: "app" }), "Not finished");
  assert.equal(word({ state: "ended" }), "Does not work");
  assert.equal(word({ ends_soon: true }), "Ends soon");
});

test("the number of the repositories and the end, in words", () => {
  assert.equal(countText(account()), "1 repository");
  assert.equal(countText(account({ repo_count: 100, more_repos: true })), "100 repositories or more");
  assert.equal(countText(account({ way: "app", repo_count: 140, more_repos: true })), "140 repositories");
  assert.equal(countText(account({ repos_known: false })), "");
  assert.match(endText(account({ way: "app" })), /No end date/);
  assert.match(endText(account({ ends: "2027-02-25T08:00:00Z" })), /ends on/);
});

test("two accounts can push to one repository", () => {
  const a = account();
  const b = account({ id: "b", repos: [{ name: "Acme/Shop", push: "yes", selected: false }] });
  const file = account({ id: "file-1", source: "agents" });
  assert.deepEqual(
    othersFor([a, b, file], a, "acme/shop").map((x) => x.id),
    ["b"],
  );
  assert.deepEqual(othersFor([a, account({ id: "c", repos: repos("no") })], a, "acme/shop"), []);
});

test("the page of GitHub for a token has the two permissions, and the organization", () => {
  const p = new URL(tokenPage("acme")).searchParams;
  assert.deepEqual([p.get("contents"), p.get("pull_requests"), p.get("target_name")], ["write", "write", "acme"]);
  assert.equal(new URL(tokenPage()).searchParams.has("target_name"), false);
  assert.deepEqual(["acme", "Your-Org", "a b", "", "a/b", "-a"].map(isOwnerName), [
    true,
    true,
    false,
    false,
    false,
    false,
  ]);
});
