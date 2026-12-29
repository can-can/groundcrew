import { type FormEvent, useEffect, useRef, useState } from "react";
import { ApiError, enc, post } from "../../api/client.ts";
import { useConnector } from "../../api/queries.ts";
import { reload } from "../../api/query.ts";
import { act, useBusy } from "../../lib/actions.ts";
import { count } from "../../lib/format.ts";
import { say } from "../../lib/message.ts";
import { href } from "../../lib/route.ts";
import { createStore } from "../../lib/store.ts";
import { ActButton, byID, ErrorLine } from "../../ui/actions.tsx";
import { Empty } from "../../ui/basics.tsx";
import { Drawer } from "../../ui/Drawer.tsx";
import { FieldBox } from "../../ui/fields.tsx";
import { ofService } from "./access.ts";
import { operations } from "./names.ts";
import { NotRead, notMarked } from "./ServicePage.tsx";
import { WhoCanUse } from "./WhoCanUse.tsx";

/** addedNow is the service that the person added a moment ago: its row in the list shows it. */
export const addedNow = createStore("");

/** AddMcp adds an MCP server that the catalog does not have. */
export function AddMcp({ open, onClose }: { open: boolean; onClose: () => void }) {
  return (
    <Drawer open={open} title="Add an MCP server" onClose={onClose}>
      <Add open={open} onClose={onClose} />
    </Drawer>
  );
}

const send = "do:mcp-add";
const auths = [
  ["none", "None"],
  ["key", "Key"],
  ["oauth", "OAuth"],
] as const;
type Auth = (typeof auths)[number][0];

function Add({ open, onClose }: { open: boolean; onClose: () => void }) {
  // The person can close the form before the answer comes. Then nothing opens by itself.
  const here = useRef(open);
  useEffect(() => {
    here.current = open;
  }, [open]);
  const [service, setService] = useState("");
  const [auth, setAuth] = useState<Auth>("key");
  const [typed, setTyped] = useState<Record<string, string>>({});
  const [bad, setBad] = useState<{ field: string; text: string } | null>(null);
  const busy = useBusy(send);
  if (service) return <Added service={service} onClose={onClose} />;
  const v = (k: string) => typed[k] || "";
  const box = (k: string) => ({
    id: `mcp-${k}`,
    value: v(k),
    disabled: busy,
    error: bad?.field === k ? bad.text : undefined,
    onText: (t: string) => {
      setTyped((old) => ({ ...old, [k]: t }));
      if (bad?.field === k) setBad(null);
    },
  });
  const add = (ev: FormEvent) => {
    ev.preventDefault();
    setBad(null);
    const more: Record<Auth, Record<string, string>> = {
      none: {},
      key: { key: v("key"), header: v("header") },
      oauth: { client_id: v("client_id"), client_secret: v("client_secret") },
    };
    void act(
      send,
      async () => {
        try {
          const made = await post<{ service: string }>("api/connectors", {
            name: v("name"),
            url: v("url"),
            auth,
            ...more[auth],
          });
          const closed = () => {
            if (!here.current) say(`${v("name").trim()} is added. It is on the page Tools.`);
            return !here.current;
          };
          if (closed()) return null;
          if (auth !== "oauth") return made;
          // The tools come after the sign-in. The page of the service opens after it.
          const at = await post<{ url: string }>(`api/connectors/${enc(made.service)}/connect`).catch(() => null);
          // The server is there also with no sign-in: its page has the button to try again.
          if (closed()) return null;
          if (at) window.location.assign(at.url);
          else window.location.hash = href("tools", made.service);
          return null;
        } catch (e) {
          if (e instanceof ApiError && e.field) setBad({ field: e.field, text: e.message });
          throw e;
        }
      },
      {
        after: (made) => {
          if (made) setService(made.service);
          if (made || !here.current) return reload("connectors");
        },
        failed: () => reload("connectors"),
        focus: () => document.querySelector<HTMLElement>(".drawer [aria-invalid]") || byID(send),
      },
    );
  };
  return (
    <form className="stack mcp" onSubmit={add} noValidate>
      <div className="fields">
        <FieldBox {...box("name")} label="Name" placeholder="Sample CRM" />
        <FieldBox
          {...box("url")}
          label="Address"
          type="url"
          placeholder="https://mcp.example.com/mcp"
          help="The address of a remote MCP server. It starts with https://"
        />
      </div>
      <fieldset className="set">
        <legend>Sign-in</legend>
        <div className="opts">
          {auths.map(([id, name]) => (
            <button
              type="button"
              key={id}
              id={`mcp-auth:${id}`}
              aria-pressed={auth === id}
              disabled={busy}
              onClick={() => setAuth(id)}
            >
              {name}
            </button>
          ))}
        </div>
      </fieldset>
      {auth === "none" && <p className="sub">The server is open to all.</p>}
      {auth === "key" && (
        <>
          <div className="fields">
            <FieldBox {...box("key")} label="Key" type="password" help="The connector keeps it. No sandbox gets it." />
          </div>
          <details open={bad?.field === "header" || undefined}>
            <summary>The key is not for the header Authorization</summary>
            <div className="fields">
              <FieldBox
                {...box("header")}
                label="Header"
                placeholder="X-Api-Key"
                help="With no name here, the server gets the key as Authorization: Bearer."
              />
            </div>
          </details>
        </>
      )}
      {auth === "oauth" && (
        <>
          <p className="sub">The sign-in page of the service opens next. After that, you select the agents.</p>
          <details>
            <summary>I have an OAuth app of my own</summary>
            <div className="fields">
              <FieldBox {...box("client_id")} label="Client ID" help="Only for a server that asks for your own app." />
              <FieldBox {...box("client_secret")} label="Client secret" type="password" />
            </div>
          </details>
        </>
      )}
      <div className="bar">
        <ActButton id={send} className="main" submit>
          {auth === "oauth" ? "Go to the sign-in" : "Check and add"}
        </ActButton>
        <button type="button" onClick={onClose}>
          Cancel
        </button>
      </div>
      {busy && (
        <p className="checking" role="status">
          <i className="ring" />
          The connector asks the server for its tools.
        </p>
      )}
      {!bad && <ErrorLine id={send} />}
    </form>
  );
}

