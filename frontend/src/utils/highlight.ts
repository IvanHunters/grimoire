// Utilities for rendering search results that mix user-controlled note text
// with a <mark> highlight. Note bodies and titles can contain anything —
// including markup pasted by the user, imported from a DB backup, or written
// by Claude — so they MUST be HTML-escaped before being injected via
// dangerouslySetInnerHTML. The old search modal wrapped matches in <mark> and
// injected the surrounding text raw, which let a note like
// `<img src=x onerror=...>` execute script (stored XSS).

const HTML_ESCAPES: Record<string, string> = {
  '&': '&amp;',
  '<': '&lt;',
  '>': '&gt;',
  '"': '&quot;',
  "'": '&#39;',
}

/** escapeHtml renders arbitrary text safe to inject as HTML. */
export function escapeHtml(text: string): string {
  return text.replace(/[&<>"']/g, (c) => HTML_ESCAPES[c])
}

/**
 * highlightMatch returns an HTML string where every case-insensitive, literal
 * occurrence of query in text is wrapped in <mark>…</mark>. Both the matched
 * and unmatched spans are HTML-escaped, so the ONLY markup in the result is the
 * <mark> tags this function adds. The query is treated as a literal string, not
 * a regular expression.
 */
export function highlightMatch(text: string, query: string): string {
  if (!query) {
    return escapeHtml(text)
  }
  // Escape regex metacharacters so the query matches literally.
  const pattern = query.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')
  const re = new RegExp(pattern, 'gi')

  let out = ''
  let last = 0
  for (const m of text.matchAll(re)) {
    const i = m.index ?? 0
    out += escapeHtml(text.slice(last, i))
    out += '<mark>' + escapeHtml(m[0]) + '</mark>'
    last = i + m[0].length
  }
  out += escapeHtml(text.slice(last))
  return out
}
