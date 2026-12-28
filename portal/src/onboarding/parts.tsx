import type { ReactNode } from "react";
import { enc, post } from "../api/client.ts";
import { useMachines, usePlatforms } from "../api/queries.ts";
import type { Step } from "../api/types.ts";
import { addID, canAdd, NotAdded, terminalText, Working } from "../cards/Adapter.tsx";
import { awayText, CardBody } from "../cards/CardBody.tsx";
import { cardID, cardsOf, hasForm } from "../cards/forms.ts";
import { act } from "../lib/actions.ts";
import { isClosed, isOpen, optionalPartIDs, partSteps, stepOf } from "../lib/steps.ts";
import { useStore } from "../lib/store.ts";
import { JoinBox } from "../pages/machines/JoinBox.tsx";
import { FailedCheck, MachineFilm } from "../pages/machines/MachineCheck.tsx";
import { MachineForm } from "../pages/machines/MachineForm.tsx";
import { stepNames } from "../pages/machines/machines.ts";
import { codes } from "../pages/machines/work.ts";
import { type Part, partOf, type SetupData, setupMac } from "../pages/setup/parts.ts";
import { CommandBox } from "../ui/output.tsx";
import { stop } from "./flow.ts";
import { Big, BigAct, Choice, ErrorLine, go, Lite, Marks, Note, Screen, useFlow, useGo, Waits } from "./Screen.tsx";

// The screens after the first task: what else to connect, a task platform, and a Mac.

function useSetup(): { data: SetupData; first: boolean } {
  const { d, s } = useFlow();
  const platforms = usePlatforms();
  const machines = useMachines();
  return {
    data: { d, s, platforms: platforms.data, machines: machines.data },
    first: platforms.first || machines.first,
  };
}
const macID = "macos";
const yesID = (id: string) => `onb-yes-${id}`;
const placeOf = (id: string) => (id === macID ? stop("mac") : stop("part", id));

/** useChoose gives the action that says yes to a part and opens its first screen. */
function useChoose() {
  const goOn = useGo();
  return (id: string) =>
    void act(yesID(id), () => post("api/onboarding/parts", { part: id, choice: "yes" })).then(
      (good) => good && goOn(placeOf(id)),
    );
}

export function More() {
  const { d, s, vans } = useFlow();
  const { data } = useSetup();
  const choose = useChoose();
  const ids = [
    ...new Set([...(data.platforms || []).map((p) => p.name), ...optionalPartIDs(d).filter((id) => id !== macID)]),
  ];
  const parts = ids.map((id) => partOf(id, data)).filter((p): p is Part => !!p);
  const mac = !!stepOf(d, macID) || !!d.mac;
  const open = (id: string) => {
    const st = stepOf(d, id);
    // The next screen has the button that adds the adapter.
    return notChosen(st) && !canAdd(st) ? choose(id) : go(placeOf(id));
  };
  const text = (id: string, what: string) => {
    const [own, ...steps] = partSteps(d, id);
    if (!own || own.state === "ask" || own.state === "skipped") return what;
    if (steps.some((st) => st.state === "failed") || own.state === "failed")
      return <span className="fault">A step failed</span>;
    if (steps.some((st) => st.id === `${id}_add` && st.state === "running")) return "Groundcrew adds the adapter";
    const left = steps.filter((st) => !isClosed(st)).length;
    return left ? `${left} of ${steps.length} steps are open` : <span className="good">Connected</span>;
  };
  return (
    <Screen title="What else do you want to connect?" view="far">
      <p>All of this can wait. You find it in the portal.</p>
      <div className="choices">
        {s.connectors_on !== false && (
          <Choice
            id="onb-tools"
            icon="plug"
            colour="#12694a"
            name="Connectors"
            text={
              vans.length ? (
                <span className="good">
                  {vans.length === 1 ? "1 service is" : `${vans.length} services are`} connected
                </span>
              ) : (
                "Linear, Notion and many other services"
              )
            }
            onClick={() => go(stop("tools"))}
          />
        )}
        {parts.map((p) => (
          <Choice
            key={p.id}
            id={yesID(p.id)}
            icon="list"
            colour="#3d5f8f"
            name={p.kind === "add" ? p.title : p.name}
            text={text(p.id, "Its tasks run in Groundcrew")}
            onClick={() => open(p.id)}
          />
        ))}
        {mac && (
          <Choice
            id={yesID(macID)}
            icon="mac"
            colour="#3d7f99"
            name="A Mac"
            text={text(macID, "Agents test iPhone and iPad apps")}
            onClick={() => open(macID)}
          />
        )}
      </div>
      {[...parts.map((p) => p.id), macID].map((id) => (
        <ErrorLine key={id} id={yesID(id)} />
      ))}
    </Screen>
  );
}

