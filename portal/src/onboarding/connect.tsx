import { type ReactNode, useEffect, useState } from "react";
import { textOf } from "../api/client.ts";
import { useConnector, useConnectors } from "../api/queries.ts";
import { reload } from "../api/query.ts";
import type { ConnectorDetail, ConnectorSummary } from "../api/types.ts";
import { forNobody } from "../lib/access.ts";
import { errorOf, useBusy, useError } from "../lib/actions.ts";
import { count } from "../lib/format.ts";
import { say } from "../lib/message.ts";
import { newTask, noTask } from "../lib/new-task.ts";
import { href } from "../lib/route.ts";
import { known, serviceLook } from "../lib/services.ts";
import { accessID, ofService, setAccess } from "../pages/tools/access.ts";
import { connectKey, saveApp, setLevel, signInAt } from "../pages/tools/connect.ts";
import { AccountForm } from "../pages/tools/forms.tsx";
import { Field } from "../ui/fields.tsx";
import { CommandBox } from "../ui/output.tsx";
import type { Van } from "./apron.ts";
import { actionCounts, stop } from "./flow.ts";
import {
  Big,
  BigAct,
  Choice,
  ErrorLine,
  go,
  Lite,
  Note,
  PasteField,
  Screen,
  useFlow,
  useGo,
  Waits,
} from "./Screen.tsx";

// The screens for a service: find it, connect it, say what agents can do, and try it.

const shownFirst = known.length;
/** vanOf gives the van of a service. A service that needs no account has none: nobody connects it. */
export const vanOf = (c: Pick<ConnectorSummary, "service" | "name" | "way" | "level">): Van => ({
  id: c.service,
  letter: c.name.charAt(0).toUpperCase(),
  colour: serviceLook(c.service, c.name).colour,
  writes: c.level !== "read",
});

interface TileData {
  id: string;
  name: string;
  way: string;
  connected: boolean;
}
const wayTexts: Record<string, string> = { ready: "No account necessary", oauth_app: "One more step", key: "API key" };

export function Tools() {
  const { s, vans } = useFlow();
  const [text, setText] = useState("");
  const [q, setQ] = useState("");
  useEffect(() => {
    const timer = window.setTimeout(() => setQ(text.trim()), 250);
    return () => window.clearTimeout(timer);
  }, [text]);
  const on = useConnectors("", "connected");
  const found = useConnectors(q || "linear", ""); // with no text, the answer is not on the screen
  const connected = (on.data?.items || []).filter((c) => c.connected && c.way !== "ready");
  const tiles: TileData[] = q
    ? (found.data?.items || []).slice(0, shownFirst).map((c) => ({ id: c.service, ...c }))
    : [
        ...connected.map((c) => ({ id: c.service, name: c.name, way: c.way, connected: true })),
        ...known
          .filter((k) => !connected.some((c) => c.service === k.id))
          .map((k) => ({ id: k.id, name: k.name, way: "key", connected: false })),
      ].slice(0, shownFirst);
  const error = q ? found.error : on.error;
  return (
    <Screen title="Which tools does it need?" view="yard" shows={{ vans }}>
      {s.connectors_on === false ? (
        <p>The connector of this installation is off. The page Tools tells how to start it.</p>
      ) : (
        <>
          <div className="paste">
            <label className="unseen" htmlFor="onb-find">
              Search the services
            </label>
            <Field
              id="onb-find"
              className=""
              type="search"
              placeholder="Search more than 1,700 services"
              value={text}
              onText={setText}
            />
          </div>
          {error && <p className="error">The broker cannot read the services: {textOf(error)}</p>}
          <div className="tiles">
            {tiles.map((t) => {
              const look = serviceLook(t.id, t.name);
              return (
                <Choice
                  key={t.id}
                  small
                  id={`onb-tool-${t.id}`}
                  icon={t.name.charAt(0).toUpperCase()}
                  colour={look.colour}
                  name={t.name}
                  text={
                    t.connected && t.way !== "ready" ? (
                      <span className="good">Connected</span>
                    ) : (
                      look.use || wayTexts[t.way]
                    )
                  }
                  onClick={() => go(stop("tool", t.id))}
                />
              );
            })}
            {q && found.data && !tiles.length && <Note>No service matches “{q}”.</Note>}
          </div>
          <Note>Groundcrew keeps the key. The sandbox of a task cannot see it.</Note>
        </>
      )}
    </Screen>
  );
}

export function Tool({ service, more }: { service: string; more: string }) {
  const { data: d, error } = useConnector(service);
  if (d) return <Connect service={d} tries={more === "try"} />;
  return (
    <Screen key={error ? "fault" : "wait"} title="Connect a service" view="yard">
      {error ? (
        <>
          <p>The broker cannot read this service: {textOf(error)}</p>
          <Big id="onb-again" onClick={() => void reload("connector", service)}>
            Try again
          </Big>
        </>
      ) : (
        <Waits>Reads the service</Waits>
      )}
    </Screen>
  );
}

