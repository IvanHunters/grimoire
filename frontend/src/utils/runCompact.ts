// Orchestrates the Compact button shared by the CLAUDE chat (ChatPanel)
// and the TERMINAL panel (GlobalTerminalPanel). Both used to inline this
// with two defects:
//
//   1. A 404 (the tab's id does not resolve to a transcript, common for a
//      historical session after a backend restart) was swallowed with a
//      console.info, so the user saw nothing happen and no reason why.
//   2. The request sent the default options, which keep message.usage. On
//      an already-stubbed heavy session usage IS the remaining bulk, so
//      the file barely moved and the button looked broken, with no way to
//      shed it from the UI.
//
// This centralises both: a 404 is surfaced, and when the default pass
// barely helps on a still-heavy file we offer the heavier drop-usage pass.

import { sessionsAPI } from '../api/sessions'
import { formatCompactResult, type CompactStats } from './compactSummary'

// Below this fraction of bytes freed, the default pass "barely helped".
const TINY_SAVING_RATIO = 0.05
// Only offer the heavier pass when the file is still large enough that the
// usage bulk is worth shedding — small sessions carry little usage.
const STILL_HEAVY_BYTES = 1_000_000

const mb = (b: number) => `${(b / 1e6).toFixed(2)} MB`

// runCompact performs the compaction and reports the outcome via alert /
// confirm. It returns whether the caller should restart the live worker
// so it reloads the shrunken transcript: yes on a real compaction or a
// not-found clean-slate, no on a hard error (nothing was rewritten).
export async function runCompact(sessionId: string): Promise<{ restart: boolean }> {
  const res = await sessionsAPI.compactSession(sessionId)

  if (res.kind === 'notfound') {
    alert(
      'Compact skipped: no transcript found for this session.\n\n' +
        'If this session has real history, the tab is addressing it by an id ' +
        'the backend no longer maps (common after a backend restart). Reopen ' +
        'the session from the sessions list and try Compact again.',
    )
    // A fresh session with zero turns legitimately has no transcript yet;
    // restarting still gives the clean state the click implies.
    return { restart: true }
  }
  if (res.kind === 'error' || !res.stats) {
    alert('Compact failed: ' + (res.message ?? 'unknown error'))
    return { restart: false }
  }

  const s = res.stats
  const saved = s.bytes_before - s.bytes_after
  const ratio = s.bytes_before > 0 ? saved / s.bytes_before : 0

  if (!s.no_change && ratio < TINY_SAVING_RATIO && s.bytes_after > STILL_HEAVY_BYTES) {
    const ok = window.confirm(
      `This session barely shrank (${mb(s.bytes_before)} to ${mb(s.bytes_after)}): ` +
        'its tool output is already compacted.\n\n' +
        'The remaining bulk is per-response token accounting (message.usage), ' +
        'kept by default as the only record of how large the context grew.\n\n' +
        'Drop it too? It frees that space and does not affect the resumed conversation.',
    )
    if (ok) {
      const heavier = await sessionsAPI.compactSession(sessionId, { dropUsage: true })
      if (heavier.kind === 'ok' && heavier.stats) {
        alert(formatCompactResult(heavier.stats))
        return { restart: true }
      }
      alert('Compact failed: ' + (heavier.message ?? 'unknown error'))
      // The first (default) pass already rewrote the file, so reload it.
      return { restart: true }
    }
  }

  alert(formatCompactResult(s as CompactStats))
  return { restart: true }
}
