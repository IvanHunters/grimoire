// @vitest-environment jsdom
import { describe, it, expect, vi } from 'vitest'
import { drawLandscapeDiagram, svgViewBoxAspect, isVectorizableSvg } from './export'

// Wide mermaid diagrams are drawn on their own landscape page. drawLandscapeDiagram
// prefers the vector path (svg2pdf) and falls back to raster on any failure so a
// diagram svg2pdf cannot handle still exports. These tests pin that branch logic
// (the raster/vector draws themselves need a real browser and are verified there).

function makeSvg(viewBox?: string): SVGElement {
  const svg = document.createElementNS('http://www.w3.org/2000/svg', 'svg')
  if (viewBox !== undefined) svg.setAttribute('viewBox', viewBox)
  return svg
}

describe('svgViewBoxAspect', () => {
  it('returns width/height from a valid viewBox', () => {
    expect(svgViewBoxAspect(makeSvg('0 0 800 400'))).toBeCloseTo(2)
  })

  it('returns null when the viewBox is missing', () => {
    expect(svgViewBoxAspect(makeSvg())).toBeNull()
  })

  it('returns null for a degenerate (zero-dimension) viewBox', () => {
    expect(svgViewBoxAspect(makeSvg('0 0 800 0'))).toBeNull()
    expect(svgViewBoxAspect(makeSvg('0 0 0 400'))).toBeNull()
  })

  it('returns null when the viewBox has too few components', () => {
    expect(svgViewBoxAspect(makeSvg('0 0 800'))).toBeNull()
  })
})

describe('isVectorizableSvg', () => {
  function withForeignObject(viewBox: string): SVGElement {
    const svg = makeSvg(viewBox)
    svg.appendChild(document.createElementNS('http://www.w3.org/2000/svg', 'foreignObject'))
    return svg
  }

  it('accepts an SVG with a viewBox and no foreignObject (native-text diagram)', () => {
    expect(isVectorizableSvg(makeSvg('0 0 800 400'))).toBe(true)
  })

  it('accepts an SVG with a foreignObject (labels are converted before svg2pdf)', () => {
    expect(isVectorizableSvg(withForeignObject('0 0 800 400'))).toBe(true)
  })

  it('rejects an SVG without a usable viewBox', () => {
    expect(isVectorizableSvg(makeSvg())).toBe(false)
    expect(isVectorizableSvg(withForeignObject(''))).toBe(false)
  })
})

describe('drawLandscapeDiagram', () => {
  it('uses the vector path and skips raster when vector succeeds', async () => {
    const vector = vi.fn().mockResolvedValue(undefined)
    const raster = vi.fn().mockResolvedValue(undefined)
    const result = await drawLandscapeDiagram(makeSvg('0 0 800 400'), vector, raster)
    expect(result).toBe('vector')
    expect(vector).toHaveBeenCalledOnce()
    expect(raster).not.toHaveBeenCalled()
  })

  it('falls back to raster when the vector path throws', async () => {
    const vector = vi.fn().mockRejectedValue(new Error('unsupported svg feature'))
    const raster = vi.fn().mockResolvedValue(undefined)
    const result = await drawLandscapeDiagram(makeSvg('0 0 800 400'), vector, raster)
    expect(result).toBe('raster')
    expect(vector).toHaveBeenCalledOnce()
    expect(raster).toHaveBeenCalledOnce()
  })

  it('goes straight to raster when there is no usable svg', async () => {
    const vector = vi.fn().mockResolvedValue(undefined)
    const raster = vi.fn().mockResolvedValue(undefined)
    const result = await drawLandscapeDiagram(null, vector, raster)
    expect(result).toBe('raster')
    expect(vector).not.toHaveBeenCalled()
    expect(raster).toHaveBeenCalledOnce()
  })
})
