import assert from "node:assert/strict";
import { test } from "node:test";
import { inFolder } from "./command.ts";

test("only a command with no path names the folder", () => {
  assert.equal(inFolder("sh scripts/groundcrew unlock --setup"), ", in the Groundcrew folder");
  assert.equal(inFolder("sh ~/groundcrew/scripts/groundcrew unlock --setup"), "");
  assert.equal(inFolder("groundcrew unlock --setup"), "");
});
