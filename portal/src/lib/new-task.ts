import { createStore } from "./store.ts";

/** What the person wrote in the form for a new task. */
export const noTask = { text: "", program: "", repo: "", ref: "" };

/** The form for a new task. What is in it stays when the person closes the form, and a page can propose a task. */
export const newTask = createStore({ open: false, ...noTask });
export const openNewTask = () => newTask.set((n) => ({ ...n, open: true }));
export const closeNewTask = () => newTask.set((n) => (n.open ? { ...n, open: false } : n));
/** hasNewTask tells if the form has a text that a new read of the page would lose, also when it is closed. */
export const hasNewTask = () => {
  const { text, repo, ref } = newTask.get();
  return !!`${text}${repo}${ref}`.trim();
};
