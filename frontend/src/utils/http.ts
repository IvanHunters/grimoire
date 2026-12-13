// ensureOk throws when a fetch Response carries an error status. fetch() only
// rejects its promise on a network-level failure, so a 4xx/5xx response
// resolves normally and a bare `await fetch(...)` in a try/catch silently
// treats a failed write as success. Call ensureOk on the response to route
// error statuses into the catch block.
export function ensureOk(response: { ok: boolean; status: number; statusText?: string }): void {
  if (!response.ok) {
    throw new Error(`request failed: ${response.status} ${response.statusText ?? ''}`.trim())
  }
}