function Connect({ service: d, tries }: { service: ConnectorDetail; tries: boolean }) {
  const { vans } = useFlow();
  const look = serviceLook(d.service, d.name);
  const ready = d.way === "ready";
  const on = d.connected || ready;
  const [, write, remove] = actionCounts(d);
  // The list of the connected services changes too: the vans on the picture come from it.
  useEffect(() => {
    if (on) void reload("connectors");
  }, [on]);
  const others = vans.filter((v) => v.id !== d.service);
  // A service that has only actions that read, and agents that can use it, has no question.
  if (on && (tries || (write + remove === 0 && !forNobody(d.access))))
    return (
      <Screen
        key="try"
        title={ready ? `${d.name} is ready` : "Connected. Now try it"}
        view="all"
        shows={{ vans: ready ? others : [vanOf(d), ...others] }}
      >
        <p>The next task can be:</p>
        <p className="tasktext">{look.task}</p>
        <div className="acts">
          <Big
            id="onb-give"
            onClick={() => {
              newTask.set({ ...noTask, open: false, text: look.task });
              window.location.hash = href("now", "new");
            }}
          >
            Give this task
          </Big>
          <Lite id="onb-more-tools" onClick={() => go(stop("tools"))}>
            Connect one more tool
          </Lite>
        </div>
      </Screen>
    );
  if (on) return <Level service={d} others={others} />;
  const guest = { guest: vanOf(d), vans: others };
  const auth = d.auth || [];
  const key = auth.find((a) => a.type === "api_key");
  const account = auth.findIndex((a) => a.type === "custom_credential");
  const ways = (key ? 1 : 0) + auth.filter((a) => a.type === "custom_credential").length + (d.oauth ? 1 : 0);
  const all = ways > 1 && (
    <a className="lite" id="onb-all-ways" href={href("tools", d.service)}>
      Other ways to connect {d.name}
    </a>
  );
  if (key)
    return (
      <KeyScreen service={d} label={key.label || "API key"} placeholder={key.placeholder} guest={guest}>
        {all}
      </KeyScreen>
    );
  if (account >= 0)
    return (
      <Screen key="account" title={`Connect ${d.name}`} view="van" shows={guest}>
        <div className="own">
          <AccountForm service={d} auth={auth[account]} id={`conn-cred:${d.service}:${account}`} />
        </div>
        {all}
      </Screen>
    );
  if (d.oauth) return <AppScreens service={d} oauth={d.oauth} guest={guest} />;
  return (
    <Screen key="none" title={`Connect ${d.name}`} view="van" shows={guest}>
      <p>This service gives no sign-in form that the portal knows.</p>
      <Big id="onb-more-tools" onClick={() => go(stop("tools"))}>
        Select a different tool
      </Big>
    </Screen>
  );
}

interface Guest {
  guest: Van;
  vans: Van[];
}
function KeyScreen({
  service: d,
  label,
  placeholder,
  guest,
  children,
}: {
  service: ConnectorDetail;
  label: string;
  placeholder?: string;
  guest: Guest;
  children: ReactNode;
}) {
  const id = `do:conn-key:${d.service}`;
  const checks = useBusy(id);
  const refused = useError(id);
  const title = `Connect ${d.name}`;
  if (checks)
    return (
      <Screen key="check" title={title} view="van" shows={guest}>
        <Waits>{d.name} checks the key</Waits>
      </Screen>
    );
  return (
    <Screen key="key" title={title} view="van" shows={guest} first={`${id}-in`}>
      <p>{serviceLook(d.service, d.name).key}</p>
      <PasteField
        id={id}
        label={label}
        secret
        placeholder={placeholder}
        help={
          refused
            ? "Some characters can be missing, or the key was revoked. Paste it again."
            : "Groundcrew checks it after you paste."
        }
        onSend={(key) => void connectKey(id, d, key, () => {})}
      />
      {children}
    </Screen>
  );
}

