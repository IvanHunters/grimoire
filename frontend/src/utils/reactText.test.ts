import { describe, it, expect } from 'vitest'
import { createElement } from 'react'
import { reactNodeToText } from './reactText'

describe('reactNodeToText', () => {
  it('returns plain strings and numbers', () => {
    expect(reactNodeToText('Title')).toBe('Title')
    expect(reactNodeToText(42)).toBe('42')
  })

  it('ignores null, undefined and booleans', () => {
    expect(reactNodeToText(null)).toBe('')
    expect(reactNodeToText(undefined)).toBe('')
    expect(reactNodeToText(false)).toBe('')
  })

  it('concatenates arrays of nodes', () => {
    expect(reactNodeToText(['a', 'b', 'c'])).toBe('abc')
  })

  it('extracts text from nested elements (the [object Object] bug)', () => {
    // `# Title **bold**` renders as ['Title ', <strong>bold</strong>]; the old
    // children.toString() produced "Title ,[object Object]" and a dead anchor.
    const heading = ['Title ', createElement('strong', null, 'bold'), createElement('code', null, 'x')]
    expect(reactNodeToText(heading)).toBe('Title boldx')
  })

  it('recurses through a single element', () => {
    expect(reactNodeToText(createElement('em', null, 'word'))).toBe('word')
  })
})
