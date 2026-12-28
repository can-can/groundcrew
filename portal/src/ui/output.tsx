import { Component, createRef, type ReactNode, type Ref, useState } from "react";
import { say } from "../lib/message.ts";

export interface LogLine {
  n: number | string;
  text: string;
}

interface ScrollTextProps {
  as?: "pre" | "p";
  className: string;
  id: string;
  label: string;
  box?: Ref<HTMLPreElement & HTMLParagraphElement>;
  children: ReactNode;
}
/** ScrollText is a long text in a box. A person with a keyboard can scroll it. */
export const ScrollText = ({ as: Box = "pre", className, id, label, box, children }: ScrollTextProps) => (
  <Box
    className={className}
    id={id}
    ref={box}
    // A person with a keyboard scrolls the text.
    tabIndex={0}
    role="region"
    aria-label={label}
  >
    {children}
  </Box>
);

/**
 * RunLog shows output lines. It follows the output while its end is in view. Each line is
 * its own element: a new line does not change the others, so a selected text stays. The
 * position is read before each change: the scroll event of the person can come later.
 */
export class RunLog extends Component<{ id: string; label: string; lines: LogLine[] }> {
  box = createRef<HTMLPreElement & HTMLParagraphElement>();
  toEnd() {
    const e = this.box.current;
    if (e) e.scrollTop = e.scrollHeight;
  }
  componentDidMount() {
    this.toEnd();
  }
  getSnapshotBeforeUpdate(): boolean {
    const e = this.box.current;
    return !!e && e.scrollTop + e.clientHeight >= e.scrollHeight - 4;
  }
  componentDidUpdate(_props: unknown, _state: unknown, atEnd: boolean) {
    if (atEnd) this.toEnd();
  }
  render() {
    const { id, label, lines } = this.props;
    return (
      <ScrollText className="runlog" id={id} label={label} box={this.box}>
        {lines.map((l, i) => (
          <span key={l.n}>
            {i > 0 && "\n"}
            {l.text}
          </span>
        ))}
      </ScrollText>
    );
  }
}

/** numbered gives each text its place as its number. */
export const numbered = (texts: string[]): LogLine[] => texts.map((text, n) => ({ n, text }));

/** CommandBox gives a command with the button Copy. id is the ID of the button. what is the word for the text. */
export function CommandBox({ id, command, what = "command" }: { id: string; command: string; what?: string }) {
  const [failed, setFailed] = useState(false);
  const copy = async () => {
    setFailed(false);
    try {
      await navigator.clipboard.writeText(command);
      say(`The ${what} is copied.`);
    } catch {
      // A page with no HTTPS at a different name than localhost has no clipboard.
      setFailed(true);
      say(`Copy the ${what} by hand.`);
    }
  };
  return (
    <>
      <div className="cmd">
        <code>{command}</code>
        <button type="button" id={id} onClick={copy}>
          Copy
        </button>
      </div>
      {failed && <p className="error">Copy the {what} by hand.</p>}
    </>
  );
}
