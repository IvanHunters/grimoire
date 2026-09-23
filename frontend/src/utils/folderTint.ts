/**
 * Builds the CSS background that washes a session folder with the mix of
 * states inside it, each band as wide as its share.
 *
 * The colours are the ones the status pills already use, so the chip row
 * reads as a summary of the pills below it rather than as a second
 * colour language: amber for "ждёт", cyan for "в работе", emerald for
 * "готово". Stopped and unreachable sessions keep their share of the
 * width in a near-invisible grey — dropping them would make a folder of
 * finished work look emptier than one that is merely idle.
 *
 * Returns undefined for an empty folder, which leaves the element's own
 * background in place.
 */
export interface FolderStateCounts {
  needs: number
  working: number
  ready: number
  other: number
}

const BANDS: Array<[keyof FolderStateCounts, string]> = [
  // Fixed order, so a folder's bands never swap places between polls.
  ['needs', 'rgba(251, 191, 36, 0.30)'], // amber-400
  ['working', 'rgba(34, 211, 238, 0.28)'], // cyan-400
  ['ready', 'rgba(5, 150, 105, 0.30)'], // emerald-600
  ['other', 'rgba(148, 163, 184, 0.10)'], // slate-400
]

export function folderTint(counts: FolderStateCounts): string | undefined {
  const total = counts.needs + counts.working + counts.ready + counts.other
  if (total <= 0) return undefined

  const stops: string[] = []
  let at = 0
  for (const [key, colour] of BANDS) {
    const count = counts[key]
    if (count <= 0) continue
    const end = at + (count / total) * 100
    // Both edges are pinned so the bands meet hard instead of blending
    // into a smear that no longer shows the proportion.
    stops.push(`${colour} ${at}% ${end}%`)
    at = end
  }
  if (stops.length === 0) return undefined
  return `linear-gradient(90deg, ${stops.join(', ')})`
}
