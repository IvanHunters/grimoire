import { describe, it, expect } from 'vitest'
import { escapeReplacement } from './searchReplace'

describe('escapeReplacement', () => {
  it('keeps a dollar-amount literal through String.replace', () => {
    // Without escaping, `$5` is read as "match group 5" and vanishes.
    expect('foo'.replace(/foo/g, escapeReplacement('price $5'))).toBe('price $5')
  })

  it('keeps $& (whole-match) literal instead of duplicating the match', () => {
    expect('x x'.replace(/x/g, escapeReplacement('$&'))).toBe('$& $&')
  })

  it('keeps a backreference-looking token literal', () => {
    expect('x'.replace(/x/g, escapeReplacement('a$1b'))).toBe('a$1b')
  })

  it('leaves plain text untouched', () => {
    expect('x'.replace(/x/g, escapeReplacement('hello'))).toBe('hello')
  })
})
