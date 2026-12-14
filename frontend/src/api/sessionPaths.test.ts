import { describe, it, expect } from 'vitest'
import { sessionPath, sessionJsonlUrl } from './sessionPaths'

describe('sessionPath', () => {
  it('leaves a system id (uuid / global-*) untouched', () => {
    expect(sessionPath('global-abc123')).toBe('/sessions/global-abc123')
    expect(sessionPath('note-task-7f3a9c1e')).toBe('/sessions/note-task-7f3a9c1e')
  })

  it('appends a suffix after the encoded id', () => {
    expect(sessionPath('global-abc123', '/kill')).toBe('/sessions/global-abc123/kill')
  })

  it('percent-encodes characters that would otherwise break the path', () => {
    // A space, a fragment marker and a query marker must never reach the
    // URL raw: `#` truncates the path, `?` starts a query string.
    expect(sessionPath('a b#c?d')).toBe('/sessions/a%20b%23c%3Fd')
  })

  it('encodes before appending the suffix, not after', () => {
    expect(sessionPath('a#b', '/name')).toBe('/sessions/a%23b/name')
  })
})

describe('sessionJsonlUrl', () => {
  it('builds the full /api anchor href with the id encoded', () => {
    expect(sessionJsonlUrl('global-abc123')).toBe('/api/sessions/global-abc123/jsonl')
    expect(sessionJsonlUrl('a b#c')).toBe('/api/sessions/a%20b%23c/jsonl')
  })
})
