import { type ReactNode, useState } from "react";

export type TagKind = "run" | "wait" | "bad" | "idle" | "";

/** Tag is a short state word. */
export const Tag = ({ kind = "", children }: { kind?: TagKind; children: ReactNode }) => (
  <div>
    <span className={`tag ${kind}`}>{children}</span>
  </div>
);

interface SectionProps {
  title: string;
  sub?: ReactNode;
  /** What is at the end of the head. */
  end?: ReactNode;
  className?: string;
  children?: ReactNode;
}
export const Section = ({ title, sub, end, className, children }: SectionProps) => (
  <section className={className}>
    <div className="head">
      <h2>{title}</h2>
      <span className="sub">{sub}</span>
      {end}
    </div>
    {children}
  </section>
);

/** Lines gives one line for each text that is there. */
export const Lines = ({ of }: { of: ReactNode[] }) =>
  // biome-ignore lint/suspicious/noArrayIndexKey: the lines have no other name, and they do not move
  of.filter(Boolean).map((x, i) => <div key={i}>{x}</div>);

/** Fault is the text of an error. A screen reader says it when it comes. */
export const Fault = ({
  id,
  className = "error",
  children,
}: {
  id?: string;
  className?: string;
  children: ReactNode;
}) => (
  <p className={className} role="alert" id={id}>
    {children}
  </p>
);
export const Empty = ({ children }: { children: ReactNode }) => <p className="empty">{children}</p>;

/** ShortRow is a row with a name, a text and one tag. */
export const ShortRow = ({
  name,
  sub,
  className = "",
  children,
}: {
  name: ReactNode;
  sub: ReactNode;
  className?: string;
  children?: ReactNode;
}) => (
  <div className={`row ${className}`.trim()}>
    <div>
      <div className="name">{name}</div>
      <div className="sub">{sub}</div>
    </div>
    {children}
  </div>
);

/** OutLink opens a page of a different site in a new tab. */
export const OutLink = ({
  href,
  className,
  id,
  children,
}: {
  href: string;
  className?: string;
  id?: string;
  children: ReactNode;
}) => (
  <a href={href} target="_blank" rel="noopener noreferrer" className={className} id={id}>
    {children}
  </a>
);

/** LongList is a list that is closed at first. */
export function LongList({ id, summary, children }: { id: string; summary: string; children: ReactNode }) {
  const [open, setOpen] = useState(false);
  return (
    <details className="sub" open={open} onToggle={(ev) => setOpen(ev.currentTarget.open)}>
      <summary id={id}>{summary}</summary>
      {children}
    </details>
  );
}
