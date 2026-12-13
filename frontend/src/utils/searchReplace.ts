// Helpers for the editor's find/replace.

/**
 * escapeReplacement makes a replacement string literal for
 * String.prototype.replace, which otherwise gives `$&`, `$1`, `` $` ``, `$'`
 * and `$$` special meaning. Use it in literal (non-regex) replace mode so a
 * replacement like `price $5` is inserted verbatim instead of `$5` being read
 * as a (usually empty) capture group. In regex mode the raw replacement is
 * kept so intentional `$1` backreferences still work.
 */
export function escapeReplacement(replacement: string): string {
  return replacement.replace(/\$/g, '$$$$')
}
