// Texts of times, sizes and names. A time comes from the broker (its clock), so
// "now" is the time in the state, not the clock of this browser.

export const day = (t: string) => new Date(t).toLocaleDateString([], { month: "short", day: "numeric" });
export const date = (t: string) =>
  new Date(t).toLocaleDateString([], { year: "numeric", month: "short", day: "numeric" });
export const clock = (t: string) =>
  new Date(t).toLocaleTimeString([], { hour: "2-digit", minute: "2-digit", hour12: false });
export const clockSeconds = (t: string) =>
  new Date(t).toLocaleTimeString([], { hour: "2-digit", minute: "2-digit", second: "2-digit", hour12: false });

/** isFar tells if a time needs its day: 20 hours from now it can be the same hour of a different day. */
export const isFar = (t: string, now: string) => Math.abs(+new Date(t) - +new Date(now)) >= 20 * 3600e3;
export const moment = (t: string, now: string) => `${isFar(t, now) ? `${day(t)}, ` : ""}${clock(t)}`;

/** noTime tells if the broker has no time here: Go gives its zero time. */
export const noTime = (t: string | null | undefined): t is null | undefined => !t || t.startsWith("0001");

export function span(from: string, to: string): string {
  const m = Math.max(0, Math.floor((+new Date(to) - +new Date(from)) / 60000));
  if (m < 1) return "less than 1 min";
  if (m < 60) return `${m} min`;
  if (m < 48 * 60) return `${Math.floor(m / 60)} h${m % 60 ? ` ${m % 60} min` : ""}`;
  return `${Math.floor(m / 1440)} days`;
}
export const ago = (t: string, now: string) => `${span(t, now)} ago`;

export const seconds = (n: number) => (n < 60 ? `${n} s` : `${Math.floor(n / 60)} min ${n % 60} s`);
export const took = (from: string, to: string) =>
  seconds(Math.max(0, Math.round((+new Date(to) - +new Date(from)) / 1000)));

export const size = (n: number) =>
  n >= 1e9
    ? `${(n / 1e9).toFixed(1)} GB`
    : n >= 1e6
      ? `${(n / 1e6).toFixed(1)} MB`
      : `${Math.max(1, Math.round(n / 1e3))} kB`;

export const cap = (t: string) => t.charAt(0).toUpperCase() + t.slice(1);
/** sentence gives a text of the broker as one sentence. */
export const sentence = (t: string) => `${cap(t.trim()).replace(/\.$/, "")}.`;
export const count = (n: number, one: string, many: string) => `${n} ${n === 1 ? one : many}`;

/** short gives the first part of a text as one line. */
export function short(text: string): string {
  const chars = [...text.replace(/\s+/g, " ")];
  return chars.slice(0, 80).join("") + (chars.length > 80 ? "…" : "");
}

export const programs: Record<string, string> = {
  claude: "Claude",
  codex: "Codex",
  agy: "Antigravity",
  antigravity: "Antigravity",
  grok: "Grok",
};
/** programLabel is the name of the account; programName is the name of the program that a person starts. */
export const programLabel = (p: string) => programs[p] || p;
export const programName = (p: string) => (p === "claude" ? "Claude Code" : programLabel(p));

export const kinds: Record<string, string> = {
  chat: "Chat",
  autopilot: "Autopilot",
  task: "Task",
  issue: "Issue",
  build: "Build",
  mac_check: "Check job",
};

const artifactKinds: Record<string, string> = {
  page: "Page",
  docs: "Document",
  slides: "Slides",
  sheets: "Spreadsheet",
  whiteboard: "Whiteboard",
  design: "Design",
  "design-system": "Design system",
  data: "Dashboard",
  motion: "Motion",
};
export const artifactKind = (type: string) => artifactKinds[type] || type;

/** forOS changes a text about a Mac for a computer with the system os ("linux", or none for a Mac). */
export const forOS = (os: string | undefined, text: string) =>
  os !== "linux"
    ? text
    : text
        .replace(/macOS/g, "Linux")
        .replace(/\bthe build VM\b/g, "the Linux machine")
        .replace(/\bMac(s?)\b/g, "Linux machine$1");

/** webAddress gives raw as an address when a link can use it. A text from outside can be "javascript:…". */
export function webAddress(raw: string | undefined): URL | null {
  if (!raw) return null;
  try {
    const u = new URL(raw);
    return u.protocol === "http:" || u.protocol === "https:" ? u : null;
  } catch {
    return null;
  }
}
