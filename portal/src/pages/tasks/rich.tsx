import type { ReactNode } from "react";
import { OutLink } from "../../ui/basics.tsx";

const marks =
  /^```[^\n]*\n([\s\S]*?)^```[^\S\n]*(?:\n|$)|^#{1,6} (.+)$|`([^`\n]+)`|\*\*([^*\n]+)\*\*|\[([^\]\n]+)\]\((https?:\/\/[^\s)]+)\)|(https?:\/\/[\w\-.~:/?#@!$&*+,;=%]*[\w\-~/#=&%])/gm;

/** Rich shows a text with its simple Markdown marks as elements. All other characters stay text. */
export function Rich({ text }: { text: string }) {
  const out: ReactNode[] = [];
  let at = 0;
  for (const m of text.matchAll(marks)) {
    if (m.index > at) out.push(text.slice(at, m.index));
    at = m.index + m[0].length;
    const [, block, head, code, strong, name, href, url] = m;
    const key = m.index;
    if (block !== undefined) out.push(<pre key={key}>{block.replace(/\n$/, "")}</pre>);
    else if (head || strong) out.push(<b key={key}>{head || strong}</b>);
    else if (code) out.push(<code key={key}>{code}</code>);
    else
      out.push(
        <OutLink key={key} href={href || url}>
          {name || url}
        </OutLink>,
      );
  }
  out.push(text.slice(at));
  return out;
}
