export type TOTPChallenge = "verify" | "enroll";

function announceTOTP(data: { totp?: unknown } | undefined) {
  if (data?.totp === "verify" || data?.totp === "enroll")
    window.dispatchEvent(
      new CustomEvent("session-totp", { detail: data.totp }),
    );
}

export class ApiError extends Error {
  constructor(
    message: string,
    public status: number,
  ) {
    super(message);
  }
}
let sessionRevision = 0;
let rotatingCredentials = false;
let renewal: {
  controller: AbortController;
  promise: Promise<boolean>;
} | null = null;
export function beginSessionChange() {
  sessionRevision++;
  renewal?.controller.abort();
  renewal = null;
}
export function setCredentialRotation(value: boolean) {
  rotatingCredentials = value;
  beginSessionChange();
  window.dispatchEvent(
    new CustomEvent("credential-rotation", { detail: value }),
  );
}

export function refreshAccess(): Promise<boolean> {
  if (renewal) return renewal.promise;
  const revision = sessionRevision;
  const controller = new AbortController();
  const promise = fetch("/api/refresh", {
    method: "POST",
    credentials: "same-origin",
    signal: controller.signal,
  })
    .then(async (response) => {
      if (response.status === 401) return false;
      if (response.status === 403 && revision === sessionRevision) {
        const data = await response.json().catch(() => undefined);
        if (revision === sessionRevision) announceTOTP(data);
      }
      if (!response.ok)
        throw new ApiError("Could not renew access", response.status);
      return true;
    })
    .finally(() => {
      if (renewal?.controller === controller) renewal = null;
    });
  renewal = { controller, promise };
  return promise;
}

async function requestResponse(
  path: string,
  body?: unknown,
  method = body === undefined ? "GET" : "POST",
  signal?: AbortSignal,
): Promise<Response> {
  const revision = sessionRevision;
  const raw = body instanceof Blob;
  const multipart = body instanceof FormData;
  const send = () =>
    fetch(`/api/${path}`, {
      method,
      credentials: "same-origin",
      signal,
      headers:
        body === undefined || multipart
          ? undefined
          : {
              "Content-Type": raw
                ? "application/octet-stream"
                : "application/json",
            },
      body:
        body === undefined
          ? undefined
          : raw || multipart
            ? body
            : JSON.stringify(body),
    });
  let response = await send();
  const protectedRequest = ![
    "login",
    "setup",
    "setup/verify",
    "logout",
    "refresh",
  ].includes(path);
  const mayRenew =
    protectedRequest &&
    revision === sessionRevision &&
    (!rotatingCredentials || (path === "me" && method === "PATCH"));
  if (response.status === 401 && mayRenew && !signal?.aborted) {
    if (await refreshAccess()) {
      if (revision !== sessionRevision || signal?.aborted)
        throw new DOMException("Request cancelled", "AbortError");
      response = await send();
    }
  }
  if (!response.ok) {
    const data = await response.json().catch(() => undefined);
    if (response.status === 403 && revision === sessionRevision)
      announceTOTP(data);
    if (
      response.status === 401 &&
      revision === sessionRevision &&
      protectedRequest &&
      !rotatingCredentials &&
      !signal?.aborted
    )
      window.dispatchEvent(new Event("session-expired"));
    const hosts = data?.affected_hosts;
    const message = data?.error || "Request failed";
    throw new ApiError(
      Array.isArray(hosts) && hosts.length
        ? `${message}: ${hosts.join(", ")}`
        : message,
      response.status,
    );
  }
  return response;
}
export async function request<T>(
  path: string,
  body?: unknown,
  method?: string,
  signal?: AbortSignal,
): Promise<T> {
  const response = await requestResponse(path, body, method, signal);
  const data = response.status === 204 ? undefined : await response.json();
  return data as T;
}

export async function requestText(path: string, signal?: AbortSignal) {
  return (await requestResponse(path, undefined, "GET", signal)).text();
}

export async function download(path: string, filename: string) {
  const response = await requestResponse(path);
  const url = URL.createObjectURL(await response.blob());
  const link = document.createElement("a");
  link.href = url;
  link.download = filename;
  link.click();
  setTimeout(() => URL.revokeObjectURL(url), 0);
}
export const remove = (path: string) =>
  request<void>(path, undefined, "DELETE");
