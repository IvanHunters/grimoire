/**
 * Decides which rows in a folder have a worker worth stopping.
 *
 * "Kill everything in this folder" is a bulk action, so the set it
 * computes has to be exactly right in both directions: sending a stop to
 * a session that has no worker is noise, and skipping one that does
 * leaves the folder half-running with no sign of which half.
 *
 * Three kinds of row never have a live worker:
 *   - `missing` — filed once, no longer found in any listing;
 *   - `storedState` — archived or deleted, its transcript is off on a
 *     shelf and nothing is running;
 *   - a row with neither `state` nor `tempo` — the backend reports no
 *     live state for it at all.
 */
export interface KillableCandidate {
  id: string
  state?: string
  tempo?: string
  storedState?: 'archived' | 'deleted'
  missing?: boolean
}

export function isKillable(session: KillableCandidate): boolean {
  if (session.missing) return false
  if (session.storedState) return false
  return Boolean(session.state || session.tempo)
}

export function killableSessions<T extends KillableCandidate>(sessions: T[]): T[] {
  return sessions.filter(isKillable)
}
