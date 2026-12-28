import { reload } from "../../api/query.ts";
import { act } from "../../lib/actions.ts";
import { ActButton } from "../../ui/actions.tsx";

export const readSettings = () => Promise.all([reload("settings"), reload("skills")]);
/** ReadAgain reads the settings of the broker again. */
export const ReadAgain = ({ children }: { children: string }) => (
  <ActButton id="do:versions" onClick={() => void act("do:versions", readSettings, { after: () => {} })}>
    {children}
  </ActButton>
);
