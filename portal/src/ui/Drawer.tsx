import { type ReactNode, useEffect, useId, useRef, useState } from "react";
import { Icon } from "./Icon.tsx";

interface DrawerProps {
  open: boolean;
  title: string;
  onClose: () => void;
  children: ReactNode;
}
/**
 * Drawer is a form that comes from the side, over the page. The page behind it cannot be
 * used. Its content goes away with it, so a typed secret does too.
 */
export function Drawer({ open, title, onClose, children }: DrawerProps) {
  const box = useRef<HTMLDialogElement>(null);
  const id = useId();
  const [there, setThere] = useState(open);
  const outside = useRef(false); // the person pressed next to the form
  if (open && !there) setThere(true);
  useEffect(() => {
    const e = box.current;
    if (!e || open === e.open) return;
    if (!open) {
      // The browser gives the focus back to the button that opened the form. An action of
      // the form that took the focus away (its button is off) gives it a new place (act).
      const lost = document.activeElement === document.body;
      e.close();
      if (lost && document.activeElement instanceof HTMLElement) document.activeElement.blur();
      return;
    }
    e.showModal();
    // The browser gives the focus to the button Close. The person came for the form.
    e.querySelector<HTMLElement>(".in :is(input, textarea, select, button, a)")?.focus();
  }, [open]);
  useEffect(() => {
    if (open) return;
    const timer = window.setTimeout(() => setThere(false), 250); // after the way out
    return () => window.clearTimeout(timer);
  }, [open]);
  return (
    // biome-ignore lint/a11y/useKeyWithClickEvents: the key Escape closes a dialog
    <dialog
      ref={box}
      className="drawer"
      aria-labelledby={id}
      onClose={onClose}
      onPointerDown={(ev) => {
        outside.current = ev.target === ev.currentTarget;
      }}
      // A selection of text can end next to the form. That is no click outside.
      onClick={(ev) => outside.current && ev.target === ev.currentTarget && ev.currentTarget.close()}
    >
      {there && (
        <div className="inner">
          <div className="top">
            <h2 id={id}>{title}</h2>
            <button type="button" className="x" aria-label="Close" onClick={() => box.current?.close()}>
              <Icon name="close" />
            </button>
          </div>
          <div className="in">{children}</div>
        </div>
      )}
    </dialog>
  );
}
