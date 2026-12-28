import { enc, post } from "../../api/client.ts";
import { reload } from "../../api/query.ts";
import type { ConnectorDetail, ConnectorField } from "../../api/types.ts";
import { act } from "../../lib/actions.ts";
import { href } from "../../lib/route.ts";

// The actions for one service. The page of the service and the onboarding use them.

const path = (service: string, end: string) => `api/connectors/${enc(service)}/${end}`;
const nameOf = (f: ConnectorField) => f.label || f.key;

/** needed gives an error for the first field with no value that the service needs. */
function needed(fields: ConnectorField[], values: Record<string, string>, saved = false) {
  const f = fields.find((x) => x.required && !values[x.key]?.trim() && !(x.secret && saved));
  if (f) throw new Error(`the field “${nameOf(f)}” is necessary`);
}
const filled = (fields: ConnectorField[], values: Record<string, string>) =>
  Object.fromEntries(fields.map((f) => [f.key, values[f.key]?.trim()]).filter(([, v]) => v));

interface How {
  done: string;
  /** Runs after a good answer: the form forgets its secrets. */
  clear?: () => void;
}
const send = (id: string, d: ConnectorDetail, f: () => Promise<unknown>, { done, clear }: How) =>
  act(id, async () => f(), {
    done,
    after: () => {
      clear?.();
      return reload("connector", d.service);
    },
    // A key can be saved and not good: then the page shows the fault of the service.
    failed: () => reload("connector", d.service),
  });

export const connectKey = (id: string, d: ConnectorDetail, key: string, clear: () => void) =>
  send(id, d, () => post(path(d.service, "key"), { api_key: key.trim() }), { done: `${d.name} is connected.`, clear });

export const connectAccount = (
  id: string,
  d: ConnectorDetail,
  fields: ConnectorField[],
  values: Record<string, string>,
  clear: () => void,
) =>
  send(
    id,
    d,
    () => {
      needed(fields, values);
      return post(path(d.service, "credential"), { values: filled(fields, values) });
    },
    { done: `${d.name} is connected.`, clear },
  );

/** saveApp keeps the OAuth app of the person. A secret with no text stays as it was. */
export const saveApp = (
  id: string,
  d: ConnectorDetail,
  app: { client_id: string; client_secret: string; more: Record<string, string> },
  clear: () => void,
) =>
  send(
    id,
    d,
    () => {
      const fields = d.oauth?.fields || [];
      needed(fields, app.more, d.oauth?.configured);
      const extra = filled(
        fields.filter((f) => !f.secret),
        app.more,
      );
      const secret_extra = filled(
        fields.filter((f) => f.secret),
        app.more,
      );
      return post(path(d.service, "oauth-app"), {
        client_id: app.client_id.trim(),
        client_secret: app.client_secret.trim(),
        ...(Object.keys(extra).length && { extra }),
        ...(Object.keys(secret_extra).length && { secret_extra }),
      });
    },
    { done: "The OAuth app is saved.", clear },
  );

/** signInAt goes to the sign-in page of the service. It sends the browser back to the portal: to the page of the service, or to the onboarding. */
export const signInAt = (id: string, d: ConnectorDetail, from?: "onboarding") =>
  act(id, () => post<{ url?: string } | null>(path(d.service, "connect"), from && { from }), {
    after: (r) => {
      if (!r?.url) throw new Error("the connector gave no sign-in address");
      window.location.assign(r.url);
    },
  });

export const setLevel = (id: string, d: ConnectorDetail, level: string, clear?: () => void) =>
  send(id, d, () => post(path(d.service, "level"), { level }), { done: "Saved.", clear });
export const disconnect = (id: string, d: ConnectorDetail) =>
  send(id, d, () => post(path(d.service, "disconnect")), { done: `${d.name} is disconnected.` });

/** readTools reads the tools of an MCP server again. */
export const readTools = (id: string, d: ConnectorDetail) =>
  send(id, d, () => post(path(d.service, "sync")), { done: "The tools are read." });
/** deleteServer takes an MCP server away, with its key and its list of agents. */
export const deleteServer = (id: string, d: ConnectorDetail) =>
  act(id, () => post(path(d.service, "delete")), {
    done: `${d.name} is deleted.`,
    focus: () => document.getElementById(id),
    after: () => {
      window.location.hash = href("tools");
    },
  });
