// @vitest-environment jsdom
import { describe, it, expect } from 'vitest'
import { collectBreakPointsAndForbidden } from './export'

// jsdom has no layout engine, so getBoundingClientRect returns zeros by
// default. These tests stub per-element rects to drive the break-point math
// deterministically and pin the vectorized bottom-cushion branch.

function rect(top: number, bottom: number, left = 0, right = 500): DOMRect {
  return {
    top,
    bottom,
    left,
    right,
    width: right - left,
    height: bottom - top,
    x: left,
    y: top,
    toJSON() {},
  } as DOMRect
}

function stub(el: Element, r: DOMRect): void {
  el.getBoundingClientRect = () => r
}

// Build: container > .markdown-preview > .mermaid-wrapper > svg.
// container top anchored at 0, wrapper at [100, 300], svg inset inside the
// wrapper's padding at [116, 284].
function buildPreview(): { container: HTMLElement; preview: HTMLElement; wrapper: HTMLElement } {
  const container = document.createElement('div')
  const preview = document.createElement('div')
  preview.className = 'markdown-preview'
  container.appendChild(preview)
  const wrapper = document.createElement('div')
  wrapper.className = 'mermaid-wrapper'
  const svg = document.createElementNS('http://www.w3.org/2000/svg', 'svg')
  wrapper.appendChild(svg)
  preview.appendChild(wrapper)

  stub(container, rect(0, 1000))
  stub(preview, rect(0, 1000))
  stub(wrapper, rect(100, 300))
  stub(svg as unknown as Element, rect(116, 284))
  return { container, preview, wrapper }
}

// The wrapper's forbidden range starts at top - IMAGE_BOUNDARY_PADDING (12).
const WRAPPER_RANGE_TOP = 100 - 12

describe('collectBreakPointsAndForbidden vectorized bottom cushion', () => {
  it('keeps the 12px bottom cushion for a non-vectorized diagram', () => {
    const { container, preview } = buildPreview()
    const { forbiddenRanges } = collectBreakPointsAndForbidden(preview, container, new Set())
    const wrapperRange = forbiddenRanges.find(([t]) => t === WRAPPER_RANGE_TOP)
    expect(wrapperRange).toBeDefined()
    // bottom = round(300) + 12
    expect(wrapperRange![1]).toBe(312)
  })

  it('drops the bottom cushion for a vectorized diagram (bottom = wrapper bottom)', () => {
    const { container, preview, wrapper } = buildPreview()
    const { forbiddenRanges } = collectBreakPointsAndForbidden(
      preview,
      container,
      new Set([wrapper]),
    )
    const wrapperRange = forbiddenRanges.find(([t]) => t === WRAPPER_RANGE_TOP)
    expect(wrapperRange).toBeDefined()
    // bottom = round(300) + 0 — the diagram's own bottom edge is a valid
    // page end, so a diagram that fits is not deferred onto a blank page.
    expect(wrapperRange![1]).toBe(300)
  })

  it('also drops the cushion for the <svg> inside a vectorized wrapper', () => {
    const { container, preview, wrapper } = buildPreview()
    const { forbiddenRanges } = collectBreakPointsAndForbidden(
      preview,
      container,
      new Set([wrapper]),
    )
    // svg range top = 116 - 12 = 104; vectorized bottom = round(284) + 0.
    const svgRange = forbiddenRanges.find(([t]) => t === 104)
    expect(svgRange).toBeDefined()
    expect(svgRange![1]).toBe(284)
  })
})
