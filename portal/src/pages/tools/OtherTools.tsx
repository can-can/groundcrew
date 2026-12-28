import { useBroker } from "../../api/queries.ts";
import type { BrokerState } from "../../api/types.ts";
import { ago } from "../../lib/format.ts";
import { TaskTitle } from "../../rows/labels.tsx";
import { ActButton, PostButton, Question } from "../../ui/actions.tsx";
import { Section, ShortRow, Tag } from "../../ui/basics.tsx";
import { connect } from "../access/LoginRow.tsx";

/** OtherTools has the tools that are not services of the connector. */
export function OtherTools() {
  const s = useBroker();
  const lim = s.audio_limit;
  return (
    <Section title="Other tools for agents" className="short">
      <div>
        <ShortRow
          name="Audio"
          sub={
            !s.audio_on ? "No key in the settings" : s.audio.length ? "Use by these issues:" : "No use by these issues"
          }
        >
          <Tag kind={s.audio_on ? "run" : ""}>{s.audio_on ? "On" : "Off"}</Tag>
        </ShortRow>
        {s.audio.map((a) => (
          <ShortRow
            key={a.label.issue_id || a.label.task || a.label.kind}
            className="sub-row"
            name={<TaskTitle label={a.label} />}
            sub={`${a.used.voice_chars.toLocaleString()} of ${lim.voice_chars.toLocaleString()} voice characters, ${a.used.sounds} of ${lim.sounds} sounds, ${a.used.music} of ${lim.music} music`}
          />
        ))}
        <ShortRow name="Test accounts" sub={s.test_accounts.join(", ") || "No token in the settings"}>
          <Tag kind={s.test_accounts.length ? "run" : ""}>{s.test_accounts.length ? "On" : "None"}</Tag>
        </ShortRow>
        <MobbinRow mobbin={s.mobbin} now={s.now} />
      </div>
    </Section>
  );
}

function MobbinRow({ mobbin: m, now }: { mobbin: BrokerState["mobbin"]; now: string }) {
  const here = m.page_url === window.location.origin;
  const off = "api/mobbin/disconnect";
  const elsewhere = (m.state === "none" || m.state === "ended") && !here;
  const text = {
    off: "No agent in the settings",
    ok: `Agents can search other products${m.connected ? `. Connected ${ago(m.connected, now)}` : ""}`,
    none: "Sign in, so that agents can search other products.",
    ended: "The sign-in ended. Connect again.",
  }[m.state];
  return (
    <div className="row">
      <div>
        <div className="name">Mobbin</div>
        <div className="sub">{text}</div>
        {m.error && <div className="sub error">{m.error}</div>}
        {elsewhere && <div className="sub">To connect, open {m.page_url} on the Mac.</div>}
      </div>
      {m.state === "off" ? (
        <Tag>Off</Tag>
      ) : m.state === "ok" ? (
        <div className="act">
          <PostButton path={off} done="Mobbin is disconnected." ask>
            Disconnect
          </PostButton>
        </div>
      ) : elsewhere ? (
        <Tag kind={m.state === "ended" ? "bad" : "wait"}>{m.state === "ended" ? "Ended" : "Not connected"}</Tag>
      ) : (
        <div className="act">
          <ActButton
            id="mobbin-connect"
            className="main"
            onClick={() => void connect("mobbin-connect", "api/mobbin/connect")}
          >
            Connect
          </ActButton>
        </div>
      )}
      <Question
        path={off}
        text="Disconnect Mobbin? Agents continue without it until you connect again."
        yes="Disconnect"
        done="Mobbin is disconnected."
      />
    </div>
  );
}
