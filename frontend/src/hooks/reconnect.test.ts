import { describe, it, expect } from 'vitest'
import { shouldReconnectAfterClose } from './reconnect'

describe('shouldReconnectAfterClose', () => {
  it('reconnects when enabled, even on a clean close', () => {
    // The bug: a clean close (code 1000, e.g. backend worker rotation) was
    // gated out by `!event.wasClean`, so the chat stayed dead. The decision
    // must depend only on whether reconnect is wanted — an intentional client
    // disconnect turns the flag off instead of relying on wasClean.
    expect(shouldReconnectAfterClose(true, { wasClean: true })).toBe(true)
    expect(shouldReconnectAfterClose(true, { wasClean: false })).toBe(true)
  })

  it('does not reconnect when disabled', () => {
    expect(shouldReconnectAfterClose(false, { wasClean: true })).toBe(false)
    expect(shouldReconnectAfterClose(false, { wasClean: false })).toBe(false)
  })
})
