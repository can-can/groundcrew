import { useState } from "react";
import type { ConnectorAuth, ConnectorField, ConnectorDetail as Detail } from "../../api/types.ts";
import { useBusy } from "../../lib/actions.ts";
import { ActButton, ErrorLine } from "../../ui/actions.tsx";
import { OutLink } from "../../ui/basics.tsx";
import { Area, Field } from "../../ui/fields.tsx";
import { connectAccount, connectKey, saveApp, signInAt } from "./connect.ts";

// The forms that connect a service: a key, the fields of the service, or an OAuth app.

/** KeyForm connects a service that takes one key. */
export function KeyForm({ service: d, auth }: { service: Detail; auth: ConnectorAuth }) {
  const [key, setKey] = useState("");
  const id = `conn-key:${d.service}`;
  const send = `do:${id}`;
  return (
    <div className="block">
      <h3>{d.connected ? "Replace the key" : "Connect with a key"}</h3>
      <p className="sub">{auth.description || "Paste the API key or the token of your account."}</p>
      <div className="bar">
        <Field
          id={id}
          type="password"
          placeholder={auth.placeholder || "Key"}
          aria-label={auth.label || "Key"}
          value={key}
          onText={setKey}
        />
        <ActButton id={send} className="main" onClick={() => void connectKey(send, d, key, () => setKey(""))}>
          Connect
        </ActButton>
      </div>
      <ErrorLine id={send} />
      <p className="sub">The service checks the key. The broker passes it on and does not keep it.</p>
    </div>
  );
}

const Label = ({ id, field: f }: { id: string; field: ConnectorField }) => (
  <label htmlFor={id}>
    {f.label || f.key}
    {f.required && <span className="sub"> (necessary)</span>}
  </label>
);

/** AccountForm is a sign-in form of the service itself: one input for each field. */
export function AccountForm({ service: d, auth, id }: { service: Detail; auth: ConnectorAuth; id: string }) {
  const [values, setValues] = useState<Record<string, string>>({});
  const fields = auth.fields || [];
  const send = `do:${id}`;
  const input = (f: ConnectorField) => {
    const fid = `${id}:${f.key}`;
    const all = {
      id: fid,
      spellCheck: false,
      placeholder: f.placeholder,
      "aria-required": f.required || undefined,
      "aria-describedby": f.description ? `${fid}:help` : undefined,
      value: values[f.key] || "",
      onText: (t: string) => setValues((v) => ({ ...v, [f.key]: t })),
    };
    // A text of more than one line (a private key, JSON) gets a text area, also when it is
    // secret: a password input has one line only.
    if (f.inputType === "textarea" || f.inputType === "json") return <Area {...all} rows={4} />;
    return <Field {...all} type={f.secret || f.inputType === "password" ? "password" : "text"} />;
  };
  return (
    <div className="block">
      <h3>Connect with {auth.label || "your account data"}</h3>
      {auth.description && <p className="sub">{auth.description}</p>}
      <div className="fields">
        {fields.map((f) => (
          <div key={f.key}>
            <Label id={`${id}:${f.key}`} field={f} />
            {input(f)}
            {f.description && (
              <p className="sub" id={`${id}:${f.key}:help`}>
                {f.description}
              </p>
            )}
          </div>
        ))}
      </div>
      <div className="bar">
        <ActButton
          id={send}
          className="main"
          onClick={() => void connectAccount(send, d, fields, values, () => setValues({}))}
        >
          {d.connected ? "Connect again" : "Connect"}
        </ActButton>
      </div>
      <ErrorLine id={send} />
      <p className="sub">The service checks the values. The broker passes them on and does not keep them.</p>
    </div>
  );
}

/** OAuthForm connects a service with the OAuth app of the person. */
export function OAuthForm({ service: d, oauth }: { service: Detail; oauth: NonNullable<Detail["oauth"]> }) {
  const [typed, setTyped] = useState<Record<string, string>>({});
  const id = `conn-cid:${d.service}`;
  const save = `do:${id}`;
  const go = `do:oauth:${d.service}`;
  const going = useBusy(go);
  const secret = oauth.needs_secret !== false;
  // More values of the app that the service needs (a subdomain, a tenant).
  const more = oauth.fields || [];
  const first = (f: ConnectorField) => (f.secret ? "" : oauth.extra?.[f.key] || f.defaultValue || "");
  const values = Object.fromEntries(more.map((f) => [f.key, typed[f.key] ?? first(f)]));
  const type = (key: string) => (t: string) => setTyped((v) => ({ ...v, [key]: t }));
  const clientID = typed[":id"] ?? oauth.client_id ?? "";
  const docs = /^https:\/\//.test(oauth.setup?.docsUrl || "") ? oauth.setup?.docsUrl : d.homepage;
  const saveButton = (
    <ActButton
      id={save}
      onClick={() =>
        void saveApp(
          save,
          d,
          { client_id: clientID, client_secret: secret ? typed[":secret"] || "" : "", more: values },
          () => setTyped({ ":id": clientID }),
        )
      }
    >
      Save
    </ActButton>
  );
  return (
    <div className="block">
      <h3>Connect with your own OAuth app</h3>
      <ol className="steps">
        <li>
          Open the developer page of {d.name} and make an OAuth app. {docs && <OutLink href={docs}>{docs}</OutLink>}
          {!!oauth.setup?.steps?.length && (
            <ul className="sub substeps">
              {oauth.setup.steps.map((t) => (
                <li key={t}>{t}</li>
              ))}
            </ul>
          )}
        </li>
        <li>
          Give the app this callback address: <code className="usercode">{oauth.redirect_uri}</code>
        </li>
        <li>
          {secret
            ? "Paste the client ID and the client secret of the app here."
            : "Paste the client ID of the app here. This service uses no client secret."}
          <div className="bar">
            <Field
              id={id}
              type="text"
              placeholder="Client ID"
              aria-label="Client ID"
              value={clientID}
              onText={type(":id")}
            />
            {secret && (
              <Field
                id={`conn-sec:${d.service}`}
                type="password"
                placeholder={oauth.configured ? "Client secret (stays, if empty)" : "Client secret"}
                aria-label="Client secret"
                value={typed[":secret"] || ""}
                onText={type(":secret")}
              />
            )}
            {!more.length && saveButton}
          </div>
          {more.length > 0 && (
            <>
              <div className="fields">
                {more.map((f) => {
                  const fid = `conn-x:${d.service}:${f.key}`;
                  return (
                    <div key={f.key}>
                      <Label id={fid} field={f} />
                      <Field
                        id={fid}
                        type={f.secret || f.inputType === "password" ? "password" : "text"}
                        spellCheck={false}
                        placeholder={f.secret && oauth.configured ? "Stays, if empty" : f.placeholder}
                        aria-required={f.required || undefined}
                        value={values[f.key]}
                        onText={type(f.key)}
                      />
                      {f.description && <p className="sub">{f.description}</p>}
                    </div>
                  );
                })}
              </div>
              <div className="bar">{saveButton}</div>
            </>
          )}
          <ErrorLine id={save} />
        </li>
        <li>
          Sign in at {d.name}.{" "}
          <button
            type="button"
            id={go}
            className="main"
            disabled={!oauth.configured || going}
            onClick={() => void signInAt(go, d)}
          >
            {going ? "Wait" : d.connected ? "Connect again" : "Connect"}
          </button>
          {!oauth.configured && (
            <span className="sub note">
              {secret ? "Save the client ID and the client secret first." : "Save the client ID first."}
            </span>
          )}
          <ErrorLine id={go} />
        </li>
      </ol>
    </div>
  );
}