/** AppScreens are for a service that takes no key: the person makes an OAuth app of their own first. */
function AppScreens({
  service: d,
  oauth,
  guest,
}: {
  service: ConnectorDetail;
  oauth: NonNullable<ConnectorDetail["oauth"]>;
  guest: Guest;
}) {
  const [step, setStep] = useState<"app" | "values" | "go">(oauth.configured ? "go" : "app");
  const [typed, setTyped] = useState<Record<string, string>>({});
  const save = `do:conn-cid:${d.service}`;
  const start = `do:oauth:${d.service}`;
  const title = `Connect ${d.name}`;
  const docs = /^https:\/\//.test(oauth.setup?.docsUrl || "") ? oauth.setup?.docsUrl : d.homepage;
  const secret = oauth.needs_secret !== false;
  const fields = oauth.fields || [];
  if (step === "go")
    return (
      <Screen key="go" title={`Sign in at ${d.name}`} view="van" shows={guest}>
        <p>Groundcrew has the values of your app. {d.name} opens in this window, and then this page comes back.</p>
        <div className="acts">
          <BigAct id={start} onClick={() => void signInAt(start, d, "onboarding")}>
            Sign in at {d.name}
          </BigAct>
          <Lite id="onb-app-change" onClick={() => setStep("app")}>
            Change the app
          </Lite>
        </div>
        <ErrorLine id={start} />
      </Screen>
    );
  if (step === "app")
    return (
      <Screen key="app" title={title} view="van" shows={guest}>
        <p>{d.name} takes no key. First make an app on its developer page, and give the app this callback address:</p>
        <CommandBox id="onb-copy" command={oauth.redirect_uri} />
        {!!oauth.setup?.steps?.length && (
          <ol className="how">
            {oauth.setup.steps.map((t) => (
              <li key={t}>{t}</li>
            ))}
          </ol>
        )}
        <div className="acts">
          {docs && (
            <a
              id="onb-open"
              className="big"
              href={docs}
              target="_blank"
              rel="noopener noreferrer"
              onClick={() => setStep("values")}
            >
              Open the page of {d.name}
            </a>
          )}
          <Lite id="onb-have" onClick={() => setStep("values")}>
            I have the app
          </Lite>
        </div>
      </Screen>
    );
  const box = (id: string, label: string, hidden: boolean, help?: string, value = "") => (
    <div className="paste" key={id}>
      <label htmlFor={`onb-app-${id}`}>{label}</label>
      <Field
        id={`onb-app-${id}`}
        className=""
        type={hidden ? "password" : "text"}
        spellCheck={false}
        value={typed[id] ?? value}
        onText={(t) => setTyped((old) => ({ ...old, [id]: t }))}
      />
      {help && <Note>{help}</Note>}
    </div>
  );
  const send = () => {
    const id = typed[":id"] ?? oauth.client_id ?? "";
    if (!id.trim()) return say("Put the client ID in the field first.");
    const more = Object.fromEntries(
      fields.map((f) => [f.key, typed[f.key] ?? (f.secret ? "" : oauth.extra?.[f.key] || f.defaultValue || "")]),
    );
    void saveApp(save, d, { client_id: id, client_secret: secret ? typed[":secret"] || "" : "", more }, () =>
      setTyped({}),
    ).then((good) => good && setStep("go"));
  };
  return (
    <Screen key="values" title={title} view="van" shows={guest} first="onb-app-:id">
      <form
        className="fieldset"
        noValidate
        onSubmit={(ev) => {
          ev.preventDefault();
          send();
        }}
      >
        {box(":id", "Client ID", false, "", oauth.client_id)}
        {secret &&
          box(":secret", "Client secret", true, oauth.configured ? "It stays as it was when the field is empty." : "")}
        {fields.map((f) =>
          box(
            f.key,
            f.label || f.key,
            !!f.secret || f.inputType === "password",
            f.description,
            f.secret ? "" : oauth.extra?.[f.key] || f.defaultValue || "",
          ),
        )}
        <BigAct id={save} submit>
          Save
        </BigAct>
        <ErrorLine id={save} />
      </form>
    </Screen>
  );
}

const levelTexts = [
  ["read", "Read only", "The broker refuses a change"],
  ["write", "Read and write", "Can also create and change"],
  ["all", "All", "Can also delete"],
] as const;

/** Level asks what agents can do with the service. */
function Level({ service: d, others }: { service: ConnectorDetail; others: Van[] }) {
  const [selected, select] = useState<string>(d.level);
  const goOn = useGo();
  const save = `do:conn-level:${d.service}`;
  const counts = actionCounts(d);
  const next = stop("tool", d.service, "try");
  const ready = d.way === "ready";
  const van = { ...vanOf(d), writes: selected !== "read" };
  // The broker gives a new service to nobody. This screen tells that all agents get it.
  const forAll = forNobody(d.access);
  const done = async () => {
    if (forAll) {
      await setAccess(ofService(d), (a) => (forNobody(a) ? { ...a, all: true } : a));
      if (errorOf(accessID(d.service))) return;
    }
    if (selected === d.level) return forAll ? goOn(next) : go(next);
    if (await setLevel(save, d, selected)) goOn(next);
  };
  return (
    <Screen
      key="level"
      title={ready ? `${d.name} is ready` : `${d.name} is connected`}
      look="good"
      view="van"
      shows={{ vans: ready ? others : [van, ...others] }}
    >
      <fieldset className="levels">
        <legend>What can agents do here? You can change this at any time.</legend>
        {levelTexts.map(([value, name, text], i) => (
          <label key={value}>
            <input
              type="radio"
              name="onb-level"
              value={value}
              checked={selected === value}
              onChange={() => select(value)}
            />
            <b>{name}</b>
            <span>{text}</span>
            <em>
              {i > 0 && "+"}
              {count(counts[i], "action", "actions")}
            </em>
          </label>
        ))}
      </fieldset>
      <Note>
        {forAll
          ? "All your agents get it. You can select the agents on the page Tools."
          : "You select the agents on the page Tools."}
      </Note>
      <BigAct id={save} onClick={() => void done()}>
        Done
      </BigAct>
      <ErrorLine id={save} />
      <ErrorLine id={accessID(d.service)} />
    </Screen>
  );
}
