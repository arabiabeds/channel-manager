// HTTP layer for /api (copied from Push Hub). Same-origin cookies, JSON only, and the CSRF guard
// header on every non-GET request. Errors are normalised into ApiError.

import { translate } from "../lib/i18n";

export const API_BASE = "/api";

export class ApiError extends Error {
  status: number;
  code: string;

  constructor(status: number, code: string, message: string) {
    super(message);
    this.name = "ApiError";
    this.status = status;
    this.code = code;
  }
}

type Listener = () => void;
const unauthorizedListeners = new Set<Listener>();

/** Subscribe to 401 responses from any request (the auth layer sends the user to login). */
export function onUnauthorized(fn: Listener): () => void {
  unauthorizedListeners.add(fn);
  return () => unauthorizedListeners.delete(fn);
}

function emitUnauthorized() {
  unauthorizedListeners.forEach((fn) => fn());
}

export type Query = Record<string, string | number | undefined | null>;

export function withQuery(path: string, query?: Query): string {
  if (!query) return path;
  const params = new URLSearchParams();
  for (const [k, v] of Object.entries(query)) {
    if (v === undefined || v === null || v === "") continue;
    params.set(k, String(v));
  }
  const qs = params.toString();
  return qs ? `${path}?${qs}` : path;
}

export interface RequestOptions {
  /** Do not broadcast a 401 (the login call and the initial session probe). */
  quiet401?: boolean;
}

export async function request<T>(
  method: string,
  path: string,
  body?: unknown,
  opts: RequestOptions = {},
): Promise<T> {
  const headers: Record<string, string> = { Accept: "application/json" };
  if (method !== "GET" && method !== "HEAD") headers["X-CM-Request"] = "1";
  if (body !== undefined) headers["Content-Type"] = "application/json";

  let res: Response;
  try {
    res = await fetch(API_BASE + path, {
      method,
      headers,
      credentials: "same-origin",
      body: body === undefined ? undefined : JSON.stringify(body),
    });
  } catch {
    throw new ApiError(0, "network", translate("api.network"));
  }

  if (res.status === 204) return undefined as T;

  const text = await res.text();
  let data: unknown = null;
  if (text) {
    try {
      data = JSON.parse(text);
    } catch {
      data = null;
    }
  }

  if (!res.ok) {
    const err = (data as { error?: { code?: string; message?: string } } | null)?.error;
    const apiErr = new ApiError(res.status, err?.code ?? statusCode(res.status), err?.message ?? defaultMessage(res.status));
    if (res.status === 401 && !opts.quiet401) emitUnauthorized();
    throw apiErr;
  }
  return data as T;
}

function statusCode(status: number): string {
  switch (status) {
    case 400: return "validation";
    case 401: return "unauthorized";
    case 403: return "forbidden";
    case 404: return "not_found";
    case 409: return "conflict";
    case 429: return "rate_limited";
    default: return "internal";
  }
}

function defaultMessage(status: number): string {
  switch (status) {
    case 400: return translate("api.400");
    case 401: return translate("api.401");
    case 403: return translate("api.403");
    case 404: return translate("api.404");
    case 409: return translate("api.409");
    case 429: return translate("api.429");
    default: return translate("api.other", { status });
  }
}
