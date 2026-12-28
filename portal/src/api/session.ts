import { createStore } from "../lib/store.ts";

// session tells what the window shows. start: not known yet. in: the pages. out: the
// sign-in form. error: the text below its field.
export const session = createStore<{ status: "start" | "in" | "out"; error: string }>({ status: "start", error: "" });
export const signedIn = () => session.set({ status: "in", error: "" });
