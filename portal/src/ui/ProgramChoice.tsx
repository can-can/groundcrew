import { programName } from "../lib/format.ts";

interface ProgramChoiceProps {
  id: string;
  of: string[];
  value: string;
  onValue: (p: string) => void;
}
/** ProgramChoice is a list with the programs that the person can use. */
export const ProgramChoice = ({ id, of, value, onValue }: ProgramChoiceProps) => (
  <select id={id} aria-label="Program" value={value} onChange={(ev) => onValue(ev.target.value)}>
    {of.map((p) => (
      <option key={p} value={p}>
        {programName(p)}
      </option>
    ))}
  </select>
);
