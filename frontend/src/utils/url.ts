// URL sanitation for rendered markdown links.
//
// react-markdown ships a defaultUrlTransform that drops script-capable URLs
// (javascript:, data:, ...). The preview overrode urlTransform with an
// identity function to let the custom `#wikilink:` scheme through, which also
// disabled that protection and allowed `[x](javascript:...)` to run on click.
// safeUrlTransform restores an allowlist while still passing the wikilink
// scheme and in-page anchors.

const SAFE_SCHEME = /^(https?|mailto|tel):/i

/**
 * safeUrlTransform returns the URL unchanged when it is safe to render, or ''
 * to drop it. In-page anchors (including `#wikilink:...`) and relative URLs are
 * kept; absolute URLs are kept only for http(s), mailto and tel; anything else
 * with a scheme (javascript:, data:, vbscript:, file:, ...) is dropped.
 */
export function safeUrlTransform(url: string): string {
  const u = url.trim()
  if (u.startsWith('#')) {
    return url // in-page anchor or our #wikilink: scheme
  }
  const colon = u.indexOf(':')
  if (colon === -1) {
    return url // no scheme → relative URL
  }
  const slash = u.indexOf('/')
  const q = u.indexOf('?')
  const hash = u.indexOf('#')
  // A ':' that appears after the first '/', '?' or '#' is part of the path,
  // query or fragment, not a scheme separator (e.g. "foo/bar:baz").
  const isScheme =
    (slash === -1 || colon < slash) &&
    (q === -1 || colon < q) &&
    (hash === -1 || colon < hash)
  if (!isScheme) {
    return url
  }
  return SAFE_SCHEME.test(u) ? url : ''
}
