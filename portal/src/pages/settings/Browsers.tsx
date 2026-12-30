import { useCallback, useEffect, useRef, useState } from "react";
import { post, textOf } from "../../api/client.ts";
import { useBroker, useSessions } from "../../api/queries.ts";
import { reload } from "../../api/query.ts";
import type { BrowserSession, PairCheck, QRLink } from "../../api/types.ts";
import { signOut } from "../../app/start.ts";
import { act, clearError } from "../../lib/actions.ts";
import { ago, date } from "../../lib/format.ts";
import { say } from "../../lib/message.ts";
import { canUsePasskey, registerPasskey, removePasskey } from "../../lib/passkey.ts";
import { href, replaceHash } from "../../lib/route.ts";
import { ActButton, ErrorLine, PostButton, Question } from "../../ui/actions.tsx";
import { Empty, Fault, Section, Tag } from "../../ui/basics.tsx";
import { Icon } from "../../ui/Icon.tsx";
import { CommandBox } from "../../ui/output.tsx";

const title = "Browsers that are signed in";
const all = "api/sessions/sign-out-all";
const addPasskeyAct = "add-passkey";
const checkCodeAct = "check-device-code";
const permitAct = "permit-device";
const refuseAct = "refuse-device";
const networkOpenAct = "network-open";
const networkCloseAct = "network-close";

function methodSuffix(b: BrowserSession): string {
  const how: Record<string, string> = {
    scan: "with a scan",
    code: "with a code",
    passkey: "with a passkey",
    link: "with a link",
  };
  const parts: string[] = [];
  if (b.method && how[b.method]) parts.push(how[b.method]);
  if (b.from && (b.method === "scan" || b.method === "code")) parts.push(`from ${b.from}`);
  return parts.length ? `, ${parts.join(", ")}` : "";
}

function addressSuffix(b: BrowserSession): string {
  if (!b.address) return "";
  try {
    const u = new URL(b.address);
    if (u.origin === window.location.origin) return "";
    return `, at ${u.host}`;
  } catch {
    return "";
  }
}

/**
 * Browsers manages signed-in browsers, adding a phone or second computer (QR code or
 * 6-character code), home-network access, and WebAuthn passkeys.
 */
