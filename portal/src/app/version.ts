import { newVersion } from "../api/client.ts";
import { hasNewTask } from "../lib/new-task.ts";

/** browser.reload is what the portal does for a new version. The browser checks replace it. */
export const browser = { reload: () => window.location.reload() };

/** hasTypedText tells if the page has a text that the person typed: a reload would lose it. */
function hasTypedText(): boolean {
  if (hasNewTask()) return true;
  const fields = document.querySelectorAll<HTMLInputElement | HTMLTextAreaElement>(
    "#page input, #page textarea, #onboarding input, #onboarding textarea, dialog input, dialog textarea",
  );
  return [...fields].some((e) => e.type !== "checkbox" && e.dataset.typed !== undefined && e.value.trim() !== "");
}

let first = "";
/** seeVersion hears the version of the broker in each answer. */
export function seeVersion(version: string) {
  if (!version) return;
  first = first || version;
  if (version === first) return;
  newVersion.set(true);
  if (!hasTypedText()) browser.reload();
}
