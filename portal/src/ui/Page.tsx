import type { ReactNode } from "react";
import { openNewTask } from "../lib/new-task.ts";
import { Icon } from "./Icon.tsx";

/** PageHead is the name of a page, with its buttons at the end. */
export const PageHead = ({ title, sub, children }: { title: ReactNode; sub?: ReactNode; children?: ReactNode }) => (
  <div className="hd">
    <h1>{title}</h1>
    {children}
    {sub && <p className="sub">{sub}</p>}
  </div>
);
/** BackLink goes to the page with the list. */
export const BackLink = ({ to, id, children }: { to: string; id?: string; children: ReactNode }) => (
  <a className="btn lite backlink" href={to} id={id}>
    <Icon name="back" />
    {children}
  </a>
);
/** NewTaskButton is in the head of a page on a phone. A large window has the button in the navigation. */
export const NewTaskButton = () => (
  <button type="button" className="new-task phone-only" onClick={openNewTask}>
    <Icon name="plus" />
    New task
  </button>
);

/** Seg shows the parts of a page: links in one box. */
export const Seg = ({
  label,
  now,
  of,
}: {
  label: string;
  now: string;
  of: [id: string, href: string, name: string][];
}) => (
  <nav className="seg" aria-label={label}>
    {of.map(([id, to, name]) => (
      <a key={id} href={to} aria-current={id === now ? "page" : undefined}>
        {name}
      </a>
    ))}
  </nav>
);
