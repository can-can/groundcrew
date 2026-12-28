import type { ChangeEvent, InputHTMLAttributes, ReactNode, TextareaHTMLAttributes } from "react";
import { Fault } from "./basics.tsx";

// typed marks a field with a text of the person: a new version of the portal does not
// reload the page then (app/version.ts).
function heard(onText: (text: string) => void) {
  return (ev: ChangeEvent<HTMLInputElement | HTMLTextAreaElement>) => {
    ev.target.dataset.typed = "";
    onText(ev.target.value);
  };
}

type Common = { onText: (text: string) => void };
type FieldProps = Common & Omit<InputHTMLAttributes<HTMLInputElement>, "onChange">;
type AreaProps = Common & Omit<TextareaHTMLAttributes<HTMLTextAreaElement>, "onChange">;

export const Field = ({ onText, className = "field", autoComplete = "off", ...more }: FieldProps) => (
  <input className={className} autoComplete={autoComplete} onChange={heard(onText)} {...more} />
);
export const Area = ({ onText, className = "field", ...more }: AreaProps) => (
  <textarea className={className} autoComplete="off" onChange={heard(onText)} {...more} />
);

interface FieldBoxProps extends FieldProps {
  id: string;
  label: ReactNode;
  help?: string;
  error?: string;
}
/** FieldBox is a field with its label, its error and its help. */
export const FieldBox = ({ id, label, help, error, ...more }: FieldBoxProps) => (
  <div>
    <label htmlFor={id}>{label}</label>
    <Field
      id={id}
      spellCheck={false}
      aria-invalid={error ? true : undefined}
      aria-describedby={[help && `${id}-help`, error && `${id}-error`].filter(Boolean).join(" ") || undefined}
      {...more}
    />
    {error && <Fault id={`${id}-error`}>{error}</Fault>}
    {help && (
      <p className="sub" id={`${id}-help`}>
        {help}
      </p>
    )}
  </div>
);
