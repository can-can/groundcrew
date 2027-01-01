import { useSyncExternalStore } from "react";

// The address of a page of the portal is its hash: #tasks, #tasks/<task>,
// #tools/<service>. Agents, artifacts and the command groundcrew give these
// addresses to people, so an old address continues to work (see olds).

/** The places of the navigation: the page that each one opens, its name, and its name on a phone. */
export const places = [
  ["now", "Now", "Now"],
  ["tasks", "Tasks", "Tasks"],
  ["tools", "Tools", "Tools"],
  ["machines", "Machines", "Machines"],
  ["access", "Sign-ins and keys", "Keys"],
  ["settings", "Settings", "Settings"],
] as const;
export type PlaceID = (typeof places)[number][0];

/** The place of each page. */
const pages = {
  now: "now",
  tasks: "tasks",
  artifacts: "tasks",
  tools: "tools",
  services: "tools",
  agents: "tools",
  calls: "tools",
  connect: "tools",
  machines: "machines",
  access: "access",
  settings: "settings",
} as const satisfies Record<string, PlaceID>;
export type PageID = keyof typeof pages;
export const placeOf = (page: PageID): PlaceID => pages[page];
export const isPage = (id: string): id is PageID => Object.hasOwn(pages, id);

/** The addresses of the portal before its new design, and what they open now. */
const olds: Record<string, string[]> = {
  runs: ["tasks"],
  start: ["now", "new"],
  setup: ["settings", "setup"],
  signins: ["access"],
  keys: ["access"],
  connectors: ["tools"],
  macs: ["machines"],
};

const enc = encodeURIComponent;
/** href gives the address of a page. The parts can have any character. */
export const href = (...parts: string[]) => `#${parts.map(enc).join("/")}`;

// A hash with a bad escape (for example "%E0") gives the text as it is.
function decoded(t: string): string {
  try {
    return decodeURIComponent(t);
  } catch {
    return t;
  }
}
/** routeParts gives the parts of a hash. An old address gives the parts of the new one. */
export function routeParts(hash: string): string[] {
  const [first, ...more] = hash.slice(1).split("/").map(decoded);
  return [...(Object.hasOwn(olds, first) ? olds[first] : [first]), ...more];
}

const subscribe = (heard: () => void) => {
  window.addEventListener("hashchange", heard);
  return () => window.removeEventListener("hashchange", heard);
};
/** useHash gives the hash of the address bar as it is. */
export const useHash = () => useSyncExternalStore(subscribe, () => window.location.hash);

/** replaceHash changes the address with no new entry in the history. */
export function replaceHash(hash: string) {
  window.history.replaceState(null, "", hash);
  window.dispatchEvent(new HashChangeEvent("hashchange"));
}
