import { isValidElement, type ReactNode } from 'react'

// reactNodeToText flattens a React node tree to its visible text. The preview's
// heading renderers used children?.toString() to derive an anchor id, which
// yields "[object Object]" for any heading containing inline markup
// (`# Title **bold**`, inline code, links), producing a broken id that in-page
// anchors and the TOC cannot resolve. This walks the tree instead.
export function reactNodeToText(node: ReactNode): string {
  if (node === null || node === undefined || typeof node === 'boolean') {
    return ''
  }
  if (typeof node === 'string') {
    return node
  }
  if (typeof node === 'number') {
    return String(node)
  }
  if (Array.isArray(node)) {
    return node.map(reactNodeToText).join('')
  }
  if (isValidElement(node)) {
    return reactNodeToText((node.props as { children?: ReactNode }).children)
  }
  return ''
}
