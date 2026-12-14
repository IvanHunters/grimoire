// Single place that turns a session id into an API path, so every call
// site encodes the id the same way. Session ids are system-minted today
// (`global-<base36>`, daemon UUIDs, `note-<uuid>`, `note-task-<uuid>`),
// but the client used to encode the id in some routes and not others;
// an id that ever picked up a `#`, `?` or space would silently break the
// un-encoded ones (`#` truncates the path, `?` starts a query string).

// sessionPath returns the apiClient-relative path (no `/api` prefix,
// which apiClient's baseURL adds) for a session, with the id encoded and
// an optional sub-route suffix appended after it.
export function sessionPath(sessionId: string, suffix = ''): string {
  return `/sessions/${encodeURIComponent(sessionId)}${suffix}`
}

// sessionJsonlUrl is the absolute href used by a bare <a download> anchor
// to stream a session's .jsonl straight from the backend, so it carries
// the `/api` prefix apiClient would otherwise supply.
export function sessionJsonlUrl(sessionId: string): string {
  return `/api${sessionPath(sessionId, '/jsonl')}`
}
