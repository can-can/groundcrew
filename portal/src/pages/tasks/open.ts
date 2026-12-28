import type { MouseEvent } from "react";
import { painted } from "../../lib/actions.ts";
import { still } from "../now/field.ts";

/**
 * openTask goes to the page of a task: the sign of its stand becomes the head of the page,
 * and the plane goes with it. A browser that cannot do that, and a click for a new window,
 * use the link as it is.
 */
export function openTask(ev: MouseEvent, to: string, sign: HTMLElement | null, plane: Element | null | undefined) {
  if (ev.defaultPrevented || ev.button || ev.metaKey || ev.ctrlKey || ev.shiftKey || ev.altKey) return;
  if (still() || !document.startViewTransition || !sign) return;
  ev.preventDefault();
  sign.style.setProperty("view-transition-name", "task-head"); // the names are in styles/tasks.css
  if (plane instanceof SVGElement) plane.style.setProperty("view-transition-name", "task-plane");
  document.startViewTransition(async () => {
    const heard = new Promise((done) => window.addEventListener("hashchange", done, { once: true }));
    window.location.hash = to;
    await heard;
    await painted();
  });
}
