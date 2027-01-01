import { call, enc, post, statusOf } from "../../api/client.ts";
import { client, reload } from "../../api/query.ts";
import type { Access, CodeAccount, CodeAccounts, ConnectorDetail, ConnectorSummary } from "../../api/types.ts";
import { clearError, fault } from "../../lib/actions.ts";
import { say } from "../../lib/message.ts";

type List = { total: number; items: ConnectorSummary[] };
export type Change = (a: Access) => Access;

/** Shared is a thing with a list of its agents: a service, or a code account. */
export interface Shared {
  id: string;
  name: string;
  access: Access;
  /** "All agents" has the own agents too. Without it, the person selects each own agent. */
  ownToo?: boolean;
  /** The address of the broker that changes the list. */
  path: string;
  /** Puts the new list in all data of the page before the broker has it. */
  show: (a: Access) => void;
  /** Reads the list that the broker has. */
  read: () => Promise<Access>;
  reload: () => Promise<unknown>;
}

/** ofService gives the list of a service. */
export function ofService(r: Pick<ConnectorSummary, "service" | "name" | "access">): Shared {
  const { service, name, access } = r;
  const at = `api/connectors/${enc(service)}`;
  return {
    id: service,
    name,
    access,
    path: `${at}/access`,
    show: (a) => {
      // The answer to a read that runs now can have the old list.
      void client.cancelQueries({ queryKey: ["connector", service] });
      void client.cancelQueries({ queryKey: ["connectors"] });
      client.setQueryData<ConnectorDetail>(["connector", service], (d) => d && { ...d, access: a });
      client.setQueriesData<List>(
        { queryKey: ["connectors"] },
        (l) => l && { ...l, items: l.items.map((x) => (x.service === service ? { ...x, access: a } : x)) },
      );
    },
    read: async () => (await call<ConnectorDetail>(at)).access,
    reload: () => Promise.all([reload("connector", service), reload("connectors")]),
  };
}
/** ofAccount gives the list of a code account. */
export function ofAccount({ id, owner, access }: CodeAccount): Shared {
  const key = ["code-accounts"];
  return {
    id: `code:${id}`,
    name: owner || "this account",
    access,
    ownToo: true,
    path: `api/code-accounts/${enc(id)}/access`,
    show: (a) => {
      void client.cancelQueries({ queryKey: key });
      client.setQueryData<CodeAccounts>(
        key,
        (d) => d && { ...d, accounts: d.accounts.map((x) => (x.id === id ? { ...x, access: a } : x)) },
      );
    },
    read: async () => {
      const a = (await call<CodeAccounts>("api/code-accounts")).accounts.find((x) => x.id === id);
      if (!a) throw new Error("This account is not here now.");
      return a.access;
    },
    reload: () => reload("code-accounts"),
  };
}

export const accessID = (id: string) => `do:access:${id}`;
const last = new Map<string, Promise<void>>();
const known = new Map<string, Access>(); // the list in the broker, while changes are on their way

/**
 * save sends a change with the list that it changes. The broker refuses it when the list
 * changed in a different window. Then the change goes onto the new list: an old window
 * must not give an access back.
 */
async function save(of: Shared, change: Change) {
  const send = async (was: Access) => {
    const next = change(was);
    await post(of.path, { ...next, was });
    known.set(of.id, next);
  };
  try {
    await send(known.get(of.id) || of.access);
  } catch (e) {
    if (statusOf(e) !== 409) throw e;
    await send(await of.read());
    say("The list changed in a different window. Your change is on the new list.");
  }
}

/**
 * setAccess changes who can use a service or a code account. The person can
 * select the next agent at once: the requests go one after the other.
 */
export function setAccess(of: Shared, change: Change) {
  const id = accessID(of.id);
  of.show(change(of.access));
  clearError(id);
  const mine: Promise<void> = (last.get(of.id) || Promise.resolve())
    .then(() => save(of, change))
    .catch((e) => fault(id, e))
    .then(async () => {
      if (last.get(of.id) !== mine) return; // the last request has the last word
      last.delete(of.id);
      known.delete(of.id);
      await of.reload();
    });
  last.set(of.id, mine);
  return mine;
}
