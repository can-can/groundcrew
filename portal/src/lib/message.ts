import { createStore } from "./store.ts";

// The message at the bottom of the window. It goes away by itself.
export const message = createStore("");
let timer = 0;
export function say(text: string) {
  message.set(text);
  window.clearTimeout(timer);
  timer = window.setTimeout(() => message.set(""), 6000);
}
