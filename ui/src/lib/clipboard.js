// SPDX-License-Identifier: AGPL-3.0-or-later

// Start the write during the click. A cancelled read must reject the item,
// not replace the user's clipboard with an empty string or a preview.
export async function copyPendingText(pending) {
  if (!navigator.clipboard?.write || typeof ClipboardItem === 'undefined') {
    const text = await pending
    return text ? copyText(text) : undefined
  }
  const data = pending.then(text => {
    if (!text) throw new DOMException('Copy cancelled', 'AbortError')
    return new Blob([text], { type: 'text/plain' })
  })
  // A denied write may never consume the item.
  data.catch(() => {})
  try {
    await navigator.clipboard.write([new ClipboardItem({ 'text/plain': data })])
  } catch {
    return (await pending) ? false : undefined
  }
  return true
}

export async function copyText(text) {
  if (!navigator.clipboard?.writeText) return false
  try {
    await navigator.clipboard.writeText(text)
    return true
  } catch {
    return false
  }
}
