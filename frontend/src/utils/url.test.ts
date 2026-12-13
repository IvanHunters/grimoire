import { describe, it, expect } from 'vitest'
import { safeUrlTransform } from './url'

describe('safeUrlTransform', () => {
  it('drops javascript: URLs regardless of case or leading space', () => {
    expect(safeUrlTransform('javascript:alert(1)')).toBe('')
    expect(safeUrlTransform('JaVaScRiPt:alert(1)')).toBe('')
    expect(safeUrlTransform('   javascript:alert(1)')).toBe('')
  })

  it('drops other script-capable schemes', () => {
    expect(safeUrlTransform('data:text/html,<script>alert(1)</script>')).toBe('')
    expect(safeUrlTransform('vbscript:msgbox(1)')).toBe('')
  })

  it('preserves the wikilink scheme and plain anchors', () => {
    expect(safeUrlTransform('#wikilink:some%20note')).toBe('#wikilink:some%20note')
    expect(safeUrlTransform('#heading-1')).toBe('#heading-1')
  })

  it('allows safe network and mail schemes', () => {
    expect(safeUrlTransform('https://example.com/x')).toBe('https://example.com/x')
    expect(safeUrlTransform('http://x')).toBe('http://x')
    expect(safeUrlTransform('mailto:a@b.com')).toBe('mailto:a@b.com')
  })

  it('allows relative and root-relative URLs', () => {
    expect(safeUrlTransform('./img/a.png')).toBe('./img/a.png')
    expect(safeUrlTransform('/uploads/2026/a.png')).toBe('/uploads/2026/a.png')
    // A colon inside a path segment is not a scheme.
    expect(safeUrlTransform('foo/bar:baz')).toBe('foo/bar:baz')
  })
})
