import { type OnboardingData, useBroker } from "../api/queries.ts";
import { clock, span } from "../lib/format.ts";
import { openNewTask } from "../lib/new-task.ts";
import { href, type PlaceID, places } from "../lib/route.ts";
import { personSteps } from "../lib/steps.ts";
import { useNeeds } from "../pages/now/NowPage.tsx";
import { Icon, Logo } from "../ui/Icon.tsx";
import { signOut } from "./start.ts";

const step = 45; // the height of a place and its gap (styles/shell.css)

type Counts = Partial<Record<PlaceID, number>>;
function useCounts(d: OnboardingData | undefined): Counts {
  const s = useBroker();
  const needs = useNeeds();
  const locked = !!s.lock?.locked;
  return {
    now: locked ? 0 : needs.length,
    tasks: locked ? s.lock?.waits?.length || 0 : s.sandboxes.filter((x) => x.runs.length).length,
    settings: d && personSteps(d),
  };
}

/** Rail is the navigation at the side, and Bottom is the one of a phone. */
export function Rail({ place, d, lost }: { place: PlaceID; d: OnboardingData | undefined; lost: number }) {
  const s = useBroker();
  const counts = useCounts(d);
  const at = places.findIndex(([id]) => id === place);
  return (
    <aside className="rail">
      <a className="brand" href={href("now")}>
        <Logo />
        Groundcrew
      </a>
      <button type="button" className="new-task" id="new-task" onClick={openNewTask}>
        <Icon name="plus" />
        New task
      </button>
      <nav className="places" aria-label="Pages">
        <span className="pill" style={{ transform: `translateY(${at * step}px)` }} />
        {places.map(([id, name]) => (
          <a key={id} href={href(id)} aria-current={id === place ? "page" : undefined}>
            <Icon name={id} />
            <span>{name}</span>
            {!!counts[id] && (
              <span className={`n${id === "now" ? " you" : ""}`} key={counts[id]}>
                {counts[id]}
              </span>
            )}
          </a>
        ))}
      </nav>
      <div className="railfoot">
        <b>
          <i className={`dot${lost ? " bad" : s.lock?.locked ? " wait" : ""}`} />
          {lost ? "The broker does not answer" : s.lock?.locked ? "The broker is locked" : "The broker works"}
        </b>
        <span>
          {lost
            ? `This data is from ${clock(new Date(lost).toISOString())}.`
            : `Build ${s.version || "unknown"}, ${span(s.started, s.now)}`}
        </span>
        <a id="add-device-link" href={href("settings", "browsers", "add")}>
          Add a device
        </a>
        <button type="button" id="sign-out" onClick={() => void signOut()}>
          Sign out
        </button>
      </div>
    </aside>
  );
}
export function Bottom({ place, d }: { place: PlaceID; d: OnboardingData | undefined }) {
  const counts = useCounts(d);
  return (
    <nav className="bottom" aria-label="Pages">
      {places.map(([id, , name]) => (
        <a key={id} href={href(id)} aria-current={id === place ? "page" : undefined}>
          <Icon name={id} />
          {name}
          {!!counts[id] && <span className="n">{counts[id]}</span>}
        </a>
      ))}
    </nav>
  );
}
