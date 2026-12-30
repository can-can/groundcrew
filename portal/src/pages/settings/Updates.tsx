import { post } from "../../api/client.ts";
import { useBroker } from "../../api/queries.ts";
import type { Settings, Upgrades } from "../../api/types.ts";
import { act, useError } from "../../lib/actions.ts";
import { ago, clock, day, noTime, programLabel } from "../../lib/format.ts";
import { ActButton, ErrorLine } from "../../ui/actions.tsx";
import { Fault, OutLink, Section, ShortRow, Tag } from "../../ui/basics.tsx";

export function Updates({ data: u, check }: { data: Upgrades; check?: Settings["program_check"] }) {
  const { version, now, update } = useBroker();
  const autoError = useError("automatic");
  const checkError = useError("update-check");
  const offers = u.offers ?? {};
  const gc = offers.groundcrew;
  const ready = Object.entries(offers).filter(
    ([p, v]) => p !== "groundcrew" && !v.wait && v.version !== u.programs[p]?.returned,
  ).length;
  const checkedText = u.checking
    ? "Checking for updates"
    : !noTime(u.checked)
      ? `Last checked ${day(u.checked)} at ${clock(u.checked)}, ${ago(u.checked, now)}`
      : "Not checked yet";
  const button = (action: string, text: string) => {
    const id = `update-${action.replace(/\W/g, "-")}`;
    return (
      <div>
        <ActButton id={id} disabled={!!u.busy} onClick={() => void act(id, () => post(`api/updates/${action}`))}>
          {text}
        </ActButton>
        <ErrorLine id={id} />
      </div>
    );
  };
  return (
    <div className="program-updates stack">
      <Section
        title="Agent programs"
        className="short"
        sub={checkedText}
        end={
          <div className="updates-controls">
            {u.can && (
              <label>
                <input
                  type="checkbox"
                  checked={u.automatic}
                  disabled={!!u.busy}
                  onChange={() =>
                    void act("automatic", () => post(`api/updates/${u.automatic ? "manual" : "automatic"}`))
                  }
                />{" "}
                Automatic
              </label>
            )}
            <ActButton
              id="update-check"
              disabled={!!u.checking}
              onClick={() => void act("update-check", () => post("api/updates/check"))}
            >
              {u.checking ? "Checking" : "Check again"}
            </ActButton>
          </div>
        }
      >
        {autoError && <Fault className="empty error">Not done: {autoError}</Fault>}
        {checkError && <Fault className="empty error">Not done: {checkError}</Fault>}
        {u.error && <Fault className="empty error">{u.error}</Fault>}
        {u.busy ? (
          <p className="block" role="status">
            {u.busy}
          </p>
        ) : u.can && (gc || ready > 0) ? (
          <div className="block">
            {button("all", gc && !ready ? "Update Groundcrew" : "Update all")}
            {update?.result === "returned" &&
              ready > 0 &&
              button("programs", `Update the ${ready} program${ready === 1 ? "" : "s"}`)}
          </div>
        ) : !u.error && !noTime(u.checked) && !Object.keys(offers).length ? (
          <p className="block">All is up to date</p>
        ) : null}
        {u.failure && (
          <div className="block">
            <Fault>{u.failure}</Fault>
            {u.log && (
              <details>
                <summary>Log</summary>
                <pre style={{ whiteSpace: "pre-wrap", overflowWrap: "anywhere" }}>{u.log}</pre>
              </details>
            )}
          </div>
        )}
        {u.last_change && (
          <p className="block">
            Programs updated {u.by_self ? "by themselves " : ""}on {day(u.last_change)} at {clock(u.last_change)}.
          </p>
        )}
        {check?.error && <Fault className="empty error">{check.error}</Fault>}
        {["claude", "codex", "agy", "grok"].map((p) => {
          const v = offers[p],
            s = u.programs[p],
            daily = check?.programs?.find((row) => row.program === p);
          const failed = s?.check?.endsWith("failed"),
            missing = check?.missing?.includes(p);
          const issue = failed || missing || daily?.ok === false;
          const detail = failed
            ? "The old version stayed."
            : missing
              ? "Not in the sandbox"
              : daily?.error ||
                (
                  {
                    local: "Only a task can test its sign-in.",
                    unsigned: "Not signed in, so not fully tested.",
                    signed: "Sign-in checked.",
                  } as Record<string, string>
                )[s?.check ?? ""];
          return (
            <ShortRow
              key={p}
              name={programLabel(p)}
              sub={
                <>
                  {s?.version || daily?.version || "Version unknown"}
                  {v && ` → ${v.version}`}
                  {v?.wait && <div>Waits until {v.wait}</div>}
                  {v?.note && (
                    <div
                      style={{
                        overflowWrap: "anywhere",
                        display: "-webkit-box",
                        WebkitLineClamp: 2,
                        WebkitBoxOrient: "vertical",
                        overflow: "hidden",
                      }}
                    >
                      {v.note}
                    </div>
                  )}
                  {p === "grok" && v && <OutLink href="https://docs.x.ai/developers/changelog">Release notes</OutLink>}
                  {detail && <div>{detail}</div>}
                  {failed && (
                    <details>
                      <summary>Log</summary>
                      {s.check === "usage-failed"
                        ? "The program started, but the signed-in account gave no usage data."
                        : s.check === "auth-failed"
                          ? "The program started, but could not confirm its local sign-in."
                          : "The sandbox, startup or login file check failed."}
                    </details>
                  )}
                  {s?.returned && (
                    <div>
                      The new program failed on a task. Run the task again.
                      {u.can && button(`retry?program=${p}`, `Try ${s.returned} again`)}
                    </div>
                  )}
                </>
              }
            >
              <Tag kind={issue || s?.returned ? "bad" : v || s?.state === "New" ? "wait" : "run"}>
                {issue
                  ? "Failed"
                  : s?.returned
                    ? "Returned"
                    : v?.fixed
                      ? "Security"
                      : v?.wait
                        ? "Waiting"
                        : v
                          ? "Available"
                          : s?.state || (daily?.ok ? "Starts" : "Unchecked")}
              </Tag>
            </ShortRow>
          );
        })}
      </Section>
      <Section title="Groundcrew" sub="Tools, services and base images update together" className="short">
        <ShortRow name={version + (gc ? ` → ${gc.version}` : "")} sub={gc?.note || "Only updates when you ask."}>
          <Tag kind={gc ? "wait" : "idle"}>{gc?.fixed ? "Security" : gc ? "Available" : "Installed"}</Tag>
        </ShortRow>
        {!u.can && !u.busy && (
          <p className="block">
            On the Docker host, run <code>{u.command}</code>
          </p>
        )}
      </Section>
    </div>
  );
}
