// @vitest-environment jsdom
import { describe, it, expect, vi } from 'vitest'
import { addFooters } from './export'
import type { Note } from '../types/note'

// addFooters prints note.path in the page footer. The path may contain
// cyrillic. jsPDF's default font (helvetica) is WinAnsi-only and renders
// cyrillic as garbage, so addFooters must switch to the embedded Unicode
// font (DejaVuSans) before writing text, exactly as the invisible text
// layer does. These tests pin that behaviour over a recorded call log.

const UNICODE_FONT_ID = 'DejaVuSans'

interface Call {
  op: string
  args: unknown[]
}

function makePdfMock(hasUnicodeFont: boolean) {
  const calls: Call[] = []
  const rec = (op: string) => (...args: unknown[]) => { calls.push({ op, args }) }
  const pdf = {
    calls,
    setFontSize: vi.fn(rec('setFontSize')),
    setTextColor: vi.fn(rec('setTextColor')),
    setPage: vi.fn(rec('setPage')),
    setFont: vi.fn(rec('setFont')),
    text: vi.fn(rec('text')),
    getPageWidth: () => 210,
    getPageHeight: () => 297,
    getTextWidth: (s: string) => s.length * 2,
    getFontList: () =>
      hasUnicodeFont
        ? { helvetica: ['normal'], [UNICODE_FONT_ID]: ['normal'] }
        : { helvetica: ['normal'] },
  }
  return pdf
}

const note = { path: 'заметки/проект/отчёт.md' } as unknown as Note

describe('addFooters', () => {
  it('switches to the embedded Unicode font when it is registered', () => {
    const pdf = makePdfMock(true)
    addFooters(pdf as never, note, 2)
    expect(pdf.setFont).toHaveBeenCalledWith(UNICODE_FONT_ID, 'normal')
  })

  it('sets the Unicode font before writing any footer text', () => {
    const pdf = makePdfMock(true)
    addFooters(pdf as never, note, 2)
    const firstSetFont = pdf.calls.findIndex(
      c => c.op === 'setFont' && c.args[0] === UNICODE_FONT_ID,
    )
    const firstText = pdf.calls.findIndex(c => c.op === 'text')
    expect(firstSetFont).toBeGreaterThanOrEqual(0)
    expect(firstText).toBeGreaterThanOrEqual(0)
    expect(firstSetFont).toBeLessThan(firstText)
  })

  it('does not call setFont when the Unicode font is not registered', () => {
    const pdf = makePdfMock(false)
    expect(() => addFooters(pdf as never, note, 2)).not.toThrow()
    expect(pdf.setFont).not.toHaveBeenCalled()
  })
})
