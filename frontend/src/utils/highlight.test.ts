import { describe, it, expect } from 'vitest'
import { escapeHtml, highlightMatch } from './highlight'

describe('escapeHtml', () => {
  it('escapes all HTML-significant characters', () => {
    expect(escapeHtml(`<img src=x onerror="alert(1)">`)).toBe(
      '&lt;img src=x onerror=&quot;alert(1)&quot;&gt;'
    )
    expect(escapeHtml("a & b < c > d ' e")).toBe('a &amp; b &lt; c &gt; d &#39; e')
  })
})

describe('highlightMatch', () => {
  it('escapes a payload so no executable HTML survives (stored XSS guard)', () => {
    const out = highlightMatch('<img src=x onerror=alert(document.cookie)>', 'cookie')
    expect(out).not.toContain('<img')
    expect(out).toContain('&lt;img')
    // Only <mark> tags may appear as real HTML.
    expect(out.replace(/<\/?mark>/g, '')).not.toMatch(/<[a-z]/i)
  })

  it('wraps a case-insensitive match while preserving original case', () => {
    expect(highlightMatch('Hello World', 'world')).toBe('Hello <mark>World</mark>')
  })

  it('escapes HTML inside the matched span too', () => {
    expect(highlightMatch('a <b> c', '<b>')).toBe('a <mark>&lt;b&gt;</mark> c')
  })

  it('treats the query as a literal, not a regex', () => {
    expect(highlightMatch('a.b', 'a.b')).toBe('<mark>a.b</mark>')
    expect(highlightMatch('axb', 'a.b')).toBe('axb')
  })

  it('escapes non-matching text with an empty or whitespace query', () => {
    expect(highlightMatch('a & <b>', '')).toBe('a &amp; &lt;b&gt;')
  })

  it('highlights every occurrence', () => {
    expect(highlightMatch('foo foo', 'foo')).toBe('<mark>foo</mark> <mark>foo</mark>')
  })
})
