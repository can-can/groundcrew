import { type ReactNode, useEffect, useState } from "react";
import { post } from "../api/client.ts";
import { type OnboardingData, useBroker, useConnectors } from "../api/queries.ts";
import { reload } from "../api/query.ts";
import { VersionNote } from "../app/VersionNote.tsx";
import { act } from "../lib/actions.ts";
import { replaceHash } from "../lib/route.ts";
import { coreOpen } from "../lib/steps.ts";
import { Tool, Tools, vanOf } from "./connect.tsx";
import { Done, FaultScreen, GitHub, Program, Run, SignInScreen, Task, Welcome } from "./core.tsx";
import { addressOf, backFrom, coreReady, faultOf, legsOf, type Place, places, stopOf } from "./flow.ts";
import { MacScreen, More, PartScreen } from "./parts.tsx";
import { FlowContext, go } from "./Screen.tsx";
import { World } from "./World.tsx";

const legNames = ["Agent", "Repositories", "First task"];
const legStates = { ok: ": done", now: ": this step", "": "" };

/**
 * Onboarding is the way from a new installation to the first task, and to the first tools:
 * one step on each screen, over one picture that all screens change. parts are the parts
 * of the address after #onboarding.
 */
export function Onboarding({ parts, d, lost }: { parts: string[]; d: OnboardingData; lost: boolean }) {
  const s = useBroker();
  const now = stopOf(parts, d, s);
  const address = addressOf(now);
  useEffect(() => {
    if (window.location.hash !== address) replaceHash(address);
  }, [address]);

  const number = places.indexOf(now.place) * 2 + (now.more ? 1 : 0);
  const [way, setWay] = useState({ number, back: false });
  if (way.number !== number) setWay({ number, back: number < way.number });

  const on = useConnectors("", "connected", coreReady(d) && s.connectors_on !== false);
  const vans = (on.data?.items || []).filter((c) => c.connected && c.way !== "ready").map(vanOf);

  // The portal does not open the onboarding by itself after this.
  const leave = (to: string) => {
    window.location.hash = to;
    if (d.flow)
      void act("onb-leave", () => post("api/onboarding/flow", { open: false }), { after: () => reload("onboarding") });
  };
  const fault = faultOf(now, d, s);
  const screens: Record<Place, () => ReactNode> = {
    welcome: () => <Welcome />,
    program: () => <Program />,
    signin: () => <SignInScreen program={now.id} />,
    github: () => <GitHub />,
    task: () => <Task />,
    run: () => <Run />,
    done: () => <Done leave={leave} />,
    more: () => <More />,
    tools: () => <Tools />,
    tool: () => <Tool service={now.id} more={now.more} />,
    part: () => <PartScreen id={now.id} leave={leave} />,
    mac: () => <MacScreen leave={leave} />,
  };
  const legs = legsOf(now, d);
  const back = backFrom(now, d);
  return (
    <main className="onb" id="onboarding">
      <World />
      <div className="sheet" data-sheet="">
        <div className="top">
          <p className="brand">
            <Mark />
            Groundcrew
          </p>
          <ol className={legs ? "legs" : "legs off"} aria-label="Steps" aria-hidden={!legs}>
            {legNames.map((name, i) => {
              const state = legs?.[i] || "";
              return (
                <li key={name} className={state} aria-current={state === "now" ? "step" : undefined}>
                  {name}
                  <span className="unseen">{legStates[state]}</span>
                </li>
              );
            })}
          </ol>
          <VersionNote />
          {lost && (
            <p className="lost" role="status">
              The broker does not answer. This page tries again.
            </p>
          )}
        </div>
        <div className={way.back ? "stage back" : "stage"}>
          <FlowContext value={{ d, s, vans }}>
            {fault ? <FaultScreen key="fault" step={fault} /> : <Body key={address}>{screens[now.place]()}</Body>}
          </FlowContext>
        </div>
        <div className="foot">
          {back ? (
            <button
              type="button"
              id="onb-back"
              className="lite"
              onClick={(ev) => {
                ev.currentTarget.blur(); // the title of the next screen gets the focus
                go(back);
              }}
            >
              Back
            </button>
          ) : (
            <span />
          )}
          <button
            type="button"
            id="onb-leave"
            className="lite"
            onClick={() => leave(coreOpen(d) ? "#settings/setup" : "#now")}
          >
            {coreReady(d) ? "Open the portal" : "Skip to the portal"}
          </button>
        </div>
      </div>
    </main>
  );
}

/** Body has a new key at each address, so what the person typed goes with its screen. */
const Body = ({ children }: { children: ReactNode }) => children;

/** Mark is the sign of Groundcrew: the two wands of the person who guides a plane. */
const Mark = () => (
  <svg viewBox="0 0 32 32" aria-hidden="true">
    <rect width="32" height="32" rx="7" />
    <path d="M9 24 14 9M23 24 18 9" />
  </svg>
);
