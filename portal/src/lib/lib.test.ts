import assert from "node:assert/strict";
import { test } from "node:test";
import type { GitHubToken, Onboarding, Step } from "../api/types.ts";
import { forOS, short, span, webAddress } from "./format.ts";
import { endText, moreRepos, reposLine, reposText } from "./github.ts";
import { href, routeParts } from "./route.ts";
import { isTurn, keepCore, personSteps, personTurn } from "./steps.ts";

test("an address of a page has any character, and old addresses work", () => {
  assert.deepEqual(routeParts(href("tools", "a/b c")), ["tools", "a/b c"]);
  for (const [old, now] of Object.entries({
    "#runs/3f9a": ["tasks", "3f9a"],
    "#tasks/acme/scope/issue": ["tasks", "acme", "scope", "issue"],
    "#start": ["now", "new"],
    "#setup": ["settings", "setup"],
    "#signins": ["access"],
    "#keys": ["access"],
    "#connectors": ["tools"],
    "#connectors/linear": ["tools", "linear"],
    "#macs": ["machines"],
  }))
    assert.deepEqual(routeParts(old), now, old);
  assert.deepEqual(routeParts("#runs-old"), ["runs-old"]);
  assert.deepEqual(routeParts("#%E0"), ["%E0"]);
});

test("texts", () => {
  assert.equal(span("2026-12-09T08:00:00Z", "2026-12-09T09:05:00Z"), "1 h 5 min");
  assert.equal(
    forOS("linux", "Disk of the build VM on the Macs with macOS"),
    "Disk of the Linux machine on the Linux machines with Linux",
  );
  assert.equal(forOS("", "The Mac"), "The Mac");
  assert.equal(short("a\n b"), "a b");
  assert.equal(webAddress("javascript:alert(1)"), null);
  assert.equal(webAddress("https://example.com/a")?.host, "example.com");
});

const step = (id: string, part: string, state: Step["state"], who: Step["who"] = "person"): Step => ({
  id,
  part,
  who,
  state,
});
const steps = (...of: Step[]) => ({ steps: of }) as Onboarding;

test("a step waits for the person", () => {
  assert.equal(isTurn(step("mac_agent", "macos", "todo", "terminal")), true);
  assert.equal(isTurn(step("images", "core", "todo", "terminal")), false);
  assert.equal(isTurn(step("mac_image", "macos", "failed", "groundcrew")), true);
  const d = steps(
    step("acme", "acme", "done"),
    step("acme_runtime", "acme", "failed", "groundcrew"),
    step("mac_added", "macos", "todo"),
    step("other", "other", "ask"),
  );
  // A step of Groundcrew in one part does not hide a step of the person in the next part.
  assert.equal(personTurn(d), true);
  assert.equal(personSteps(d), 1);
});

test("a check after a start of the broker does not change a complete core part", () => {
  const good = steps(step("github", "core", "done"), step("acme", "acme", "ask"));
  const checks = steps(step("github", "core", "running"));
  const kept = keepCore(good, checks);
  assert.equal(kept.checks, true);
  assert.deepEqual(
    kept.steps.map((st) => [st.id, st.state]),
    [
      ["github", "done"],
      ["acme", "ask"],
    ],
  );
  const failed = steps(step("github", "core", "failed"));
  assert.equal(keepCore(good, failed), failed);
  assert.equal(keepCore(undefined, checks), checks);
  const first = steps(step("first_run", "core", "running"));
  assert.equal(keepCore(good, first), first);
});

test("what GitHub told about the token, in words", () => {
  const token = (more: Partial<GitHubToken>): GitHubToken => ({
    ends: null,
    ends_soon: false,
    repos_known: true,
    repos: ["ada/shop-app", "ada/shop-api"],
    repo_count: 2,
    more_repos: false,
    ...more,
  });
  assert.equal(reposText(token({})), "Groundcrew can use 2 repositories.");
  assert.equal(reposLine(token({})), "Groundcrew can use 2 repositories: ada/shop-app, ada/shop-api.");
  assert.equal(reposText(token({ repos: ["ada/one"], repo_count: 1 })), "Groundcrew can use 1 repository.");
  // GitHub has more pages: the number is not the full number.
  const many = token({ repo_count: 100, more_repos: true });
  assert.equal(reposText(many), "Groundcrew can use 100 repositories or more.");
  assert.equal(reposLine(many), "Groundcrew can use 100 repositories or more: ada/shop-app, ada/shop-api, and more.");
  assert.equal(moreRepos(token({ repo_count: 25 })), 23);
  assert.equal(
    reposLine(token({ repo_count: 25 })),
    "Groundcrew can use 25 repositories: ada/shop-app, ada/shop-api, and 23 more.",
  );
  // No repository: the step has the sentence, so the row has no second one.
  const none = token({ repos: [], repo_count: 0 });
  assert.equal(reposText(none), "GitHub lists no repository for this token.");
  assert.equal(reposLine(none), "");
  // GitHub did not give the list, or there is no token.
  for (const g of [token({ repos_known: false }), null, undefined]) {
    assert.equal(reposText(g), "");
    assert.equal(reposLine(g), "");
    assert.equal(endText(g), "");
  }
  assert.match(endText(token({ ends: "2027-03-27T12:00:00Z" })), /^The token ends on .*2027.*\.$/);
});
