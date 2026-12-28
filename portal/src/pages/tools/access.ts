import { call, enc, post, statusOf } from "../../api/client.ts";
import { client, reload } from "../../api/query.ts";
import type { Access, ConnectorDetail, ConnectorSummary } from "../../api/types.ts";
import { clearError, fault } from "../../lib/actions.ts";
import { say } from "../../lib/message.ts";

type List = { total: number; items: ConnectorSummary[] };
type Change = (a: Access) => Access;

/** show puts the new value in all data of the page before the broker has it. */
function show(service: string, access: Access) {
  // The answer to a read that runs now can have the old list.
  void client.cancelQueries({ queryKey: ["connector", service] });
  void client.cancelQueries({ queryKey: ["connectors"] });
  client.setQueryData<ConnectorDetail>(["connector", service], (d) => d && { ...d, access });
  client.setQueriesData<List>(
    { queryKey: ["connectors"] },
    (l) => l && { ...l, items: l.items.map((r) => (r.service === service ? { ...r, access } : r)) },
  );
}

export const accessID = (service: string) => `do:access:${service}`;
const last = new Map<string, Promise<void>>();
const known = new Map<string, Access>(); // the list in the broker, while changes are on their way

/**
 * save sends a change with the list that it changes. The broker refuses it when the list
 * changed in a different window. Then the change goes onto the new list: an old window
 * must not give an access back.
 */
async function save(service: string, shown: Access, change: Change) {
  const at = `api/connectors/${enc(service)}`;
  const send = async (was: Access) => {
    const next = change(was);
    await post(`${at}/access`, { ...next, was });
    known.set(service, next);
  };
  try {
    await send(known.get(service) || shown);
  } catch (e) {
    if (statusOf(e) !== 409) throw e;
    await send((await call<ConnectorDetail>(at)).access);
    say("The list changed in a different window. Your change is on the new list.");
  }
}

/**
 * setAccess changes who can use a service. shown is the list on the page. The person can
 * select the next agent at once: the requests go one after the other.
 */
export function setAccess(service: string, shown: Access, change: Change) {
  const id = accessID(service);
  show(service, change(shown));
  clearError(id);
  const mine: Promise<void> = (last.get(service) || Promise.resolve())
    .then(() => save(service, shown, change))
    .catch((e) => fault(id, e))
    .then(async () => {
      if (last.get(service) !== mine) return; // the last request has the last word
      last.delete(service);
      known.delete(service);
      await Promise.all([reload("connector", service), reload("connectors")]);
    });
  last.set(service, mine);
  return mine;
}
