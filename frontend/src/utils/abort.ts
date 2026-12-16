// isAbortError reports whether a rejected request failed because it was
// deliberately aborted (AbortController.abort), not a real failure. A
// debounced search aborts the previous request on each keystroke; that
// rejection must stay silent instead of flashing an error in the UI.
//
// axios v1 rejects a cancelled request with code 'ERR_CANCELED' (name
// 'CanceledError'); the native fetch / DOM path throws a DOMException
// named 'AbortError'. Treat all of them as "not an error".
export function isAbortError(err: unknown): boolean {
  if (!err || typeof err !== 'object') return false
  const e = err as { code?: string; name?: string }
  return e.code === 'ERR_CANCELED' || e.name === 'AbortError' || e.name === 'CanceledError'
}
