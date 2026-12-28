import { useState } from "react";
import { post, textOf } from "../../api/client.ts";
import { useBroker, useSessions } from "../../api/queries.ts";
import { signOut } from "../../app/start.ts";
import { act } from "../../lib/actions.ts";
import { ago, date } from "../../lib/format.ts";
import { ActButton, ErrorLine, PostButton, Question } from "../../ui/actions.tsx";
import { Empty, Fault, Section, Tag } from "../../ui/basics.tsx";
import { CommandBox } from "../../ui/output.tsx";

const title = "Browsers that are signed in";
const all = "api/sessions/sign-out-all";
const newLink = "new-link";

/**
 * Browsers is the list of the browsers that are signed in to the portal. The owner signs
 * one browser out, or all, and makes a one-time link for a different browser.
 */
export function Browsers() {
  const s = useBroker();
  const { data: d, error } = useSessions();
  // The link signs a browser in, so it is only on this screen: it goes away with the page.
  const [link, setLink] = useState("");
  if (!d)
    return (
      <Section title={title} className="short">
        {error ? (
          <Fault className="empty error">The broker cannot read the list: {textOf(error)}</Fault>
        ) : (
          <Empty>Reads the list.</Empty>
        )}
      </Section>
    );
  if (d.open)
    return (
      <Section title={title} className="short">
        <Empty>This portal has no owner key (the option --admin-open), so no browser signs in.</Empty>
      </Section>
    );
  const makeLink = () =>
    void act(newLink, () => post<{ url: string }>("api/link"), { after: (r) => setLink(r?.url || "") });
  return (
    <Section title={title} sub="A link from the Docker host signs a browser in" className="short">
      <div>
        {d.sessions.map((b) => {
          const path = `api/sessions/${b.id}/sign-out`;
          return (
            <div className="row" key={b.id}>
              <div>
                <div className="name">{b.browser}</div>
                <div className="sub">
                  {b.current ? "This browser. " : ""}Signed in on {date(b.signed_in)}.
                  {!b.current && ` Last use: ${ago(b.last_use, s.now)}.`}
                </div>
                <ErrorLine id={`b:${path}`} />
              </div>
              {b.current ? (
                <div className="act">
                  <Tag kind="run">Now</Tag>
                  <button type="button" id="sign-out-here" onClick={() => void signOut()}>
                    Sign out
                  </button>
                </div>
              ) : (
                <div>
                  <PostButton path={path} done="The browser is signed out.">
                    Sign out
                  </PostButton>
                </div>
              )}
            </div>
          );
        })}
        <div className="row">
          <div>
            <div className="name">Sign in a different browser</div>
            <div className="sub">A link works one time, for 30 minutes. Open it in the other browser.</div>
            {link && <CommandBox id="copy-link" command={link} what="link" />}
            <ErrorLine id={newLink} />
          </div>
          <div>
            <ActButton id={newLink} onClick={makeLink}>
              {link ? "Make a new link" : "Make a link"}
            </ActButton>
          </div>
        </div>
        <div className="row">
          <div>
            <div className="name">Sign out of all</div>
            <div className="sub">
              Each browser signs in again with a new link, also this one. The commands on the Docker host work as
              before.
            </div>
            <Question
              path={all}
              text="Do you want to sign out of all browsers, also this one?"
              yes="Sign out of all"
              done="All browsers are signed out."
            />
            <ErrorLine id={`b:${all}`} />
          </div>
          <div>
            <PostButton path={all} done="All browsers are signed out." ask>
              Sign out of all
            </PostButton>
          </div>
        </div>
      </div>
    </Section>
  );
}
