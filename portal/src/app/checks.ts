import { client, load } from "../api/query.ts";
import { cardForms } from "../cards/forms.ts";
import { actions, isBusy } from "../lib/actions.ts";
import { message } from "../lib/message.ts";
import { codes, machineForm } from "../pages/machines/work.ts";
import { browser } from "./version.ts";

// What the browser checks (sandbox/pagecheck) use: to read the data at a known time, and to
// look for a secret that must not be in the page.

const stores = { actions, cardForms, codes, machineForm, message };
/** memory gives all that the page keeps outside its elements, as a text. */
const memory = (not?: string) =>
  JSON.stringify([
    Object.entries(stores).map(([name, s]) => (name === not ? "" : s.get())),
    client
      .getQueryCache()
      .getAll()
      .map((q) => q.state.data),
  ]);

const portal = { load, settled: () => !isBusy() && client.isFetching() === 0, memory, browser, client };
declare global {
  interface Window {
    portal: typeof portal;
  }
}
window.portal = portal;
