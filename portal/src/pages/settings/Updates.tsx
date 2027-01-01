import { post } from "../../api/client.ts";
import { useBroker } from "../../api/queries.ts";
import type { Settings, Upgrades } from "../../api/types.ts";
import { act, useError } from "../../lib/actions.ts";
import { ago, clock, count, day, noTime, programLabel } from "../../lib/format.ts";
import { ActButton, ErrorLine } from "../../ui/actions.tsx";
import { Fault, OutLink, Section, ShortRow, Tag } from "../../ui/basics.tsx";

export function Updates({ data: u, check }: { data: Upgrades; check?: Settings["program_check"] }) {
  const { version, now, update } = useBroker();
  const gcAutoError = useError("gc-automatic");
  const autoError = useError("automatic");
  const checkError = useError("update-check");
  const offers = u.offers ?? {};
  const gc = offers.groundcrew;
  const gcAuto = !!u.gc_automatic;
  // Automatic does not try a version again after the signature check said no.
  const planned = gcAuto && !u.error && !(gc && u.gc_held === gc.version);
  const ready = Object.entries(offers).filter(
    ([p, v]) => p !== "groundcrew" && !v.wait && v.version !== u.programs[p]?.returned,
  ).length;
  const checkedText = u.checking
    ? "Checking for updates"
    : !noTime(u.checked)
      ? `Last checked ${day(u.checked)} at ${clock(u.checked)}, ${ago(u.checked, now)}`
      : "Not checked yet";
  const button = (action: string, text: string, gap = false) => {
    const id = `update-${action.replace(/\W/g, "-")}`;
    return (
      <div style={gap ? { marginTop: 8 } : undefined}>
        <ActButton id={id} disabled={!!u.busy} onClick={() => void act(id, () => post(`api/updates/${action}`))}>
          {text}
        </ActButton>
        <ErrorLine id={id} />
      </div>
    );
  };

  const gcProblem = !!(u.gc_refused || u.gc_returned);
  const gcName = !u.can
    ? `Built from the source, ${version}`
    : u.gc_refused
      ? `${version} → ${u.gc_refused}`
      : u.gc_returned
        ? `${version} → ${u.gc_returned}`
        : gc
          ? `${version} → ${gc.version}`
          : version;
  const gcTag: [kind: "run" | "wait" | "bad" | "idle", text: string] = !u.can
    ? ["idle", "From source"]
    : u.gc_busy
      ? ["wait", "Updating"]
      : u.gc_refused
        ? ["bad", "Refused"]
        : u.gc_returned
          ? ["bad", "Returned"]
          : u.gc_needs_decision && gc
            ? ["wait", "Needs you"]
            : gc?.fixed
              ? ["wait", "Security"]
              : gc && planned
                ? ["wait", "Planned"]
                : gc
                  ? ["wait", "Available"]
                  : ["run", "Installed"];

  const gcSub = (() => {
    if (!u.can) return "On the Docker host, run the update command below.";
    if (u.gc_busy) {
      return u.gc_active_runs
        ? `Your ${count(u.gc_active_runs, "run", "runs")} continue.`
        : "Installing the verified release.";
    }
    if (u.gc_refused) {
      return (
        <>
          Its signature is not from the release workflow of Groundcrew. Somebody could have changed the file.
          <div>
            <b>It was not started. {version} continues.</b>
          </div>
          {(u.gc_refused_reason || u.gc_refused_log) && (
            <details>
              <summary>Log</summary>
              <pre style={{ whiteSpace: "pre-wrap", overflowWrap: "anywhere" }}>
                {[u.gc_refused_reason, u.gc_refused_log].filter(Boolean).join("\n")}
              </pre>
            </details>
          )}
        </>
      );
    }
    if (u.gc_returned) {
      return (
        <>
          <div>
            {u.gc_returned_reason || `Version ${u.gc_returned} did not start cleanly.`} {version} runs again.
          </div>
          <div>Groundcrew does not try {u.gc_returned} again. It waits for a newer version.</div>
          {u.gc_returned_log && (
            <details>
              <summary>Log</summary>
              <pre style={{ whiteSpace: "pre-wrap", overflowWrap: "anywhere" }}>{u.gc_returned_log}</pre>
            </details>
          )}
          {button("groundcrew", `Try ${u.gc_returned} again`, true)}
        </>
      );
    }
    if (u.gc_needs_decision && gc) {
      return (
        <>
          <div>
            <b>
              {gc.decide_note ||
                (gc.unknown
                  ? "This release has settings that this version does not recognize."
                  : "This version cannot automatically return to the current version.")}
            </b>
          </div>
          <div>{gcAuto ? "Automatic does not install this version." : "Installs only when you ask."}</div>
          {button("groundcrew", "Update Groundcrew", true)}
        </>
      );
    }
    if (gc) {
      return (
        <>
          {gc.note && <div>{gc.note}</div>}
          {planned ? (
            <div>
              <b>
                {u.gc_waiting_runs
                  ? `Waits for ${count(u.gc_waiting_runs, "run", "runs")} that cannot continue.`
                  : !noTime(u.gc_planned_at)
                    ? `Installs by itself when nothing runs, at the latest ${day(u.gc_planned_at)} at ${clock(u.gc_planned_at)}.`
                    : "Installs by itself when nothing runs."}
              </b>
            </div>
          ) : (
            <div>Installs only when you ask.</div>
          )}
          {button("groundcrew", planned ? "Update now" : "Update Groundcrew", true)}
        </>
      );
    }
    if (!noTime(u.gc_last_change)) {
      return (
        <>
          Updated {u.gc_by_self ? "by itself " : ""}on {day(u.gc_last_change)} at {clock(u.gc_last_change)}.
          {u.gc_last_runs ? ` ${count(u.gc_last_runs, "run", "runs")} continued.` : ""}
          <div>The signature is valid.</div>
          {u.gc_last_note && <div>{u.gc_last_note}</div>}
        </>
      );
    }
    return gcAuto ? "Checks GitHub releases and installs only signed releases." : "Only updates when you ask.";
  })();

  return (
    <div className="program-updates stack">
      <Section
        title="Groundcrew"
        className={`short${gcProblem ? " problem" : ""}`}
        sub={checkedText}
        end={
          <div className="updates-controls">
            {u.can && (
              <label>
                <input
                  id="gc-automatic"
                  type="checkbox"
                  checked={gcAuto}
                  disabled={!!u.busy}
                  onChange={() =>
                    void act("gc-automatic", () => post(`api/updates/${gcAuto ? "gc-manual" : "gc-automatic"}`))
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
        {gcAutoError && <Fault className="empty error">Not done: {gcAutoError}</Fault>}
        {checkError && <Fault className="empty error">Not done: {checkError}</Fault>}
        {u.error && <Fault className="empty error">{u.error}</Fault>}
        {u.gc_busy && (
          <p className="block" role="status">
            {u.gc_busy}
          </p>
        )}
        <ShortRow name={gcName} sub={gcSub}>
          <Tag kind={gcTag[0]}>{gcTag[1]}</Tag>
        </ShortRow>
        {!u.can && !u.busy && (
          <p className="block">
            On the Docker host, run <code>{u.command}</code>
          </p>
        )}
      </Section>

      <Section
        title="Agent programs"
        className="short"
        sub="Each one comes from its maker"
        end={
          u.can && (
            <div className="updates-controls">
              <label>
                <input
                  id="programs-automatic"
                  type="checkbox"
                  checked={u.automatic}
                  disabled={!!u.busy}
                  onChange={() =>
                    void act("automatic", () => post(`api/updates/${u.automatic ? "manual" : "automatic"}`))
                  }
                />{" "}
                Automatic
              </label>
            </div>
          )
        }
      >
        {autoError && <Fault className="empty error">Not done: {autoError}</Fault>}
        {u.busy && !u.gc_busy ? (
          <p className="block" role="status">
            {u.busy}
          </p>
        ) : u.can && ready > 0 ? (
          <div className="block">
            {button("all", gc && !u.gc_refused ? "Update all" : `Update the ${ready} program${ready === 1 ? "" : "s"}`)}
            {(update?.result === "returned" || !!u.gc_returned) &&
              gc &&
              button("programs", `Update the ${ready} program${ready === 1 ? "" : "s"}`, true)}
          </div>
        ) : !u.error && !noTime(u.checked) && !ready ? (
          <p className="block">All is up to date</p>
        ) : null}
        {u.failure && !u.gc_returned && (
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
          const detail = missing
            ? "Not in the sandbox"
            : failed
              ? "The old version stayed."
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
                  {s?.check === "download-failed" && (
                    <div style={{ overflowWrap: "anywhere" }}>The download failed: {s.cause}</div>
                  )}
                  {failed && s.check !== "download-failed" && (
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
    </div>
  );
}
