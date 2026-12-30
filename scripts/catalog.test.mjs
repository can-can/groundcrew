import test from "node:test";
import assert from "node:assert/strict";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { execFileSync } from "node:child_process";
import { readFileSync, readdirSync, mkdtempSync, writeFileSync, rmSync } from "node:fs";
import { select, manifestVersion, installerPin } from "./catalog.mjs";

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

test("each architecture tests the selected release in the installer", t => {
  const dir = mkdtempSync(join(tmpdir(), "pins-"));
  t.after(() => rmSync(dir, {recursive:true, force:true}));
  const file = join(dir, "pins");
  for (const arch of ["amd64", "arm64"]) {
    const line = "program codex " + arch + " 9.9.9 123 " + "b".repeat(128);
    const pin = installerPin(line, arch);
    writeFileSync(file, pin + "\n");
    const rows = execFileSync("sh", ["scripts/programs.sh", "--rows", arch], {
      encoding: "utf8",
      env: {...process.env, GC_PROGRAMS: file}
    });
    assert.ok(rows.split("\n").includes(pin));
    assert.throws(() => installerPin(line, "other"));
  }
});

test("the same base image uses one digest in all builds", () => {
  const seen = new Map();
  for (const dir of [".", "adapters/multica"]) {
    for (const file of readdirSync(dir).filter(f => f.endsWith("Dockerfile"))) {
      const text = readFileSync(dir + "/" + file, "utf8");
      for (const [,image] of text.matchAll(/^FROM (?:--platform=\S+ )?(\S+)/gm)) {
        if (["public", "multica", "scratch"].includes(image)) continue;
        const [tag, digest] = image.split("@");
        assert.match(tag, /:.+$/);
        assert.match(digest, /^sha256:[a-f0-9]{64}$/);
        if (seen.has(tag)) assert.equal(digest, seen.get(tag), tag);
        seen.set(tag, digest);
      }
    }
  }
  assert.ok(seen.size > 0);
});
