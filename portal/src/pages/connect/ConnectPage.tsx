import { type ReactNode, useState } from "react";
import { post, textOf } from "../../api/client.ts";
import { useBroker, useConnectors, useOwnAgents } from "../../api/queries.ts";
import { load } from "../../api/query.ts";
import type { ConnectorLevel, OwnAgents } from "../../api/types.ts";
import { act, useBusy } from "../../lib/actions.ts";
import { count } from "../../lib/format.ts";
import { href } from "../../lib/route.ts";
import { serviceLook, withAccount } from "../../lib/services.ts";
import { ActButton, ErrorLine } from "../../ui/actions.tsx";
import { Empty, Section } from "../../ui/basics.tsx";
import { PageHead } from "../../ui/Page.tsx";
import { ServiceLogo } from "../tools/ServiceLogo.tsx";

type Request = OwnAgents["requests"][number];
const allowID = (r: Request) => `do:own-allow:${r.code}`;
const refuseID = (r: Request) => `do:own-refuse:${r.code}`;
const wants = (r: Request) => `${r.name} wants to use Groundcrew`;
const levelNotes: Record<ConnectorLevel, string> = { read: "read", write: "read and write", all: "all, also delete" };

/**
 * ConnectPage permits a coding agent on the computer of the owner to use Groundcrew. The
 * agent shows a code, and this page shows the same one. Nothing is selected at the start.
 */
export function ConnectPage() {
  const { data, error } = useOwnAgents(true);
  const [last, setLast] = useState<{ name: string; allowed: boolean } | null>(null);
  const requests = data ? data.requests : [];
  const one = requests.length === 1;
  return (
    <div className="connect">
      <PageHead title={one ? wants(requests[0]) : "Connect an agent"} />
      {last && !requests.length && <Decided {...last} />}
      {data &&
        requests.map((r) => (
          <RequestBox
            key={r.code}
            request={r}
            own={data}
            head={!one}
            onDone={(x) => setLast({ name: r.name, allowed: x })}
          />
        ))}
      {!requests.length && !last && (
        <section>
          <div className="block">
            {data ? (
              <>
                <p>No agent waits for you. A code is good for 5 minutes.</p>
                <p className="sub">
                  Ask the coding agent on your computer to connect to Groundcrew. It shows you a code, and this page
                  shows the same code.
                </p>
              </>
            ) : (
              <p className="sub">
                {error
                  ? `The broker cannot read the requests: ${textOf(error)}`
                  : data === null
                    ? "This Groundcrew cannot connect agents on your computer."
                    : "Reads the requests."}
              </p>
            )}
          </div>
        </section>
      )}
    </div>
  );
}

const Decided = ({ name, allowed }: { name: string; allowed: boolean }) => (
  <section>
    <div className="block" role="status" id="own-decided">
      <h2>{allowed ? `${name} is connected` : `${name} is not connected`}</h2>
      <p className="sub">
        {allowed ? (
          <>
            You can close this page. To change what it can use, open <a href={href("tools")}>Tools</a> or{" "}
            <a href={href("machines")}>Machines</a>.
          </>
        ) : (
          "It got no access. You can close this page."
        )}
      </p>
    </div>
  </section>
);

interface RequestProps {
  request: Request;
  own: OwnAgents;
  /** More than one agent waits: each one has its name. */
  head: boolean;
  onDone: (allowed: boolean) => void;
}
function RequestBox({ request: r, own, head, onDone }: RequestProps) {
  const off = useBroker().connectors_on === false;
  const { data, error } = useConnectors("", "connected", !off);
  const [picked, setPicked] = useState<string[]>([]);
  const allows = useBusy(allowID(r));
  const refuses = useBusy(refuseID(r));
  const busy = allows || refuses;
  const end = (allowed: boolean) => {
    onDone(allowed);
    return load();
  };
  const services = data?.items.filter(withAccount) || [];
  const pick = (id: string, on: boolean) => setPicked((l) => [...l.filter((x) => x !== id), ...(on ? [id] : [])]);
  const row = (id: string, name: string, text: string, note: string, logo?: ReactNode, no?: boolean) => (
    <label className="grant" key={id} data-grant={id}>
      <input
        type="checkbox"
        checked={picked.includes(id)}
        disabled={busy || no}
        onChange={(ev) => pick(id, ev.target.checked)}
      />
      {logo}
      <span className="grow">
        <span className="name">{name}</span>
        <span className="sub">{text}</span>
      </span>
      <span className="sub note">{note}</span>
    </label>
  );
  const allow = () =>
    act(
      allowID(r),
      () =>
        post("api/own-agents/allow", {
          code: r.code,
          macos: picked.includes("macos"),
          linux: picked.includes("linux"),
          artifacts: picked.includes("artifacts"),
          services: services.map((s) => s.service).filter((s) => picked.includes(`service:${s}`)),
        }),
      { done: `${r.name} is connected.`, after: () => end(true), failed: load },
    );
  const refuse = () =>
    act(refuseID(r), () => post("api/own-agents/refuse", { code: r.code }), {
      done: `${r.name} is not connected.`,
      after: () => end(false),
      failed: load,
    });
  const body = (
    <>
      <div className="block">
        <p>On this computer. Check that the code is the same:</p>
        <p className="owncode" id="own-code">
          {r.code}
        </p>
      </div>
      <fieldset className="grants">
        <legend className="heard">What {r.name} can use</legend>
        {services.map((s) =>
          row(
            `service:${s.service}`,
            s.name,
            serviceLook(s.service, s.name).use || s.account || "A connected service",
            levelNotes[s.level],
            <ServiceLogo of={s} small />,
          ),
        )}
        {error && <Empty>The broker cannot read the services: {textOf(error)}</Empty>}
        {row(
          "macos",
          "macOS jobs",
          "Build and test on your Macs",
          own.macs ? count(own.macs, "Mac", "Macs") : "no Mac now",
        )}
        {row(
          "linux",
          "Linux jobs",
          "Work that needs Docker",
          own.linux_machines ? count(own.linux_machines, "machine", "machines") : "no machine now",
        )}
        {row(
          "artifacts",
          "Artifacts",
          "Make pages for you",
          own.artifacts_on ? "" : "off",
          undefined,
          !own.artifacts_on,
        )}
      </fieldset>
      <div className="block">
        <p className="sub">
          A job gets the GitHub token of its repository. You can change all this later on the pages Tools and Machines.
        </p>
        <ErrorLine id={allowID(r)} />
        <ErrorLine id={refuseID(r)} />
        <div className="bar">
          <ActButton id={allowID(r)} className="main" disabled={busy} onClick={() => void allow()}>
            Allow
          </ActButton>
          <ActButton id={refuseID(r)} disabled={busy} onClick={() => void refuse()}>
            Refuse
          </ActButton>
        </div>
      </div>
    </>
  );
  return head ? <Section title={wants(r)}>{body}</Section> : <section>{body}</section>;
}
