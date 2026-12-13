// shouldReconnectAfterClose decides whether a closed WebSocket should be
// reopened. It depends ONLY on whether reconnect is wanted, deliberately
// ignoring event.wasClean: a clean close (code 1000) also occurs when the
// backend rotates or restarts the worker it proxies, and the chat must recover
// from that. An intentional client-side disconnect turns the reconnect flag
// off, so it never loops on a user-initiated close. The close-event shape is
// accepted (and ignored) so callers can pass the CloseEvent directly and the
// contract "wasClean does not matter" stays explicit and testable.
export function shouldReconnectAfterClose(
  reconnectEnabled: boolean,
  _event: { wasClean: boolean },
): boolean {
  return reconnectEnabled
}
