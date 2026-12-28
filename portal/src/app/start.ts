import { call, post, statusOf, textOf } from "../api/client.ts";
import { load, signOutPage } from "../api/query.ts";
import { session, signedIn } from "../api/session.ts";
import type { Onboarding } from "../api/types.ts";
import { say } from "../lib/message.ts";
import { replaceHash } from "../lib/route.ts";

const linkMark = "#link=";
const noAnswer = "The broker does not answer.";

/**
 * start opens the portal. A one-time link (#link=code) signs the browser in without the
 * owner key. The code goes out of the address bar.
 */
export async function start() {
  if (!window.location.hash.startsWith(linkMark)) return signedIn();
  const code = window.location.hash.slice(linkMark.length);
  let error = "";
  let refused = false;
  try {
    await post("api/sign-in/link", { code });
  } catch (e) {
    error = statusOf(e) ? textOf(e) : noAnswer;
    refused = statusOf(e) === 401;
  }
  replaceHash("#");
  if (error) {
    // A browser that is signed in does not need the link.
    try {
      await call("api/state");
    } catch {
      return signOutPage(error);
    }
    if (refused) say("This link was used, or it is more than 30 minutes old. You are signed in already.");
  }
  // The link of a new installation opens the onboarding.
  const steps = await call<Onboarding>("api/onboarding").catch(() => null);
  if (steps?.flow) replaceHash("#onboarding");
  const open = session.get().status === "in";
  signedIn();
  if (open) await load();
}

/** signIn signs the browser in with the owner key. It gives the text of the error. */
export async function signIn(key: string): Promise<string> {
  try {
    await post("api/sign-in", { key });
  } catch (e) {
    return statusOf(e) ? textOf(e) : noAnswer;
  }
  signedIn();
  return "";
}

/** signOut ends the session of this browser. */
export async function signOut() {
  try {
    await post("api/sign-out");
    signOutPage();
  } catch (e) {
    if (statusOf(e) === 401) signOutPage();
    else say(`Not done: ${textOf(e)}`);
  }
}

// A link that the owner puts into an open tab of the portal changes only the hash.
window.addEventListener("hashchange", () => {
  if (window.location.hash.startsWith(linkMark)) void start();
});
