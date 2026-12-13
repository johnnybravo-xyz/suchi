// SPDX-License-Identifier: AGPL-3.0-or-later

// Store only offsets. Even a one-letter search through a large OCR result
// need not retain a match object (or create a DOM node) for each occurrence.
export function textMatches(text, terms, anchor = -1) {
  const offsets = []
  let current = 0
  const literals = [...new Set(terms)].filter(Boolean).sort((a, b) => b.length - a.length)
  if (literals.length) {
    const pattern = new RegExp(literals.map(term => term.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')).join('|'), 'giu')
    for (let match; (match = pattern.exec(text));) {
      if (match.index === anchor) current = offsets.length / 2
      offsets.push(match.index, pattern.lastIndex)
    }
  }
  return { offsets, current }
}

export function searchPassage(text, parts, query) {
  const terms = parts.filter((part, i) => i % 2 && part.trim())
  if (!terms.length) {
    // Sensitive results and short substring matches have no marked snippet.
    // Try one plain term only; never reinterpret filters or Boolean syntax.
    if (!text || !/^[\p{L}\p{M}\p{N}]+$/u.test(query)) return null
    const matches = textMatches(text, [query])
    return matches.offsets.length ? matches : null
  }
  // The first occurrence of a word need not be the passage ranked by FTS.
  const excerpt = parts.join('').replace(/^…|…$/g, '')
  const start = text.indexOf(excerpt)
  const anchor = start < 0 ? -1 : start + parts[0].replace(/^…/, '').length
  return textMatches(text, terms, anchor)
}

// Bound both the text and the number of marks mounted in the preview. The
// extracted-text card still offers the complete document for reading/copying.
export function matchWindow(text, offsets, current) {
  const selected = current * 2
  const start = offsets?.[selected] ?? 0
  const end = offsets?.[selected + 1] ?? 0
  let left = Math.max(0, start - 2000)
  let right = Math.min(text.length, end + 2000)
  let first = selected, last = selected
  if (offsets?.length) {
    while (first > 0 && offsets[first - 2] >= left && first > selected - 100) first -= 2
    while (offsets[last + 3] <= right && last < selected + 100) last += 2
    if (first > 0) left = Math.max(left, offsets[first - 1])
    if (last + 2 < offsets.length) right = Math.min(right, offsets[last + 2])
  }
  // Do not leave a lone surrogate at a clipped edge.
  if (/[\uDC00-\uDFFF]/.test(text[left])) left--
  if (/[\uDC00-\uDFFF]/.test(text[right])) right++
  const parts = []
  let cursor = left
  for (let i = first; i <= last && i < (offsets?.length ?? 0); i += 2) {
    parts.push(text.slice(cursor, offsets[i]), text.slice(offsets[i], offsets[i + 1]))
    cursor = offsets[i + 1]
  }
  parts.push(text.slice(cursor, right))
  if (left) parts[0] = `…${parts[0]}`
  if (right < text.length) parts[parts.length - 1] += '…'
  return { parts, active: selected - first + 1 }
}

// Only the OCR archive and its server sidecar share the same page sequence.
// Native extraction may have dropped blank pages from the working copy.
export function pdfPage(doc, offset) {
  if (!doc.archive_blob || doc.content_source !== 'server' || doc.mime_type !== 'application/pdf') return null
  let separator = doc.content.indexOf('\f')
  if (separator < 0) return null
  let page = 1
  while (separator >= 0 && separator < offset) {
    page++
    separator = doc.content.indexOf('\f', separator + 1)
  }
  return page
}
