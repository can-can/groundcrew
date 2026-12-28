import type { ConnectorSummary } from "../../api/types.ts";
import { letterOf, serviceLook } from "../../lib/services.ts";

interface Props {
  of: Pick<ConnectorSummary, "service" | "name">;
  small?: boolean;
  /** The name is not next to it: a screen reader and a pointer get it from here. */
  alone?: boolean;
}
/** ServiceLogo is the first letter of a service on its colour. */
export const ServiceLogo = ({ of: r, small, alone }: Props) => (
  <span
    className={small ? "logo small" : "logo"}
    style={{ background: serviceLook(r.service, r.name).colour }}
    title={alone ? r.name : undefined}
  >
    <span aria-hidden="true">{letterOf(r.name)}</span>
    {alone && <span className="heard">{r.name}</span>}
  </span>
);
