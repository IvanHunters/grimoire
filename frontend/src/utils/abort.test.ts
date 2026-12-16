import { describe, it, expect } from 'vitest'
import { isAbortError } from './abort'

describe('isAbortError', () => {
  it('recognises an axios cancellation (ERR_CANCELED)', () => {
    expect(isAbortError({ code: 'ERR_CANCELED', name: 'CanceledError' })).toBe(true)
  })

  it('recognises a native AbortError DOMException', () => {
    expect(isAbortError({ name: 'AbortError' })).toBe(true)
  })

  it('is false for a real error', () => {
    expect(isAbortError(new Error('network down'))).toBe(false)
    expect(isAbortError({ code: 'ERR_BAD_REQUEST' })).toBe(false)
  })

  it('is false for nullish / non-objects', () => {
    expect(isAbortError(null)).toBe(false)
    expect(isAbortError(undefined)).toBe(false)
    expect(isAbortError('aborted')).toBe(false)
  })
})