/** Added shows what the server gave, and asks who can use it. */
function Added({ service, onClose }: { service: string; onClose: () => void }) {
  const { data: d, error } = useConnector(service);
  const first = useRef<HTMLParagraphElement>(null);
  const there = !!d;
  // The button that did this is gone: the result has the focus.
  useEffect(() => {
    if (there && document.activeElement === document.body) first.current?.focus();
  }, [there]);
  if (!d) return error ? <NotRead service={service} error={error} /> : <Empty>Reads the tools.</Empty>;
  const list = d.action_list || [];
  return (
    <div className="stack mcp">
      <p className="checking good" role="status" tabIndex={-1} ref={first}>
        <svg className="ring" viewBox="0 0 24 24" aria-hidden="true">
          <circle cx="12" cy="12" r="10" />
          <path d="m7.500 12.500 3 3 6-6.500" />
        </svg>
        {d.name} is added. It has {count(list.length, "tool", "tools")}.
      </p>
      <div className="unload">
        {list.slice(0, 40).map((a, i) => {
          const [kind, word] = operations[a.operationType || ""] || ["", "Not known"];
          return (
            <div key={a.id} style={{ animationDelay: `${Math.min(i, 12) * 60}ms` }}>
              <span className="mono grow">{a.name}</span>
              <span className={`tag ${kind}`}>{word}</span>
            </div>
          );
        })}
        {list.length > 40 && <div className="sub">And {list.length - 40} more</div>}
      </div>
      <div className="set">
        <h3>Who can use it</h3>
        <WhoCanUse of={ofService(d)} />
        <p className="sub">
          {notMarked(d)
            ? "The server does not say which tools only read. So agents can use none of them until you permit it on the page of the service."
            : "Agents can only read at first. You permit changes on the page of the service."}
        </p>
      </div>
      <div className="bar">
        <button
          type="button"
          id="mcp-done"
          className="main"
          onClick={() => {
            addedNow.set(service);
            onClose();
            window.location.hash = notMarked(d) ? href("tools", service) : href("tools");
          }}
        >
          Done
        </button>
      </div>
    </div>
  );
}