export function Browsers({ openAdd = false }: { openAdd?: boolean }) {
  const s = useBroker();
  const [adding, setAdding] = useState(openAdd);
  const { data: d, error } = useSessions(adding);
  const [qr, setQR] = useState<QRLink | null>(null);
  const [qrError, setQRError] = useState("");
  const [qrLoading, setQRLoading] = useState(false);
  const [typed, setTyped] = useState("");
  const [pending, setPending] = useState<PairCheck | null>(null);
  const prevIDs = useRef<Set<string> | null>(null);

  useEffect(() => {
    if (openAdd) setAdding(true);
  }, [openAdd]);

  const qrBase = d?.network?.qr_url_base || "";
  const networkOpen = !!d?.network?.open;
  const networkWork = d?.network?.work || null;

  const fetchQR = useCallback(async () => {
    setQRLoading(true);
    setQRError("");
    try {
      const res = await post<QRLink>("api/link", { ttl: "5m", method: "scan", qr: true });
      setQR(res);
    } catch (e) {
      setQR(null);
      setQRError(textOf(e));
    } finally {
      setQRLoading(false);
    }
  }, []);

  // Generate a 5-minute QR link whenever the Add a device panel opens on a reachable portal.
  useEffect(() => {
    if (!adding || !qrBase || d?.open) {
      setQR(null);
      setQRError("");
      return;
    }
    void fetchQR();
  }, [adding, qrBase, d?.open, fetchQR]);

  // Notice when a phone scans the QR code and signs in while the panel is open.
  useEffect(() => {
    if (!d || d.open) return;
    const ids = new Set(d.sessions.map((x) => x.id));
    if (adding && prevIDs.current) {
      const arrived = d.sessions.find((x) => !x.current && !prevIDs.current?.has(x.id));
      if (arrived) {
        say(`${arrived.browser} is signed in.`);
        setAdding(false);
        setPending(null);
        setTyped("");
        if (window.location.hash === href("settings", "browsers", "add")) {
          replaceHash(href("settings", "browsers"));
        }
      }
    }
    prevIDs.current = ids;
  }, [d, adding]);

  const closeAdd = () => {
    setAdding(false);
    setPending(null);
    setTyped("");
    clearError(checkCodeAct);
    clearError(permitAct);
    if (window.location.hash === href("settings", "browsers", "add")) {
      replaceHash(href("settings", "browsers"));
    }
  };

  if (!d) {
    return (
      <Section title={title} className="short">
        {error ? (
          <Fault className="empty error">The broker cannot read the list: {textOf(error)}</Fault>
        ) : (
          <Empty>Reads the list.</Empty>
        )}
      </Section>
    );
  }
  if (d.open) {
    return (
      <Section title={title} className="short">
        <Empty>This portal has --admin-open, so no browser signs in.</Empty>
      </Section>
    );
  }

  const passkeys = d.passkeys || [];
  const network = d.network;
  const passkeyHere = canUsePasskey() && !!d.passkey_eligible;

  const checkCode = () => {
    const code = typed.trim();
    if (!code) return;
    void act(checkCodeAct, () => post<PairCheck>("api/sign-in/requests/check", { code }), {
      after: (res) => {
        if (res) setPending({ ...res, code: res.code || code });
      },
    });
  };

  const permit = () => {
    if (!pending?.code) return;
    const code = pending.code;
    void act(permitAct, () => post<PairCheck>("api/sign-in/requests/permit", { code }), {
      done: (res) => `${res?.browser || pending.browser} is signed in.`,
      after: async () => {
        setPending(null);
        setTyped("");
        setAdding(false);
        if (window.location.hash === href("settings", "browsers", "add")) {
          replaceHash(href("settings", "browsers"));
        }
        await reload("sessions");
      },
    });
  };

  const refuse = () => {
    if (!pending?.code) return;
    const code = pending.code;
    void act(refuseAct, () => post("api/sign-in/requests/refuse", { code }), {
      done: "Refused.",
      after: () => {
        setPending(null);
        setTyped("");
      },
    });
  };

  const toggleNetwork = (open: boolean) => {
    const id = open ? networkOpenAct : networkCloseAct;
    void act(id, () => post("api/network", { open }), {
      done: open
        ? "Opening the portal in your home network. The tasks continue."
        : "Closing home network access. The tasks continue.",
      after: () => reload("sessions"),
    });
  };

  const copyQRLink = async () => {
    if (!qr?.url) return;
    try {
      await navigator.clipboard.writeText(qr.url);
      say("Copied the link.");
    } catch {
      say("Copy the link from the box.");
    }
  };

  const addPasskey = () =>
    void act(addPasskeyAct, () => registerPasskey(), {
      done: "Done. The next time, use your passkey.",
      after: () => reload("sessions"),
    });

  const deletePasskey = (id: string) =>
    void act(`pk-del-${id}`, () => removePasskey(id), {
      done: "The passkey is removed.",
      after: () => reload("sessions"),
    });

  return (
    <>
      {adding && (
        <section className="adddev" id="add-device-panel">
          <div className="head">
            <h2>Add a device</h2>
            <span className="sub" />
            <button type="button" id="close-add-device" onClick={closeAdd}>
              Close
            </button>
          </div>

          {networkWork?.state === "running" ? (
            <div className="block">
              <p className="sub wait">
                <i className="spin" aria-hidden="true" />
                {networkWork.text || "Updating the network setting. The tasks continue."}
              </p>
            </div>
          ) : qrBase ? (
            <div className="block qrrow" id="qr-box">
              {qr?.qr ? (
                <img className="qr" src={qr.qr} alt="QR code to sign in" width={160} height={160} />
              ) : (
                <div className="qr qr-empty">{qrLoading ? "Making code..." : "No QR"}</div>
              )}
              <div>
                <div className="name">Phone: scan this code</div>
                <div className="sub">Use the camera. It signs the phone in one time, in the next 5 minutes.</div>
                <div className="sub qr-addr">
                  Address: <code>{qr?.address || qrBase}</code>
                </div>
                {qrError && <Fault>{qrError}</Fault>}
                <div className="bar qr-actions">
                  <button type="button" id="copy-qr-link" disabled={!qr?.url} onClick={() => void copyQRLink()}>
                    Copy the link
                  </button>
                  <button type="button" id="refresh-qr" disabled={qrLoading} onClick={() => void fetchQR()}>
                    New code
                  </button>
                </div>
              </div>
            </div>
          ) : (
            <div className="block" id="local-only-box">
              <div className="name">This portal opens only on this computer</div>
              <div className="sub local-only-lead">A phone cannot reach it yet. Select this one time:</div>
              <div className="choice">
                <div className="name">My home network</div>
                {network?.one_container ? (
                  <>
                    <div className="sub">
                      This container sets its ports in <code>docker run</code>. Run this one time on the Docker host (it
                      uses <b>http</b>; do not use it in a shared network):
                    </div>
                    <CommandBox id="copy-docker-run" command={network.docker_run || ""} />
                  </>
                ) : (
                  <>
                    <div className="sub">
                      Devices in the same network get the sign-in page. It is <b>http</b>: a person who can read the
                      traffic of this network can take over a session. Do not use it in a shared network.
                    </div>
                    {network?.helper ? (
                      <ActButton id={networkOpenAct} className="main" onClick={() => toggleNetwork(true)}>
                        Open it in my home network
                      </ActButton>
                    ) : (
                      <CommandBox id="copy-network-open" command={network?.command || "groundcrew network open"} />
                    )}
                    {networkWork?.state === "failed" && <Fault>{networkWork.text}</Fault>}
                    <ErrorLine id={networkOpenAct} />
                  </>
                )}
              </div>
              <div className="choice">
                <div className="name">An address with https</div>
                <div className="sub">
                  You have a reverse proxy or a private network, for example Tailscale? Open the portal there.
                  Groundcrew then uses that address.
                </div>
              </div>
            </div>
          )}

          {pending ? (
            <div className="block">
              <div className="askok" id="confirm-device">
                <div>
                  <div className="name">{pending.browser} wants to sign in</div>
                  <div className="sub">
                    {pending.address ? (
                      <>
                        At <code>{pending.address}</code>.{" "}
                      </>
                    ) : null}
                    Is this device in front of you? It gets full control of this portal.
                  </div>
                  <ErrorLine id={permitAct} />
                  <ErrorLine id={refuseAct} />
                </div>
                <div className="bar">
                  <ActButton id={permitAct} className="main" onClick={permit}>
                    Permit
                  </ActButton>
                  <ActButton id={refuseAct} onClick={refuse}>
                    Refuse
                  </ActButton>
                </div>
              </div>
            </div>
          ) : (
            <div className="block">
              <div className="name">Computer, or a different address: type its code</div>
              <div className="sub">Open the portal there. Its sign-in page shows a code.</div>
              <form
                className="bar code-bar"
                onSubmit={(ev) => {
                  ev.preventDefault();
                  checkCode();
                }}
              >
                <input
                  id="device-code"
                  className="field codefield"
                  value={typed}
                  onChange={(ev) => {
                    setTyped(ev.target.value);
                    clearError(checkCodeAct);
                  }}
                  placeholder="K4T 9MX"
                  maxLength={7}
                  autoComplete="off"
                  aria-label="Code of the new device"
                />
                <ActButton id={checkCodeAct} submit className="main">
                  Continue
                </ActButton>
              </form>
              <ErrorLine id={checkCodeAct} />
            </div>
          )}
        </section>
      )}

      <Section
        title={title}
        sub="A browser stays signed in while you use it (90 days idle)"
        className="short"
        end={
          !adding && (
            <button type="button" id="add-device" className="main" onClick={() => setAdding(true)}>
              <Icon name="plus" />
              Add a device
            </button>
          )
        }
      >
        <div>
          {d.sessions.map((b) => {
            const path = `api/sessions/${b.id}/sign-out`;
            return (
              <div className="row" key={b.id}>
                <div>
                  <div className="name">
                    {b.browser}
                    {addressSuffix(b)}
                  </div>
                  <div className="sub">
                    {b.current ? "This browser. " : ""}Signed in on {date(b.signed_in)}
                    {methodSuffix(b)}.{!b.current && ` Last use: ${ago(b.last_use, s.now)}.`}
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

          {networkOpen && !network?.one_container && (
            <div className="row" id="home-network-row">
              <div>
                <div className="name">Home network access</div>
                <div className="sub">
                  Devices in your home network can reach the sign-in page over http.
                  {networkWork?.state === "running" && ` ${networkWork.text || "Updating..."}`}
                </div>
                {!network?.helper && <CommandBox id="copy-network-close" command={network?.command || ""} />}
                <ErrorLine id={networkCloseAct} />
              </div>
              {network?.helper && (
                <div>
                  <ActButton
                    id={networkCloseAct}
                    disabled={networkWork?.state === "running"}
                    onClick={() => toggleNetwork(false)}
                  >
                    Close home network
                  </ActButton>
                </div>
              )}
            </div>
          )}

          <div className="row">
            <div>
              <div className="name">Sign out of all</div>
              <div className="sub">All browsers and all passkeys. Each one signs in again.</div>
              <Question
                path={all}
                text="Do you want to sign out of all browsers and remove all passkeys, also this one?"
                yes="Sign out of all"
                done="All browsers and passkeys are signed out."
              />
              <ErrorLine id={`b:${all}`} />
            </div>
            <div>
              <PostButton path={all} done="All browsers and passkeys are signed out." ask>
                Sign out of all
              </PostButton>
            </div>
          </div>
        </div>
      </Section>

      <Section
        title="Passkeys"
        sub="Face ID, Touch ID or a security key"
        className="short"
        end={
          passkeyHere && (
            <ActButton id={addPasskeyAct} onClick={addPasskey}>
              <Icon name="plus" />
              Add a passkey
            </ActButton>
          )
        }
      >
        <div>
          <ErrorLine id={addPasskeyAct} />
          {passkeys.map((pk) => {
            const actId = `pk-del-${pk.id}`;
            return (
              <div className="row" key={pk.id}>
                <div>
                  <div className="name">{pk.name}</div>
                  <div className="sub">
                    For <code>{pk.rp_id}</code>. Added on {date(pk.added)}.
                    {pk.last_use ? ` Last use: ${ago(pk.last_use, s.now)}.` : ""}
                  </div>
                  <ErrorLine id={actId} />
                </div>
                <div>
                  <ActButton id={actId} onClick={() => deletePasskey(pk.id)}>
                    Remove
                  </ActButton>
                </div>
              </div>
            );
          })}
          {!passkeys.length && (
            <Empty>
              {passkeyHere
                ? "No passkey yet. Add one to sign in on this address without another browser or a terminal."
                : "Passkeys work only on localhost or an https address."}
            </Empty>
          )}
        </div>
      </Section>
    </>
  );
}