/** Ends are the two buttons when a part is complete. */
const Ends = ({ leave }: { leave: (to: string) => void }) => (
  <div className="acts">
    <Big id="onb-next-task" onClick={() => leave("#now/new")}>
      Open the portal
    </Big>
    <Lite id="onb-more" onClick={() => go(stop("more"))}>
      Connect more
    </Lite>
  </div>
);
/** Question is there when the person opens the address of a part before the choice. */
function Question({ part, view }: { part: Part; view: "far" | "hangar" }) {
  const choose = useChoose();
  return (
    <Screen key="question" title={part.kind === "add" ? `Add the ${part.name}` : part.yes} view={view}>
      <p>{part.text}</p>
      <BigAct id={yesID(part.id)} onClick={() => choose(part.id)}>
        {part.yes}
      </BigAct>
      <ErrorLine id={yesID(part.id)} />
    </Screen>
  );
}
const Reads = () => (
  <Screen key="reads" title="Connect more" view="far">
    <Waits>Reads the settings</Waits>
  </Screen>
);
const notChosen = (st: Step | undefined) => !st || st.state === "ask" || st.state === "skipped";

/** AddScreen adds the adapter of a task platform: one click, the progress, then its first card comes. */
function AddScreen({ part }: { part: Part & { kind: "add" } }) {
  const { d } = useFlow();
  const st = stepOf(d, part.id);
  const step = notChosen(st) ? undefined : part.step;
  const id = addID(part.id);
  const title = `Add the ${part.name}`;
  const add = (text: string) => (
    <>
      <BigAct id={id} onClick={() => void act(id, () => post(`api/platforms/${enc(part.id)}/adapter`))}>
        {text}
      </BigAct>
      <ErrorLine id={id} />
    </>
  );
  if (step?.state === "running")
    return (
      <Screen key="adds" title="Groundcrew adds the adapter" view="far">
        <Working step={step} />
        <Waits>This screen continues when the adapter answers.</Waits>
      </Screen>
    );
  if (!step && !canAdd(st)) return <Question part={part} view="far" />;
  const failed = step?.state === "failed";
  return (
    <Screen key={failed ? "failed" : "add"} title={failed ? "The adapter is not added" : title} view="far">
      {failed ? <NotAdded name={part.id} step={step} /> : <p>{part.text}</p>}
      {!step || canAdd(step) ? (
        add(failed ? "Try again" : part.yes)
      ) : (
        <>
          <p>{terminalText(step.do)}</p>
          <CommandBox id="onb-copy" command={step.do || ""} />
          <Waits>This screen continues when the command ends.</Waits>
        </>
      )}
    </Screen>
  );
}

