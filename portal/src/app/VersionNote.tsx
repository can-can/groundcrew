import { newVersion } from "../api/client.ts";
import { hasNewTask, newTask } from "../lib/new-task.ts";
import { useStore } from "../lib/store.ts";
import { browser } from "./version.ts";

/** VersionNote is there when the page did not load again by itself, because it has a text of the person. */
export function VersionNote() {
  useStore(newTask);
  if (!useStore(newVersion)) return null;
  return (
    <div className="nowbar bad" role="alert">
      <p className="nowtext">
        Groundcrew has a new version. {hasNewTask() && "Copy the text of your new task first. "}Reload the page.
      </p>
      <button type="button" id="reload-version" className="main" onClick={() => browser.reload()}>
        Reload
      </button>
    </div>
  );
}
