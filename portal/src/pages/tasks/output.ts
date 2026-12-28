import type { OutputLine } from "../../api/queries.ts";
import { count } from "../../lib/format.ts";

/** outputLines puts a note at each place where lines are lost. */
export function outputLines(rows: OutputLine[]): { n: number | string; text: string }[] {
  const out: { n: number | string; text: string }[] = [];
  let before = 0;
  for (const { n, text } of rows) {
    if (n > before + 1)
      out.push({ n: `to-${n}`, text: `[... ${count(n - before - 1, "line is", "lines are")} not shown ...]` });
    out.push({ n, text });
    before = n;
  }
  return out;
}

/** pullRequest gives the last pull request in the output. The address is made from the parts that have the correct form. */
export function pullRequest(rows: OutputLine[]): { href: string; number: string } | null {
  const form =
    /https:\/\/github\.com\/([A-Za-z0-9][A-Za-z0-9_.-]{0,99})\/([A-Za-z0-9_.-]{1,100})\/pull\/([1-9][0-9]{0,9})(?!\w)/g;
  const found = rows.flatMap((r) => [...r.text.matchAll(form)]).filter((m) => !`${m[1]}/${m[2]}`.includes(".."));
  const last = found.at(-1);
  return last ? { href: `https://github.com/${last[1]}/${last[2]}/pull/${last[3]}`, number: last[3] } : null;
}