/** PartScreen shows the first open card of a task platform. One card is one screen. */
export function PartScreen({ id, leave }: { id: string; leave: (to: string) => void }) {
  const { d } = useFlow();
  const { data, first } = useSetup();
  const part = partOf(id, data);
  if (!part) return first ? <Reads /> : <More />;
  const st = stepOf(d, id);
  if (part.kind === "add") return <AddScreen part={part} />;
  if (notChosen(st)) return <Question part={part} view="far" />;
  if (part.kind !== "platform") return <Reads />;
  const p = part.platform;
  if (!p.connected)
    return (
      <Screen key="away" title={`${p.title} does not answer`} view="far">
        <p>{awayText(p)}</p>
        <Waits>This screen continues when it answers.</Waits>
      </Screen>
    );
  const cards = cardsOf(p);
  const n = cards.findIndex((c) => c.state !== "done" && c.state !== "skipped");
  const card = cards[n];
  if (!card)
    return (
      <Screen key="done" title={`${p.title} is connected`} look="good" view="far">
        <p>Its tasks run in Groundcrew now. The page Settings has all its values.</p>
        <Ends leave={leave} />
      </Screen>
    );
  const waits = card.state === "running" || (card.who !== "person" && card.state !== "failed");
  const field = hasForm(card) && card.fields?.[0];
  return (
    <Screen key={card.id} title={card.title} view="far" first={field ? cardID(p, card, field.id) : ""}>
      <Note>
        {p.title}: step {n + 1} of {cards.length}
      </Note>
      <div className="own">
        <CardBody platform={p} card={card} />
      </div>
      {waits && <Waits>Groundcrew does this step. There is no step for you.</Waits>}
    </Screen>
  );
}

const after = ["mac_online", "mac_image", "mac_first_job", "mac_first_test"];

/** MacScreen joins a Mac: its name, the command, and then what Groundcrew does alone. */
export function MacScreen({ leave }: { leave: (to: string) => void }) {
  const { d } = useFlow();
  const { data, first } = useSetup();
  const shown = useStore(codes);
  const part = partOf(macID, data);
  const st = stepOf(d, macID);
  if (first || !part) return <Reads />;
  if (notChosen(st)) return <Question part={part} view="hangar" />;
  const m = setupMac(data);
  const steps = partSteps(d, macID).filter((x) => x !== st);
  const open = steps.find(isOpen);
  const machines = data.machines;
  const own = (title: string, key: string, children: ReactNode, door = false) => (
    <Screen key={key} title={title} view="hangar" shows={{ door }}>
      {children}
    </Screen>
  );
  if (open?.id === "mac_added")
    return own(
      m ? `Which agents can use ${m.name}?` : "Which Mac?",
      "form",
      <>
        <p>
          You need an Apple silicon Mac with Tart and 150 GB of free disk space. The next screen has the one command
          that you run there.
        </p>
        <div className="own">
          <MachineForm machine={m && machines ? m : null} needed />
        </div>
      </>,
    );
  if (open?.id === "mac_agent" && m)
    return own(
      "Run this command on the Mac",
      "join",
      <>
        <p>It connects the Mac to Groundcrew. Run it as the user who will own the virtual machines.</p>
        <div className="own">{machines && <JoinBox machine={m} main={!shown[m.name]?.command} />}</div>
        <Waits>Groundcrew waits for the Mac</Waits>
      </>,
    );
  if (open?.state === "failed" && m)
    return own(
      `${stepNames[open.id] || "A step"}: failed`,
      `fault-${open.id}`,
      <>
        <p>{open.detail}</p>
        <div className="own">
          <FailedCheck machine={m} step={open} main />
        </div>
      </>,
      true,
    );
  if (!open)
    return own(
      "The Mac is ready",
      "ready",
      <>
        <p>Agents can test apps on it now.</p>
        {m && <MachineFilm machine={m} />}
        <Ends leave={leave} />
      </>,
      true,
    );
  const list = after.map((id) => steps.find((x) => x.id === id)).filter((x): x is Step => !!x);
  const done = list.findIndex(isOpen);
  return own(
    "The Mac is connected",
    "works",
    <>
      <p>It does the rest alone. You can close this page. The page Setup tells you when it is done.</p>
      <Marks
        of={list.map((x) => stepNames[x.id])}
        done={done}
        ends={list.map((x) => (x.id === "mac_image" && isOpen(x) ? "One hour or more" : ""))}
      />
      <Ends leave={leave} />
    </>,
    true,
  );
}
