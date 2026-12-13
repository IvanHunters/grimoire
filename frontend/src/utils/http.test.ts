import { describe, it, expect } from 'vitest'
import { ensureOk } from './http'

describe('ensureOk', () => {
  it('does not throw for a 2xx response', () => {
    expect(() => ensureOk({ ok: true, status: 200, statusText: 'OK' })).not.toThrow()
  })

  it('throws for a non-ok response, naming the status', () => {
    // fetch() only rejects on a network error, so a 404/500 otherwise looks
    // like success. ensureOk turns an error status into a thrown error so the
    // caller's catch actually runs.
    expect(() => ensureOk({ ok: false, status: 404, statusText: 'Not Found' })).toThrow(/404/)
    expect(() => ensureOk({ ok: false, status: 500, statusText: 'Internal Server Error' })).toThrow(
      /500/
    )
  })
})
