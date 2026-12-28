import type { ReactElement } from "react";
import type { Card, Platform, Step } from "../../api/types.ts";
import { awayText, CardBody, cardHasBody, cardLook } from "../../cards/CardBody.tsx";
import { cardsOf, inForm } from "../../cards/forms.ts";
import { isOpen, partSteps, stepOf } from "../../lib/steps.ts";
import { StepRow, stepLook } from "../../ui/StepRow.tsx";
import type { SetupData } from "./parts.ts";

// The rows of a task platform on the page Setup: one for each card.

function CardRow({ platform: p, card, first }: { platform: Platform; card: Card; first: boolean }) {
  const open = card.state !== "done" && card.state !== "skipped";
  return (
    <StepRow
      id={`${p.name}_${card.id}`}
      name={card.title}
      doer={card.who === "person" ? "You" : "Groundcrew"}
      look={cardLook(card, open && first)}
      now={open && (first || card.state === "failed") && card.state !== "running"}
    >
      {cardHasBody(card) && <CardBody platform={p} card={card} smallChange />}
    </StepRow>
  );
}

/** platformRows gives all cards, or the one failed step when the platform does not answer. */
export function platformRows(p: Platform): ReactElement[] {
  if (!p.connected)
    return [
      <StepRow
        key="away"
        id={p.name}
        name={p.title}
        doer="Groundcrew"
        look={stepLook("failed")}
        now
        subs={[
          <span key="error" className="error">
            {awayText(p)}
          </span>,
        ]}
      />,
    ];
  const cards = cardsOf(p);
  const first = cards.find((c) => c.state !== "done" && c.state !== "skipped");
  return cards.map((c) => <CardRow key={c.id} platform={p} card={c} first={c === first} />);
}

/** openRows gives the rows of the part. A complete part has only its own row, but a form stays open. */
export function openRows(p: Platform, { d }: SetupData): ReactElement[] {
  const st = stepOf(d, p.name);
  const steps = partSteps(d, p.name).filter((x) => x !== st);
  const works = cardsOf(p).some((c) => inForm(p, c));
  if (p.connected && !steps.length && st?.source === "file") return [];
  if (p.connected && steps.length > 0 && !steps.some(isOpen) && !works) return [];
  return platformRows(p);
}

/** platformSubs gives the lines below the name of the part. */
export function platformSubs(p: Platform, st: Step, others: Step[]) {
  const done = others.filter((x) => x.state === "done");
  if (others.some(isOpen)) return [st.detail, `${done.length} of ${others.length} steps are done`];
  const skipped = others
    .filter((x) => x.state === "skipped")
    .map((x) => cardsOf(p).find((c) => c.id === x.id.slice(p.name.length + 1))?.title)
    .filter(Boolean);
  return [
    st.detail,
    done
      .map((x) => x.detail)
      .filter(Boolean)
      .join(" "),
    skipped.length > 0 && `Skipped: ${skipped.join(", ")}. You can start this in Task platforms.`,
  ];
}

/** platformHeld: the platform has saved values, so the person cannot say "Not now" here. */
export const platformHeld = (p: Platform) =>
  cardsOf(p).some((c) => !!c.fields?.length && (c.state === "done" || (c.state === "failed" && !!c.rev)));
