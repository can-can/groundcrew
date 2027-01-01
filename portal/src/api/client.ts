import { createStore } from "../lib/store.ts";

/** ApiError is an answer of the broker that is not good. field: the field of the form with the bad value. */
export class ApiError extends Error {
  status: number;
  field?: string;
  data?: Record<string, unknown>;
  constructor(message: string, status: number, field?: string, data?: Record<string, unknown>) {
    super(message);
    this.status = status;
    this.field = field;
    this.data = data;
  }
}

/** statusOf gives the status of an answer, and 0 when the broker gave no answer. */
export const statusOf = (e: unknown) => (e instanceof ApiError ? e.status : 0);
export const textOf = (e: unknown) => (e instanceof Error ? e.message : String(e));

/** newVersion: the broker has a different version than the one that gave this page. */
export const newVersion = createStore(false);

interface Options {
  method?: "GET" | "POST" | "DELETE";
  body?: unknown;
}

/**
 * dataOf reads the data of an answer. A request that the broker accepted can have no data.
 * undefined: the connection ended in the middle of the answer, so there is no data to show.
 */
async function dataOf(r: Response) {
  try {
    const text = await r.text();
    return text ? JSON.parse(text) : {};
  } catch {
    return undefined;
  }
}

/**
 * call sends a request to the broker. A body makes it a POST. The header tells the
 * broker that the request is from this page: a different site cannot send it.
 */
export async function call<T = unknown>(path: string, { method, body }: Options = {}): Promise<T> {
  const how = method || (body === undefined ? "GET" : "POST");
  if (how !== "GET" && newVersion.get()) throw new ApiError("Groundcrew has a new version. Reload the page.", 412);
  const headers: Record<string, string> = {};
  if (how !== "GET") headers["X-Broker-Page"] = "1";
  if (body !== undefined) headers["Content-Type"] = "application/json";
  const r = await fetch(path, { method: how, headers, body: body === undefined ? undefined : JSON.stringify(body) });
  if (r.status === 204) return null as T;
  const answer = await dataOf(r);
  if (!r.ok)
    throw new ApiError(answer?.error || `The broker gave the status ${r.status}.`, r.status, answer?.field, answer);
  if (answer === undefined) throw new ApiError("The answer of the broker did not arrive complete.", 0);
  return answer as T;
}

export const post = <T = unknown>(path: string, body: unknown = {}) => call<T>(path, { body });
export const enc = encodeURIComponent;
