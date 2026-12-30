import { call, post } from "../api/client.ts";
import type { PasskeyView } from "../api/types.ts";

/**
 * isPasskeyHost tells if WebAuthn passkeys are allowed for this origin: ONLY
 * localhost (http or https) or https://<domain> (never an IP address, never
 * non-localhost http).
 */
export function isPasskeyHost(protocol: string, hostname: string): boolean {
  const host = hostname.trim().toLowerCase().replace(/\.$/, "");
  if (!host) return false;
  // IPv4 literal or bracketed/unbracketed IPv6 literal.
  if (/^\d+(\.\d+){3}$/.test(host) || host.includes(":") || host.startsWith("[")) return false;
  if (host === "localhost") return protocol === "http:" || protocol === "https:";
  return protocol === "https:";
}

/** canUsePasskey tells if this browser and address support WebAuthn passkeys. */
export function canUsePasskey(): boolean {
  if (typeof window === "undefined" || typeof navigator === "undefined") return false;
  if (window.isSecureContext === false) return false;
  if (typeof window.PublicKeyCredential === "undefined" || !navigator.credentials) return false;
  return isPasskeyHost(window.location.protocol, window.location.hostname);
}

/** passkeyLabel gives a short platform-aware label for passkey buttons and prompts. */
export function passkeyLabel(ua = typeof navigator !== "undefined" ? navigator.userAgent : ""): {
  button: string;
  offer: string;
} {
  if (/iPhone|iPad/i.test(ua)) return { button: "Face ID", offer: "your Face ID" };
  if (/Macintosh|Mac OS X/i.test(ua)) return { button: "Touch ID", offer: "your fingerprint" };
  return { button: "a passkey", offer: "a passkey" };
}

/** toBytes decodes a base64url string (with or without padding) into an ArrayBuffer. */
export function toBytes(b64url: string): ArrayBuffer {
  const pad = "=".repeat((4 - (b64url.length % 4)) % 4);
  const b64 = (b64url + pad).replace(/-/g, "+").replace(/_/g, "/");
  const bin = atob(b64);
  const out = new Uint8Array(bin.length);
  for (let i = 0; i < bin.length; i++) out[i] = bin.charCodeAt(i);
  return out.buffer;
}

/** fromBytes encodes a buffer to unpadded base64url. */
export function fromBytes(buf: ArrayBuffer): string {
  const bytes = new Uint8Array(buf);
  let bin = "";
  for (let i = 0; i < bytes.length; i++) bin += String.fromCharCode(bytes[i]);
  return btoa(bin).replace(/\+/g, "-").replace(/\//g, "_").replace(/=+$/, "");
}

interface RawDescriptor {
  type: PublicKeyCredentialType;
  id: string;
  transports?: AuthenticatorTransport[];
}

/** prepareCreationOptions converts JSON from go-webauthn into WebAuthn creation options. */
export function prepareCreationOptions(raw: Record<string, unknown>): PublicKeyCredentialCreationOptions {
  const pkc = typeof PublicKeyCredential !== "undefined" ? PublicKeyCredential : undefined;
  const parse = (
    pkc as unknown as { parseCreationOptionsFromJSON?: (v: unknown) => PublicKeyCredentialCreationOptions } | undefined
  )?.parseCreationOptionsFromJSON;
  if (typeof parse === "function") return parse(raw);
  const user = raw.user as Record<string, unknown>;
  const exclude = (raw.excludeCredentials as RawDescriptor[] | undefined) || [];
  return {
    ...raw,
    challenge: toBytes(String(raw.challenge)),
    user: { ...user, id: toBytes(String(user.id)) },
    excludeCredentials: exclude.map((c) => ({ ...c, id: toBytes(c.id) })),
  } as unknown as PublicKeyCredentialCreationOptions;
}

/** prepareRequestOptions converts JSON from go-webauthn into WebAuthn assertion options. */
export function prepareRequestOptions(raw: Record<string, unknown>): PublicKeyCredentialRequestOptions {
  const pkc = typeof PublicKeyCredential !== "undefined" ? PublicKeyCredential : undefined;
  const parse = (
    pkc as unknown as { parseRequestOptionsFromJSON?: (v: unknown) => PublicKeyCredentialRequestOptions } | undefined
  )?.parseRequestOptionsFromJSON;
  if (typeof parse === "function") return parse(raw);
  const allow = (raw.allowCredentials as RawDescriptor[] | undefined) || [];
  return {
    ...raw,
    challenge: toBytes(String(raw.challenge)),
    ...(allow.length ? { allowCredentials: allow.map((c) => ({ ...c, id: toBytes(c.id) })) } : {}),
  } as unknown as PublicKeyCredentialRequestOptions;
}

function serializeCreation(cred: PublicKeyCredential) {
  const resp = cred.response as AuthenticatorAttestationResponse;
  return {
    id: cred.id,
    rawId: fromBytes(cred.rawId),
    type: cred.type,
    authenticatorAttachment: cred.authenticatorAttachment || undefined,
    clientExtensionResults: cred.getClientExtensionResults(),
    response: {
      clientDataJSON: fromBytes(resp.clientDataJSON),
      attestationObject: fromBytes(resp.attestationObject),
      transports: typeof resp.getTransports === "function" ? resp.getTransports() : undefined,
    },
  };
}

function serializeAssertion(cred: PublicKeyCredential) {
  const resp = cred.response as AuthenticatorAssertionResponse;
  return {
    id: cred.id,
    rawId: fromBytes(cred.rawId),
    type: cred.type,
    authenticatorAttachment: cred.authenticatorAttachment || undefined,
    clientExtensionResults: cred.getClientExtensionResults(),
    response: {
      clientDataJSON: fromBytes(resp.clientDataJSON),
      authenticatorData: fromBytes(resp.authenticatorData),
      signature: fromBytes(resp.signature),
      userHandle: resp.userHandle && resp.userHandle.byteLength > 0 ? fromBytes(resp.userHandle) : undefined,
    },
  };
}

interface BeginReply {
  ceremony_id: string;
  publicKey: Record<string, unknown>;
}

/** registerPasskey runs the WebAuthn creation ceremony and stores the public key in the broker. */
export async function registerPasskey(name = ""): Promise<PasskeyView> {
  const begin = await post<BeginReply>("api/passkeys/register/begin", {});
  const publicKey = prepareCreationOptions(begin.publicKey);
  const cred = (await navigator.credentials.create({ publicKey })) as PublicKeyCredential | null;
  if (!cred) throw new Error("The passkey was not created.");
  const done = await post<{ passkey: PasskeyView }>("api/passkeys/register/finish", {
    ceremony_id: begin.ceremony_id,
    name,
    response: serializeCreation(cred),
  });
  return done.passkey;
}

/** signInWithPasskey runs a discoverable WebAuthn login ceremony and starts a 90-day session. */
export async function signInWithPasskey(): Promise<void> {
  const begin = await post<BeginReply>("api/sign-in/passkey/begin", {});
  const publicKey = prepareRequestOptions(begin.publicKey);
  const cred = (await navigator.credentials.get({ publicKey })) as PublicKeyCredential | null;
  if (!cred) throw new Error("No passkey was selected.");
  await post("api/sign-in/passkey/finish", {
    ceremony_id: begin.ceremony_id,
    response: serializeAssertion(cred),
  });
}

/** removePasskey deletes one stored passkey on the broker. */
export const removePasskey = (id: string) => call(`api/passkeys/${encodeURIComponent(id)}`, { method: "DELETE" });
